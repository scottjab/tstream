package stream

import (
	"context"
	"fmt"
	"io"
	"log"
	"net"
	"os/exec"
	"time"

	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"
	"github.com/scottjab/tstream/internal/auth"
	"github.com/scottjab/tstream/internal/media"
	"github.com/scottjab/tstream/internal/rtc"
)

// Manager handles the RTMP-to-WebRTC bridge via ffmpeg.
type Manager struct{}

// NewManager creates a new Manager.
func NewManager() *Manager {
	return &Manager{}
}

// Stop is a no-op; cleanup is handled by the RTC engine.
func (sm *Manager) Stop() {}

// StartRTMPStream accepts an inbound RTMP connection from OBS, transcodes it
// to RTP via ffmpeg, and feeds the RTP packets into the WebRTC engine.
func (sm *Manager) StartRTMPStream(ctx context.Context, conn net.Conn, user *auth.UserInfo, engine *rtc.Engine) error {
	defer conn.Close()

	if engine.IsLive() {
		return fmt.Errorf("stream already live")
	}

	rtmpPort, err := media.FindFreePort()
	if err != nil {
		return fmt.Errorf("find rtmp port: %w", err)
	}
	videoRTPPort, err := media.FindFreePort()
	if err != nil {
		return fmt.Errorf("find video rtp port: %w", err)
	}
	audioRTPPort, err := media.FindFreePort()
	if err != nil {
		return fmt.Errorf("find audio rtp port: %w", err)
	}

	videoTrack, err := webrtc.NewTrackLocalStaticRTP(
		webrtc.RTPCodecCapability{
			MimeType:    webrtc.MimeTypeH264,
			ClockRate:   90000,
			SDPFmtpLine: "level-asymmetry-allowed=1;packetization-mode=1;profile-level-id=42e01f",
		},
		"video", "tstream-rtmp",
	)
	if err != nil {
		return fmt.Errorf("create video track: %w", err)
	}
	audioTrack, err := webrtc.NewTrackLocalStaticRTP(
		webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeOpus, ClockRate: 48000, Channels: 2},
		"audio", "tstream-rtmp",
	)
	if err != nil {
		return fmt.Errorf("create audio track: %w", err)
	}

	engine.SetRTMPTracks(videoTrack, audioTrack, user)
	defer func() {
		engine.StopPublisher()
		log.Printf("stream: RTMP stream from %s ended", user.LoginName)
	}()

	videoUDP, err := net.ListenPacket("udp", fmt.Sprintf("127.0.0.1:%d", videoRTPPort))
	if err != nil {
		return fmt.Errorf("listen video rtp: %w", err)
	}
	defer videoUDP.Close()

	audioUDP, err := net.ListenPacket("udp", fmt.Sprintf("127.0.0.1:%d", audioRTPPort))
	if err != nil {
		return fmt.Errorf("listen audio rtp: %w", err)
	}
	defer audioUDP.Close()

	rtmpURL := fmt.Sprintf("rtmp://127.0.0.1:%d/live/stream", rtmpPort)

	hw := media.HwEncoder()

	ffArgs := []string{
		"-listen", "1",
		"-i", rtmpURL,
	}
	ffArgs = append(ffArgs, hw.Args...)
	ffArgs = append(ffArgs,
		"-vf", hw.VF,
		"-c:v", hw.Encoder,
		"-b:v", media.VideoBitrate,
		"-maxrate", media.VideoMaxRate,
		"-bufsize", media.VideoBufSize,
		"-an",
		"-f", "rtp",
		fmt.Sprintf("rtp://127.0.0.1:%d?pkt_size=1200", videoRTPPort),
		"-vn",
		"-c:a", "libopus",
		"-b:a", "128k",
		"-f", "rtp",
		fmt.Sprintf("rtp://127.0.0.1:%d?pkt_size=1200", audioRTPPort),
	)

	ffCtx, ffCancel := context.WithCancel(ctx)
	defer ffCancel()

	cmd := exec.CommandContext(ffCtx, "ffmpeg", ffArgs...)
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start ffmpeg: %w", err)
	}

	log.Printf("stream: waiting for ffmpeg RTMP listener on port %d", rtmpPort)

	addr := fmt.Sprintf("127.0.0.1:%d", rtmpPort)
	deadline := time.Now().Add(3 * time.Second)
	var ffConn net.Conn
	for time.Now().Before(deadline) {
		ffConn, err = net.DialTimeout("tcp", addr, 200*time.Millisecond)
		if err == nil {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if err != nil {
		return fmt.Errorf("ffmpeg did not start listening: %w", err)
	}
	defer ffConn.Close()

	log.Printf("stream: RTMP proxy active for %s (video RTP :%d, audio RTP :%d)", user.LoginName, videoRTPPort, audioRTPPort)

	done := make(chan struct{}, 3)

	go func() {
		defer func() { done <- struct{}{} }()
		readRTPLoop(videoUDP, videoTrack)
	}()
	go func() {
		defer func() { done <- struct{}{} }()
		readRTPLoop(audioUDP, audioTrack)
	}()

	go func() {
		defer func() { done <- struct{}{} }()
		_, _ = io.Copy(ffConn, conn)
	}()
	go func() {
		_, _ = io.Copy(conn, ffConn)
	}()

	<-done
	return cmd.Wait()
}

func readRTPLoop(udpConn net.PacketConn, track *webrtc.TrackLocalStaticRTP) {
	buf := make([]byte, 1500)
	for {
		n, _, err := udpConn.ReadFrom(buf)
		if err != nil {
			return
		}
		pkt := &rtp.Packet{}
		if err := pkt.Unmarshal(buf[:n]); err != nil {
			continue
		}
		if err := track.WriteRTP(pkt); err != nil {
			return
		}
	}
}
