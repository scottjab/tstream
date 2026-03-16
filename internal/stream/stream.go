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
// to multiple quality levels via ffmpeg, and feeds the RTP packets into the
// WebRTC engine for per-viewer quality selection.
func (sm *Manager) StartRTMPStream(ctx context.Context, conn net.Conn, user *auth.UserInfo, engine *rtc.Engine) error {
	defer conn.Close()

	if engine.IsLive() {
		return fmt.Errorf("stream already live")
	}

	rtmpPort, err := media.FindFreePort()
	if err != nil {
		return fmt.Errorf("find rtmp port: %w", err)
	}
	audioRTPPort, err := media.FindFreePort()
	if err != nil {
		return fmt.Errorf("find audio rtp port: %w", err)
	}

	// Set up multi-quality video outputs.
	levels := media.RTMPQualityLevels()
	type qualityPort struct {
		rid     string
		preset  media.QualityPreset
		rtpPort int
	}
	qPorts := make([]qualityPort, len(levels))
	for i, l := range levels {
		port, err := media.FindFreePort()
		if err != nil {
			return fmt.Errorf("find rtp port for %s: %w", l.RID, err)
		}
		qPorts[i] = qualityPort{rid: l.RID, preset: l.Preset, rtpPort: port}
	}

	h264Codec := webrtc.RTPCodecCapability{
		MimeType:    webrtc.MimeTypeH264,
		ClockRate:   90000,
		SDPFmtpLine: "level-asymmetry-allowed=1;packetization-mode=1;profile-level-id=42e01f",
	}

	// Create RTMP quality layers for per-viewer fan-out.
	rtmpLayers := make(map[string]*rtc.RTMPQualityLayer)
	for _, qp := range qPorts {
		rtmpLayers[qp.rid] = rtc.NewRTMPQualityLayer()
	}

	audioTrack, err := webrtc.NewTrackLocalStaticRTP(
		webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeOpus, ClockRate: 48000, Channels: 2},
		"audio", "tstream-rtmp",
	)
	if err != nil {
		return fmt.Errorf("create audio track: %w", err)
	}

	engine.SetRTMPMultiQuality(rtmpLayers, h264Codec, audioTrack, user)
	defer func() {
		engine.StopPublisher()
		log.Printf("stream: RTMP stream from %s ended", user.LoginName)
	}()

	// Build ffmpeg command with multi-quality outputs.
	hw := media.HwEncoder()
	rtmpURL := fmt.Sprintf("rtmp://127.0.0.1:%d/live/stream", rtmpPort)

	// Split hw.Args into input args (before -i) and per-output encoder args.
	var inputArgs, encoderArgs []string
	if hw.Encoder == "h264_vaapi" {
		inputArgs = hw.Args
	} else {
		encoderArgs = hw.Args
	}

	heights := make([]string, len(qPorts))
	for i, qp := range qPorts {
		heights[i] = qp.preset.Height
	}

	ffArgs := []string{"-listen", "1"}
	ffArgs = append(ffArgs, inputArgs...)
	ffArgs = append(ffArgs, "-i", rtmpURL)
	ffArgs = append(ffArgs, "-filter_complex", hw.MultiQualityFilterComplex(heights))

	// Per-quality video outputs.
	for i, qp := range qPorts {
		hwPreset := hw.WithPreset(qp.preset)
		ffArgs = append(ffArgs,
			"-map", fmt.Sprintf("[out%d]", i),
			"-c:v", hw.Encoder,
		)
		ffArgs = append(ffArgs, encoderArgs...)
		ffArgs = append(ffArgs, hwPreset.RateControl...)
		ffArgs = append(ffArgs,
			"-maxrate", qp.preset.MaxRate,
			"-bufsize", qp.preset.BufSize,
			"-an",
			"-f", "rtp",
			fmt.Sprintf("rtp://127.0.0.1:%d?pkt_size=1200", qp.rtpPort),
		)
	}

	// Audio output.
	ffArgs = append(ffArgs,
		"-map", "0:a",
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
	log.Printf("stream: ffmpeg multi-quality args: %v", ffArgs)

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

	log.Printf("stream: RTMP multi-quality proxy active for %s (%d quality levels, audio RTP :%d)",
		user.LoginName, len(qPorts), audioRTPPort)

	// Start UDP listeners and fan-out goroutines.
	done := make(chan struct{}, len(qPorts)+2)

	for _, qp := range qPorts {
		udp, err := net.ListenPacket("udp", fmt.Sprintf("127.0.0.1:%d", qp.rtpPort))
		if err != nil {
			return fmt.Errorf("listen rtp %s: %w", qp.rid, err)
		}
		defer udp.Close()
		layer := rtmpLayers[qp.rid]
		go func() {
			defer func() { done <- struct{}{} }()
			readRTPFanout(udp, layer)
		}()
	}

	audioUDP, err := net.ListenPacket("udp", fmt.Sprintf("127.0.0.1:%d", audioRTPPort))
	if err != nil {
		return fmt.Errorf("listen audio rtp: %w", err)
	}
	defer audioUDP.Close()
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

func readRTPFanout(udpConn net.PacketConn, layer *rtc.RTMPQualityLayer) {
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
		layer.WriteRTP(pkt)
	}
}
