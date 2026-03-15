package main

import (
	"context"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pion/interceptor"
	"github.com/pion/interceptor/pkg/intervalpli"
	"github.com/pion/webrtc/v4"
	"github.com/pion/webrtc/v4/pkg/media"
	"github.com/pion/webrtc/v4/pkg/media/h264reader"
)

// WebRTCEngine is a simple SFU that receives one publisher and fans out to
// multiple viewers via Pion WebRTC.
type WebRTCEngine struct {
	mu          sync.RWMutex
	api         *webrtc.API
	live        bool
	streamer    *UserInfo
	title       string
	viewerCount atomic.Int32

	publisherPC     *webrtc.PeerConnection
	resourceSeq     int
	transcodeCancel context.CancelFunc

	// Local tracks that viewers subscribe to.
	videoTrack webrtc.TrackLocal
	audioTrack *webrtc.TrackLocalStaticRTP

	viewers map[string]*webrtc.PeerConnection
}

// NewWebRTCEngine creates a new WebRTCEngine with a configured Pion API.
func NewWebRTCEngine() *WebRTCEngine {
	m := &webrtc.MediaEngine{}

	// Register codecs the browser will send / receive.
	if err := m.RegisterCodec(webrtc.RTPCodecParameters{
		RTPCodecCapability: webrtc.RTPCodecCapability{
			MimeType:    webrtc.MimeTypeVP8,
			ClockRate:   90000,
			SDPFmtpLine: "",
		},
		PayloadType: 96,
	}, webrtc.RTPCodecTypeVideo); err != nil {
		log.Fatalf("webrtc: register VP8: %v", err)
	}

	if err := m.RegisterCodec(webrtc.RTPCodecParameters{
		RTPCodecCapability: webrtc.RTPCodecCapability{
			MimeType:  webrtc.MimeTypeOpus,
			ClockRate: 48000,
			Channels:  2,
		},
		PayloadType: 111,
	}, webrtc.RTPCodecTypeAudio); err != nil {
		log.Fatalf("webrtc: register Opus: %v", err)
	}

	// Register H264 so OBS bridge and some browsers can use it.
	if err := m.RegisterCodec(webrtc.RTPCodecParameters{
		RTPCodecCapability: webrtc.RTPCodecCapability{
			MimeType:    webrtc.MimeTypeH264,
			ClockRate:   90000,
			SDPFmtpLine: "level-asymmetry-allowed=1;packetization-mode=1;profile-level-id=42e01f",
		},
		PayloadType: 102,
	}, webrtc.RTPCodecTypeVideo); err != nil {
		log.Fatalf("webrtc: register H264: %v", err)
	}

	// Interceptors for RTCP feedback (NACK, PLI).
	ir := &interceptor.Registry{}
	if err := webrtc.RegisterDefaultInterceptors(m, ir); err != nil {
		log.Fatalf("webrtc: register interceptors: %v", err)
	}

	// Send PLI every 3 seconds so viewers get key frames quickly.
	pliFactory, err := intervalpli.NewReceiverInterceptor()
	if err != nil {
		log.Fatalf("webrtc: pli interceptor: %v", err)
	}
	ir.Add(pliFactory)

	api := webrtc.NewAPI(
		webrtc.WithMediaEngine(m),
		webrtc.WithInterceptorRegistry(ir),
	)

	return &WebRTCEngine{
		api:     api,
		viewers: make(map[string]*webrtc.PeerConnection),
	}
}

func (e *WebRTCEngine) nextResourceID(prefix string) string {
	e.resourceSeq++
	return fmt.Sprintf("%s-%d", prefix, e.resourceSeq)
}

// IsLive returns whether a stream is currently active.
func (e *WebRTCEngine) IsLive() bool {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return e.live
}

// Streamer returns the current streamer's identity, or nil.
func (e *WebRTCEngine) Streamer() *UserInfo {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return e.streamer
}

// Title returns the current stream title.
func (e *WebRTCEngine) Title() string {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return e.title
}

// SetTitle sets the stream title.
func (e *WebRTCEngine) SetTitle(title string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.title = title
}

// ViewerCount returns the current number of viewers.
func (e *WebRTCEngine) ViewerCount() int32 {
	return e.viewerCount.Load()
}

// AddViewer increments the viewer count.
func (e *WebRTCEngine) AddViewer() { e.viewerCount.Add(1) }

// RemoveViewer decrements the viewer count.
func (e *WebRTCEngine) RemoveViewer() { e.viewerCount.Add(-1) }

