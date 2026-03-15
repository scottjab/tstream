package main

import (
	"context"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// StreamManager manages the ffmpeg process lifecycle and HLS output.
type StreamManager struct {
	mu          sync.RWMutex
	live        bool
	streamer    *UserInfo
	hlsDir      string
	cmd         *exec.Cmd
	cmdCancel   context.CancelFunc
	viewerCount atomic.Int32
}

// NewStreamManager creates a new StreamManager with a temporary HLS directory.
func NewStreamManager() *StreamManager {
	dir, err := os.MkdirTemp("", "tstream-hls-*")
	if err != nil {
		log.Fatalf("stream: failed to create temp dir: %v", err)
	}
	log.Printf("stream: HLS directory: %s", dir)
	return &StreamManager{
		hlsDir: dir,
	}
}

// IsLive returns whether a stream is currently active.
func (sm *StreamManager) IsLive() bool {
	sm.mu.RLock()
	defer sm.mu.RUnlock()
	return sm.live
}

// Streamer returns the current streamer's identity, or nil if not live.
func (sm *StreamManager) Streamer() *UserInfo {
	sm.mu.RLock()
	defer sm.mu.RUnlock()
	return sm.streamer
}

// HLSDir returns the path to the HLS output directory.
func (sm *StreamManager) HLSDir() string {
	return sm.hlsDir
}

// AddViewer increments the viewer count.
func (sm *StreamManager) AddViewer() {
	sm.viewerCount.Add(1)
}

// RemoveViewer decrements the viewer count.
func (sm *StreamManager) RemoveViewer() {
	sm.viewerCount.Add(-1)
}

// ViewerCount returns the current number of viewers.
func (sm *StreamManager) ViewerCount() int32 {
	return sm.viewerCount.Load()
}

// Stop kills the ffmpeg process and cleans up the HLS directory.
func (sm *StreamManager) Stop() {
	sm.StopStream()
	os.RemoveAll(sm.hlsDir)
}

// StopStream stops the current stream if one is running.
func (sm *StreamManager) StopStream() {
	sm.mu.Lock()
	defer sm.mu.Unlock()

	if sm.cmdCancel != nil {
		sm.cmdCancel()
		sm.cmdCancel = nil
	}
	if sm.cmd != nil && sm.cmd.Process != nil {
		_ = sm.cmd.Process.Kill()
		_ = sm.cmd.Wait()
		sm.cmd = nil
	}
	sm.live = false
	sm.streamer = nil
	sm.cleanHLS()
}

// StartRTMPStream accepts an inbound RTMP connection from OBS and proxies it
// to a local ffmpeg -listen instance that produces HLS output.
func (sm *StreamManager) StartRTMPStream(ctx context.Context, conn net.Conn, user *UserInfo) error {
	defer conn.Close()

	sm.mu.Lock()
	if sm.live {
		sm.mu.Unlock()
		return fmt.Errorf("stream already live")
	}
	sm.live = true
	sm.streamer = user
	sm.mu.Unlock()

	defer func() {
		sm.mu.Lock()
		sm.live = false
		sm.streamer = nil
		sm.mu.Unlock()
		sm.cleanHLS()
		log.Printf("stream: RTMP stream from %s ended", user.LoginName)
	}()

	port, err := findFreePort()
	if err != nil {
		return fmt.Errorf("find free port: %w", err)
	}

	rtmpURL := fmt.Sprintf("rtmp://127.0.0.1:%d/live/stream", port)
	outputPath := filepath.Join(sm.hlsDir, "stream.m3u8")

	ffCtx, ffCancel := context.WithCancel(ctx)
	defer ffCancel()

	sm.mu.Lock()
	sm.cmdCancel = ffCancel
	sm.cmd = exec.CommandContext(ffCtx, "ffmpeg",
		"-listen", "1",
		"-i", rtmpURL,
		"-c:v", "copy",
		"-c:a", "aac",
		"-b:a", "128k",
		"-f", "hls",
		"-hls_time", "2",
		"-hls_list_size", "6",
		"-hls_flags", "delete_segments+append_list",
		outputPath,
	)
	sm.cmd.Stdout = os.Stdout
	sm.cmd.Stderr = os.Stderr
	if err := sm.cmd.Start(); err != nil {
		sm.mu.Unlock()
		return fmt.Errorf("start ffmpeg: %w", err)
	}
	sm.mu.Unlock()

	log.Printf("stream: waiting for ffmpeg RTMP listener on port %d", port)

	// Wait for ffmpeg to start listening.
	addr := fmt.Sprintf("127.0.0.1:%d", port)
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

	log.Printf("stream: RTMP proxy active for %s", user.LoginName)

	// Bidirectional proxy between OBS connection and ffmpeg.
	done := make(chan struct{}, 2)
	go func() {
		_, _ = io.Copy(ffConn, conn)
		done <- struct{}{}
	}()
	go func() {
		_, _ = io.Copy(conn, ffConn)
		done <- struct{}{}
	}()

	// Wait for either direction to finish.
	<-done
	return nil
}

// StartBrowserStream reads WebM data from r (piped from a WebSocket) and
// transcodes it to HLS via ffmpeg.
func (sm *StreamManager) StartBrowserStream(ctx context.Context, r io.Reader, user *UserInfo) error {
	sm.mu.Lock()
	if sm.live {
		sm.mu.Unlock()
		return fmt.Errorf("stream already live")
	}
	sm.live = true
	sm.streamer = user
	sm.mu.Unlock()

	defer func() {
		sm.mu.Lock()
		sm.live = false
		sm.streamer = nil
		sm.mu.Unlock()
		sm.cleanHLS()
		log.Printf("stream: browser stream from %s ended", user.LoginName)
	}()

	outputPath := filepath.Join(sm.hlsDir, "stream.m3u8")

	ffCtx, ffCancel := context.WithCancel(ctx)
	defer ffCancel()

	encoder, encoderArgs := hwEncoder()

	args := []string{
		"-f", "webm",
		"-i", "pipe:0",
	}
	args = append(args, encoderArgs...)
	args = append(args,
		"-c:v", encoder,
		"-c:a", "aac",
		"-b:a", "128k",
		"-f", "hls",
		"-hls_time", "2",
		"-hls_list_size", "6",
		"-hls_flags", "delete_segments+append_list",
		outputPath,
	)

	cmd := exec.CommandContext(ffCtx, "ffmpeg", args...)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return fmt.Errorf("stdin pipe: %w", err)
	}

	sm.mu.Lock()
	sm.cmd = cmd
	sm.cmdCancel = ffCancel
	sm.mu.Unlock()

	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start ffmpeg: %w", err)
	}

	log.Printf("stream: browser stream active for %s", user.LoginName)

	_, copyErr := io.Copy(stdin, r)
	stdin.Close()

	waitErr := cmd.Wait()
	if copyErr != nil {
		return fmt.Errorf("copy to ffmpeg: %w", copyErr)
	}
	if waitErr != nil && ctx.Err() == nil {
		return fmt.Errorf("ffmpeg exited: %w", waitErr)
	}
	return nil
}

