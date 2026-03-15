package main

import (
	"fmt"
	"log"
	"sync"
	"sync/atomic"

	"github.com/pion/interceptor"
	"github.com/pion/interceptor/pkg/intervalpli"
	"github.com/pion/webrtc/v4"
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

	publisherPC *webrtc.PeerConnection
	resourceSeq int

	// Local tracks that viewers subscribe to.
	videoTrack *webrtc.TrackLocalStaticRTP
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
		log.Printf("webrtc: publisher track: %s (%s)", remoteTrack.Codec().MimeType, remoteTrack.Kind())

		localTrack, err := webrtc.NewTrackLocalStaticRTP(
			remoteTrack.Codec().RTPCodecCapability,
			remoteTrack.Kind().String(),
			"tstream",
		)
		if err != nil {
			log.Printf("webrtc: failed to create local track: %v", err)
			return
		}

		e.mu.Lock()
		switch remoteTrack.Kind() {
		case webrtc.RTPCodecTypeVideo:
			e.videoTrack = localTrack
		case webrtc.RTPCodecTypeAudio:
			e.audioTrack = localTrack
		}
		e.live = true
		e.streamer = user
		e.mu.Unlock()

		// RTP forwarding loop: read from remote, write to local (fans out to all viewers).
		buf := make([]byte, 1500)
		for {
			n, _, err := remoteTrack.Read(buf)
			if err != nil {
				log.Printf("webrtc: publisher track read ended: %v", err)
				return
			}
			if _, err := localTrack.Write(buf[:n]); err != nil {
				log.Printf("webrtc: local track write error: %v", err)
				return
			}
		}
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
		if _, err := pc.AddTrack(videoTrack); err != nil {
			pc.Close()
			return "", "", fmt.Errorf("add video track: %w", err)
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
	return pc.LocalDescription().SDP, resourceID, nil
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

func (e *WebRTCEngine) stopPublisher() {
	e.mu.Lock()
	defer e.mu.Unlock()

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