// HandleWHIP processes a WHIP offer from a broadcaster.
func (e *WebRTCEngine) HandleWHIP(offerSDP string, user *UserInfo) (answerSDP string, resourceID string, err error) {
	e.mu.Lock()
	if e.live {
		e.mu.Unlock()
		return "", "", fmt.Errorf("stream already live")
	}
	resourceID = e.nextResourceID("whip")
	e.mu.Unlock()

	pc, err := e.api.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		return "", "", fmt.Errorf("new peer connection: %w", err)
	}

	// Accept video and audio from the publisher.
	if _, err := pc.AddTransceiverFromKind(webrtc.RTPCodecTypeVideo, webrtc.RTPTransceiverInit{
		Direction: webrtc.RTPTransceiverDirectionRecvonly,
	}); err != nil {
		pc.Close()
		return "", "", fmt.Errorf("add video transceiver: %w", err)
	}
	if _, err := pc.AddTransceiverFromKind(webrtc.RTPCodecTypeAudio, webrtc.RTPTransceiverInit{
		Direction: webrtc.RTPTransceiverDirectionRecvonly,
	}); err != nil {
		pc.Close()
		return "", "", fmt.Errorf("add audio transceiver: %w", err)
	}

	pc.OnTrack(func(remoteTrack *webrtc.TrackRemote, receiver *webrtc.RTPReceiver) {
		codec := remoteTrack.Codec()
		log.Printf("webrtc: publisher track: %s (%s)", codec.MimeType, remoteTrack.Kind())

		if remoteTrack.Kind() == webrtc.RTPCodecTypeAudio {
			// Audio: always pass through directly.
			localTrack, err := webrtc.NewTrackLocalStaticRTP(
				codec.RTPCodecCapability,
				"audio",
				"tstream",
			)
			if err != nil {
				log.Printf("webrtc: failed to create audio track: %v", err)
				return
			}
			e.mu.Lock()
			e.audioTrack = localTrack
			e.live = true
			e.streamer = user
			e.mu.Unlock()

			buf := make([]byte, 1500)
			for {
				n, _, err := remoteTrack.Read(buf)
				if err != nil {
					log.Printf("webrtc: audio track read ended: %v", err)
					return
				}
				if _, err := localTrack.Write(buf[:n]); err != nil {
					return
				}
			}
			return
		}

		// Video track: if already H264, pass through; otherwise transcode.
		if strings.EqualFold(codec.MimeType, webrtc.MimeTypeH264) {
			localTrack, err := webrtc.NewTrackLocalStaticRTP(
				codec.RTPCodecCapability,
				"video",
				"tstream",
			)
			if err != nil {
				log.Printf("webrtc: failed to create video track: %v", err)
				return
			}
			e.mu.Lock()
			e.videoTrack = localTrack
			e.live = true
			e.streamer = user
			e.mu.Unlock()

			log.Printf("webrtc: video is H264, passing through")
			buf := make([]byte, 1500)
			for {
				n, _, err := remoteTrack.Read(buf)
				if err != nil {
					log.Printf("webrtc: video track read ended: %v", err)
					return
				}
				if _, err := localTrack.Write(buf[:n]); err != nil {
					return
				}
			}
			return
		}

		// Non-H264 video (VP8/VP9): transcode to H264 via ffmpeg.
		log.Printf("webrtc: video is %s, transcoding to H264", codec.MimeType)
		e.startVideoTranscode(remoteTrack, user)
	})

	pc.OnConnectionStateChange(func(state webrtc.PeerConnectionState) {
		log.Printf("webrtc: publisher connection state: %s", state)
		if state == webrtc.PeerConnectionStateFailed ||
			state == webrtc.PeerConnectionStateDisconnected ||
			state == webrtc.PeerConnectionStateClosed {
			e.stopPublisher()
		}
	})

	if err := pc.SetRemoteDescription(webrtc.SessionDescription{
		Type: webrtc.SDPTypeOffer,
		SDP:  offerSDP,
	}); err != nil {
		pc.Close()
		return "", "", fmt.Errorf("set remote description: %w", err)
	}

	answer, err := pc.CreateAnswer(nil)
	if err != nil {
		pc.Close()
		return "", "", fmt.Errorf("create answer: %w", err)
	}

	// Block until ICE gathering is complete for a full SDP answer.
	gatherComplete := webrtc.GatheringCompletePromise(pc)
	if err := pc.SetLocalDescription(answer); err != nil {
		pc.Close()
		return "", "", fmt.Errorf("set local description: %w", err)
	}
	<-gatherComplete

	e.mu.Lock()
	e.publisherPC = pc
	e.mu.Unlock()

	return pc.LocalDescription().SDP, resourceID, nil
}

