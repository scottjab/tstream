package main

import (
	"context"
	"fmt"
	"io"
	"log"
	"net"
	"os/exec"
	"strings"
	"time"

	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"
)

// StreamManager handles the RTMP-to-WebRTC bridge via ffmpeg.
type StreamManager struct{}

// NewStreamManager creates a new StreamManager.
func NewStreamManager() *StreamManager {
	return &StreamManager{}
}

// Stop is a no-op; cleanup is handled by WebRTCEngine.
func (sm *StreamManager) Stop() {}

// StartRTMPStream accepts an inbound RTMP connection from OBS, transcodes it
// to RTP via ffmpeg, and feeds the RTP packets into the WebRTC engine.
func (sm *StreamManager) StartRTMPStream(ctx context.Context, conn net.Conn, user *UserInfo, engine *WebRTCEngine) error {
	defer conn.Close()

	if engine.IsLive() {
		return fmt.Errorf("stream already live")
	}

	// Find free ports for the RTMP listener and RTP output.
	rtmpPort, err := findFreePort()
	if err != nil {
		return fmt.Errorf("find rtmp port: %w", err)
	}
	videoRTPPort, err := findFreePort()
	if err != nil {
		return fmt.Errorf("find video rtp port: %w", err)
	}
	audioRTPPort, err := findFreePort()
	if err != nil {
		return fmt.Errorf("find audio rtp port: %w", err)
	}

	// Create local tracks for the WebRTC engine.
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

	// Register the tracks with the engine so viewers can connect.
	engine.SetRTMPTracks(videoTrack, audioTrack, user)
	defer func() {
		engine.stopPublisher()
		log.Printf("stream: RTMP stream from %s ended", user.LoginName)
	}()

	// Start UDP listeners to receive RTP from ffmpeg.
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

	// Detect hardware encoder.
	hw := hwEncoder()

	ffArgs := []string{
		"-listen", "1",
		"-i", rtmpURL,
	}
	ffArgs = append(ffArgs, hw.args...)
	ffArgs = append(ffArgs,
		"-vf", hw.vf,
		"-c:v", hw.encoder,
		"-b:v", "2M",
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

	// Wait for ffmpeg to start listening on RTMP.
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

	// Start RTP reader goroutines.
	done := make(chan struct{}, 3)

	go func() {
		defer func() { done <- struct{}{} }()
		readRTPLoop(videoUDP, videoTrack)
	}()
	go func() {
		defer func() { done <- struct{}{} }()
		readRTPLoop(audioUDP, audioTrack)
	}()

	// Bidirectional proxy between OBS connection and ffmpeg.
	go func() {
		defer func() { done <- struct{}{} }()
		_, _ = io.Copy(ffConn, conn)
	}()
	go func() {
		_, _ = io.Copy(conn, ffConn)
	}()

	// Wait for any goroutine to finish (stream ended).
	<-done
	return cmd.Wait()
}

// readRTPLoop reads RTP packets from a UDP connection and writes them to a WebRTC track.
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

// hwEncoder probes ffmpeg for a hardware H.264 encoder and returns the encoder
// name and any extra flags needed. Falls back to libx264 software encoding.
// hwEncoderResult holds the encoder name, extra args, and video filter for scaling.
type hwEncoderResult struct {
	encoder string
	args    []string
	vf      string // video filter for scaling to 720p
}

func hwEncoder() hwEncoderResult {
	candidates := []struct {
		name     string
		args     []string
		vf       string
		probeVF  string // video filter needed for probe to succeed
	}{
		{
			name: "h264_nvenc",
			args: []string{"-preset", "p1", "-tune", "ll", "-rc", "cbr"},
			vf:   "scale=-2:1080",
		},
		{
			name:    "h264_vaapi",
			args:    []string{"-vaapi_device", "/dev/dri/renderD128"},
			vf:      "format=nv12,hwupload,scale_vaapi=w=-2:h=1080",
			probeVF: "format=nv12,hwupload",
		},
		{
			name: "h264_qsv",
			args: []string{"-preset", "veryfast"},
			vf:   "scale=-2:1080",
		},
	}

	// Only enumerate once.
	enumCmd := exec.Command("ffmpeg", "-hide_banner", "-encoders")
	enumOut, err := enumCmd.Output()
	if err != nil {
		log.Printf("stream: no hardware encoder found, using libx264")
		return hwEncoderResult{"libx264", []string{"-preset", "ultrafast", "-tune", "zerolatency"}, "scale=-2:1080"}
	}
	encoderList := string(enumOut)

	for _, c := range candidates {
		if !strings.Contains(encoderList, c.name) {
			continue
		}
		probeArgs := []string{
			"-hide_banner", "-loglevel", "error",
			"-f", "lavfi", "-i", "nullsrc=s=256x256:d=0.1",
		}
		probeArgs = append(probeArgs, c.args...)
		if c.probeVF != "" {
			probeArgs = append(probeArgs, "-vf", c.probeVF)
		}
		probeArgs = append(probeArgs, "-c:v", c.name, "-frames:v", "1", "-f", "null", "-")

		probe := exec.Command("ffmpeg", probeArgs...)
		if probe.Run() == nil {
			log.Printf("stream: using hardware encoder %s", c.name)
			return hwEncoderResult{c.name, c.args, c.vf}
		}
	}

	log.Printf("stream: no hardware encoder found, using libx264")
	return hwEncoderResult{"libx264", []string{"-preset", "ultrafast", "-tune", "zerolatency"}, "scale=-2:1080"}
}

// findFreePort finds an available TCP port by listening on :0.
func findFreePort() (int, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	port := ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	return port, nil
}