// cleanHLS removes all HLS segment and playlist files from the HLS directory.
func (sm *StreamManager) cleanHLS() {
	entries, err := os.ReadDir(sm.hlsDir)
	if err != nil {
		return
	}
	for _, e := range entries {
		ext := filepath.Ext(e.Name())
		if ext == ".ts" || ext == ".m3u8" {
			os.Remove(filepath.Join(sm.hlsDir, e.Name()))
		}
	}
}

// hwEncoder probes ffmpeg for a hardware H.264 encoder and returns the encoder
// name and any extra flags needed. Falls back to libx264 software encoding.
func hwEncoder() (encoder string, extraArgs []string) {
	// Preferred hardware encoders in order of priority.
	candidates := []struct {
		name string
		args []string
	}{
		{"h264_vaapi", []string{"-vaapi_device", "/dev/dri/renderD128", "-vf", "format=nv12,hwupload"}},
		{"h264_nvenc", nil},
		{"h264_qsv", nil},
	}

	for _, c := range candidates {
		cmd := exec.Command("ffmpeg", "-hide_banner", "-encoders")
		out, err := cmd.Output()
		if err != nil {
			break
		}
		if strings.Contains(string(out), c.name) {
			// Verify the encoder actually initialises (e.g. driver present).
			probe := exec.Command("ffmpeg",
				"-hide_banner", "-loglevel", "error",
				"-f", "lavfi", "-i", "nullsrc=s=64x64:d=0.1",
			)
			probeArgs := append([]string{}, c.args...)
			probeArgs = append(probeArgs, "-c:v", c.name, "-frames:v", "1", "-f", "null", "-")
			probe.Args = append(probe.Args, probeArgs...)
			if probe.Run() == nil {
				log.Printf("stream: using hardware encoder %s", c.name)
				return c.name, c.args
			}
		}
	}

	log.Printf("stream: no hardware encoder found, using libx264")
	return "libx264", []string{"-preset", "veryfast", "-tune", "zerolatency"}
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