// HandleWHEP processes a WHEP offer from a viewer.
func (e *WebRTCEngine) HandleWHEP(offerSDP string) (answerSDP string, resourceID string, err error) {
	e.mu.Lock()
	if !e.live {
		e.mu.Unlock()
		return "", "", fmt.Errorf("no active stream")
	}
	videoTrack := e.videoTrack
	audioTrack := e.audioTrack
	resourceID = e.nextResourceID("whep")
	e.mu.Unlock()

	pc, err := e.api.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		return "", "", fmt.Errorf("new peer connection: %w", err)
	}

	if videoTrack != nil {
		sender, err := pc.AddTrack(videoTrack)
		if err != nil {
			pc.Close()
			return "", "", fmt.Errorf("add video track: %w", err)
		}
		// Restrict the video transceiver to only the track's codec so the SDP
		// answer contains a single video codec and Pion binds the correct PT.
		var codec webrtc.RTPCodecCapability
		switch t := videoTrack.(type) {
		case *webrtc.TrackLocalStaticRTP:
			codec = t.Codec()
		case *webrtc.TrackLocalStaticSample:
			codec = t.Codec()
		}
		if codec.MimeType != "" {
			for _, tr := range pc.GetTransceivers() {
				if tr.Sender() == sender {
					if err := tr.SetCodecPreferences([]webrtc.RTPCodecParameters{{
						RTPCodecCapability: codec,
						PayloadType:        0,
					}}); err != nil {
						log.Printf("webrtc: SetCodecPreferences: %v", err)
					}
					break
				}
			}
		}
	}
	if audioTrack != nil {
		if _, err := pc.AddTrack(audioTrack); err != nil {
			pc.Close()
			return "", "", fmt.Errorf("add audio track: %w", err)
		}
	}

	pc.OnConnectionStateChange(func(state webrtc.PeerConnectionState) {
		if state == webrtc.PeerConnectionStateFailed ||
			state == webrtc.PeerConnectionStateDisconnected ||
			state == webrtc.PeerConnectionStateClosed {
			e.removeViewer(resourceID)
		}
	})

	if err := pc.SetRemoteDescription(webrtc.SessionDescription{
		Type: webrtc.SDPTypeOffer,
		SDP:  offerSDP,
	}); err != nil {
		pc.Close()
		return "", "", fmt.Errorf("set remote description: %w", err)
	}

	answer, err := pc.CreateAnswer(nil)
	if err != nil {
		pc.Close()
		return "", "", fmt.Errorf("create answer: %w", err)
	}

	gatherComplete := webrtc.GatheringCompletePromise(pc)
	if err := pc.SetLocalDescription(answer); err != nil {
		pc.Close()
		return "", "", fmt.Errorf("set local description: %w", err)
	}
	<-gatherComplete

	e.mu.Lock()
	e.viewers[resourceID] = pc
	e.mu.Unlock()

	e.viewerCount.Add(1)
	sdp := pc.LocalDescription().SDP
	log.Printf("webrtc: WHEP answer SDP:\n%s", sdp)
	return sdp, resourceID, nil
}

// DeleteSession tears down a WHIP or WHEP session by resource ID.
func (e *WebRTCEngine) DeleteSession(resourceID string) {
	e.mu.Lock()
	defer e.mu.Unlock()

	if pc, ok := e.viewers[resourceID]; ok {
		pc.Close()
		delete(e.viewers, resourceID)
		e.viewerCount.Add(-1)
		return
	}
}

func (e *WebRTCEngine) removeViewer(resourceID string) {
	e.mu.Lock()
	defer e.mu.Unlock()

	if pc, ok := e.viewers[resourceID]; ok {
		pc.Close()
		delete(e.viewers, resourceID)
		e.viewerCount.Add(-1)
	}
}

// startVideoTranscode transcodes a VP8/VP9 video track to H264 via ffmpeg.
// It pipes raw H264 Annex-B from ffmpeg's stdout and uses TrackLocalStaticSample
// so that Pion handles all RTP packetization (correct timestamps, marker bits,
// header extensions) — ffmpeg's own RTP output is subtly incompatible with
// what WebRTC browsers expect.
func (e *WebRTCEngine) startVideoTranscode(remoteTrack *webrtc.TrackRemote, user *UserInfo) {
	// Find a free port for ffmpeg's RTP input.
	inPort, err := findFreePort()
	if err != nil {
		log.Printf("webrtc: transcode: find input port: %v", err)
		return
	}

	// Create the H264 output track as a Sample track — Pion will handle
	// all RTP packetization including FU-A fragmentation and timestamp mapping.
	h264Track, err := webrtc.NewTrackLocalStaticSample(
		webrtc.RTPCodecCapability{
			MimeType:    webrtc.MimeTypeH264,
			ClockRate:   90000,
			SDPFmtpLine: "level-asymmetry-allowed=1;packetization-mode=1;profile-level-id=42e01f",
		},
		"video", "tstream",
	)
	if err != nil {
		log.Printf("webrtc: transcode: create h264 track: %v", err)
		return
	}

	e.mu.Lock()
	e.videoTrack = h264Track
	e.live = true
	e.streamer = user
	e.mu.Unlock()

	ctx, cancel := context.WithCancel(context.Background())
	e.mu.Lock()
	e.transcodeCancel = cancel
	e.mu.Unlock()

	// Determine input codec for SDP file.
	codec := remoteTrack.Codec()
	var codecName, rtpMap string
	switch {
	case strings.EqualFold(codec.MimeType, webrtc.MimeTypeVP8):
		codecName = "VP8"
		rtpMap = fmt.Sprintf("%d VP8/90000", codec.PayloadType)
	case strings.EqualFold(codec.MimeType, webrtc.MimeTypeVP9):
		codecName = "VP9"
		rtpMap = fmt.Sprintf("%d VP9/90000", codec.PayloadType)
	default:
		codecName = "VP8"
		rtpMap = fmt.Sprintf("%d VP8/90000", codec.PayloadType)
	}

	// Write an SDP file so ffmpeg knows the incoming RTP format.
	sdpContent := fmt.Sprintf("v=0\r\no=- 0 0 IN IP4 127.0.0.1\r\ns=tstream\r\nc=IN IP4 127.0.0.1\r\nt=0 0\r\nm=video %d RTP/AVP %d\r\na=rtpmap:%s\r\n",
		inPort, codec.PayloadType, rtpMap)

	sdpFile, err := os.CreateTemp("", "tstream-transcode-*.sdp")
	if err != nil {
		log.Printf("webrtc: transcode: create sdp file: %v", err)
		cancel()
		return
	}
	sdpPath := sdpFile.Name()
	sdpFile.WriteString(sdpContent)
	sdpFile.Close()

	// Detect hardware encoder.
	hw := hwEncoder()

	ffArgs := []string{
		"-fflags", "nobuffer",
		"-flags", "low_delay",
		"-probesize", "5000000",
		"-analyzeduration", "5000000",
		"-protocol_whitelist", "file,rtp,udp",
		"-threads", "4",
		"-i", sdpPath,
	}
	ffArgs = append(ffArgs, hw.args...)
	ffArgs = append(ffArgs,
		"-vf", hw.vf,
		"-c:v", hw.encoder,
		"-b:v", "6M",
		"-maxrate", "8M",
		"-bufsize", "12M",
		"-g", "60",
		"-fps_mode", "cfr",
		"-r", "30",
		"-an",
		// Output raw H264 Annex-B to stdout instead of RTP.
		// Pion's h264reader + WriteSample handles RTP packetization.
		"-f", "h264",
		"pipe:1",
	)

	cmd := exec.CommandContext(ctx, "ffmpeg", ffArgs...)
	cmd.Stderr = os.Stderr

	// Get ffmpeg's stdout pipe for reading raw H264.
	h264Pipe, err := cmd.StdoutPipe()
	if err != nil {
		log.Printf("webrtc: transcode: stdout pipe: %v", err)
		os.Remove(sdpPath)
		cancel()
		return
	}

	if err := cmd.Start(); err != nil {
		log.Printf("webrtc: transcode: start ffmpeg: %v", err)
		os.Remove(sdpPath)
		cancel()
		return
	}

	log.Printf("webrtc: transcoding %s -> H264 via %s (in :%d, pipe output)", codecName, hw.encoder, inPort)
	log.Printf("webrtc: ffmpeg args: %v", ffArgs)

	// Goroutine: read H264 NAL units from ffmpeg's stdout, accumulate them
	// into complete access units (frames), and write each frame as one sample.
	// Without this grouping, each NAL gets a different RTP timestamp and the
	// decoder sees far fewer "frames" than expected.
	go func() {
		reader, err := h264reader.NewReader(h264Pipe)
		if err != nil {
			log.Printf("webrtc: transcode: create h264reader: %v", err)
			return
		}
		const frameDuration = time.Second / 30
		annexBPrefix := []byte{0x00, 0x00, 0x00, 0x01}
		var frameBuf []byte
		var frameCount int64
		var nalCount int64
		var hasVCL bool // whether frameBuf contains a VCL (slice) NAL

		flushFrame := func() {
			if len(frameBuf) == 0 {
				return
			}
			frameCount++
			if frameCount <= 5 {
				log.Printf("webrtc: transcode: frame#%d size=%d", frameCount, len(frameBuf))
			} else if frameCount%500 == 0 {
				log.Printf("webrtc: transcode: forwarded %d frames (%d NALs)", frameCount, nalCount)
			}
			if err := h264Track.WriteSample(media.Sample{
				Data:     frameBuf,
				Duration: frameDuration,
			}); err != nil {
				log.Printf("webrtc: transcode: WriteSample error at frame %d: %v", frameCount, err)
			}
			frameBuf = nil
			hasVCL = false
		}

		for {
			nal, err := reader.NextNAL()
			if err != nil {
				flushFrame()
				if err != io.EOF {
					log.Printf("webrtc: transcode: h264reader ended after %d NALs: %v", nalCount, err)
				}
				return
			}
			nalCount++

			nalType := nal.UnitType
			// VCL NAL types (1-5) contain actual video slices.
			// A new VCL NAL when we already have one means a new frame.
			isVCL := nalType >= h264reader.NalUnitTypeCodedSliceNonIdr &&
				nalType <= h264reader.NalUnitTypeCodedSliceIdr
			// AUD or SPS also mark access unit boundaries.
			isAUBoundary := nalType == h264reader.NalUnitTypeAUD ||
				nalType == h264reader.NalUnitTypeSPS

			if ((isVCL && hasVCL) || isAUBoundary) && len(frameBuf) > 0 {
				flushFrame()
			}
			if isVCL {
				hasVCL = true
			}

			// Append this NAL with Annex-B start code prefix.
			frameBuf = append(frameBuf, annexBPrefix...)
			frameBuf = append(frameBuf, nal.Data...)
		}
	}()

	// Goroutine: read from the remote WebRTC track and send as RTP to ffmpeg's input.
	go func() {
		defer cancel()
		defer os.Remove(sdpPath)
		defer func() {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}()

		inAddr, err := net.ResolveUDPAddr("udp", fmt.Sprintf("127.0.0.1:%d", inPort))
		if err != nil {
			log.Printf("webrtc: transcode: resolve input addr: %v", err)
			return
		}
		inConn, err := net.ListenPacket("udp", "127.0.0.1:0")
		if err != nil {
			log.Printf("webrtc: transcode: create sender socket: %v", err)
			return
		}
		defer inConn.Close()

		buf := make([]byte, 1500)
		for {
			n, _, readErr := remoteTrack.Read(buf)
			if readErr != nil {
				log.Printf("webrtc: transcode: publisher track ended: %v", readErr)
				return
			}
			if _, writeErr := inConn.WriteTo(buf[:n], inAddr); writeErr != nil {
				log.Printf("webrtc: transcode: write to ffmpeg: %v", writeErr)
				return
			}
		}
	}()
}

func (e *WebRTCEngine) stopPublisher() {
	e.mu.Lock()
	defer e.mu.Unlock()

	if e.transcodeCancel != nil {
		e.transcodeCancel()
		e.transcodeCancel = nil
	}
	if e.publisherPC != nil {
		e.publisherPC.Close()
		e.publisherPC = nil
	}
	e.live = false
	e.streamer = nil
	e.title = ""
	e.videoTrack = nil
	e.audioTrack = nil

	// Close all viewer connections.
	for id, pc := range e.viewers {
		pc.Close()
		delete(e.viewers, id)
	}
	e.viewerCount.Store(0)
}

// SetRTMPTracks registers pre-created local tracks (from the RTMP-to-RTP bridge)
// so that viewers can subscribe to them via WHEP.
func (e *WebRTCEngine) SetRTMPTracks(video, audio *webrtc.TrackLocalStaticRTP, user *UserInfo) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.videoTrack = video
	e.audioTrack = audio
	e.live = true
	e.streamer = user
}

// Stop shuts down all connections.
func (e *WebRTCEngine) Stop() {
	e.stopPublisher()
}
