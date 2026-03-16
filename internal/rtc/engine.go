package rtc

import (
	"fmt"
	"log"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/pion/interceptor"
	"github.com/pion/interceptor/pkg/intervalpli"
	"github.com/pion/webrtc/v4"
	"github.com/scottjab/tstream/internal/auth"
)

// Engine is a simple SFU that receives one publisher and fans out to
// multiple viewers via Pion WebRTC.
type Engine struct {
	mu          sync.RWMutex
	api         *webrtc.API
	live        bool
	streamer    *auth.UserInfo
	title       string
	viewerCount atomic.Int32

	publisherPC     *webrtc.PeerConnection
	resourceSeq     int
	transcodeCancel func()

	// Local tracks that viewers subscribe to.
	videoTrack webrtc.TrackLocal
	audioTrack *webrtc.TrackLocalStaticRTP

	viewers map[string]*webrtc.PeerConnection
}

// NewEngine creates a new Engine with a configured Pion API.
func NewEngine() *Engine {
	m := &webrtc.MediaEngine{}

	if err := m.RegisterCodec(webrtc.RTPCodecParameters{
		RTPCodecCapability: webrtc.RTPCodecCapability{
			MimeType:    webrtc.MimeTypeVP8,
			ClockRate:   90000,
			SDPFmtpLine: "",
		},
		PayloadType: 96,
	}, webrtc.RTPCodecTypeVideo); err != nil {
		log.Fatalf("rtc: register VP8: %v", err)
	}

	if err := m.RegisterCodec(webrtc.RTPCodecParameters{
		RTPCodecCapability: webrtc.RTPCodecCapability{
			MimeType:  webrtc.MimeTypeOpus,
			ClockRate: 48000,
			Channels:  2,
		},
		PayloadType: 111,
	}, webrtc.RTPCodecTypeAudio); err != nil {
		log.Fatalf("rtc: register Opus: %v", err)
	}

	if err := m.RegisterCodec(webrtc.RTPCodecParameters{
		RTPCodecCapability: webrtc.RTPCodecCapability{
			MimeType:    webrtc.MimeTypeH264,
			ClockRate:   90000,
			SDPFmtpLine: "level-asymmetry-allowed=1;packetization-mode=1;profile-level-id=42e01f",
		},
		PayloadType: 102,
	}, webrtc.RTPCodecTypeVideo); err != nil {
		log.Fatalf("rtc: register H264: %v", err)
	}

	ir := &interceptor.Registry{}
	if err := webrtc.RegisterDefaultInterceptors(m, ir); err != nil {
		log.Fatalf("rtc: register interceptors: %v", err)
	}

	pliFactory, err := intervalpli.NewReceiverInterceptor()
	if err != nil {
		log.Fatalf("rtc: pli interceptor: %v", err)
	}
	ir.Add(pliFactory)

	api := webrtc.NewAPI(
		webrtc.WithMediaEngine(m),
		webrtc.WithInterceptorRegistry(ir),
	)

	return &Engine{
		api:     api,
		viewers: make(map[string]*webrtc.PeerConnection),
	}
}

func (e *Engine) nextResourceID(prefix string) string {
	e.resourceSeq++
	return fmt.Sprintf("%s-%d", prefix, e.resourceSeq)
}

// IsLive returns whether a stream is currently active.
func (e *Engine) IsLive() bool {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return e.live
}

// Streamer returns the current streamer's identity, or nil.
func (e *Engine) Streamer() *auth.UserInfo {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return e.streamer
}

// Title returns the current stream title.
func (e *Engine) Title() string {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return e.title
}

// SetTitle sets the stream title.
func (e *Engine) SetTitle(title string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.title = title
}

// ViewerCount returns the current number of viewers.
func (e *Engine) ViewerCount() int32 {
	return e.viewerCount.Load()
}

// AddViewer increments the viewer count.
func (e *Engine) AddViewer() { e.viewerCount.Add(1) }

// RemoveViewer decrements the viewer count.
func (e *Engine) RemoveViewer() { e.viewerCount.Add(-1) }

// HandleWHIP processes a WHIP offer from a broadcaster.
func (e *Engine) HandleWHIP(offerSDP string, user *auth.UserInfo) (answerSDP string, resourceID string, err error) {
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
		log.Printf("rtc: publisher track: %s (%s)", codec.MimeType, remoteTrack.Kind())

		if remoteTrack.Kind() == webrtc.RTPCodecTypeAudio {
			localTrack, err := webrtc.NewTrackLocalStaticRTP(
				codec.RTPCodecCapability,
				"audio",
				"tstream",
			)
			if err != nil {
				log.Printf("rtc: failed to create audio track: %v", err)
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
					log.Printf("rtc: audio track read ended: %v", err)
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
				log.Printf("rtc: failed to create video track: %v", err)
				return
			}
			e.mu.Lock()
			e.videoTrack = localTrack
			e.live = true
			e.streamer = user
			e.mu.Unlock()

			log.Printf("rtc: video is H264, passing through")
			buf := make([]byte, 1500)
			for {
				n, _, err := remoteTrack.Read(buf)
				if err != nil {
					log.Printf("rtc: video track read ended: %v", err)
					return
				}
				if _, err := localTrack.Write(buf[:n]); err != nil {
					return
				}
			}
			return
		}

		// Non-H264 video (VP8/VP9): transcode to H264 via ffmpeg.
		log.Printf("rtc: video is %s, transcoding to H264", codec.MimeType)
		e.startVideoTranscode(remoteTrack, user)
	})

	pc.OnConnectionStateChange(func(state webrtc.PeerConnectionState) {
		log.Printf("rtc: publisher connection state: %s", state)
		if state == webrtc.PeerConnectionStateFailed ||
			state == webrtc.PeerConnectionStateDisconnected ||
			state == webrtc.PeerConnectionStateClosed {
			e.StopPublisher()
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
	e.publisherPC = pc
	e.mu.Unlock()

	return pc.LocalDescription().SDP, resourceID, nil
}

// HandleWHEP processes a WHEP offer from a viewer.
func (e *Engine) HandleWHEP(offerSDP string) (answerSDP string, resourceID string, err error) {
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
						log.Printf("rtc: SetCodecPreferences: %v", err)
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
	log.Printf("rtc: WHEP answer SDP:\n%s", sdp)
	return sdp, resourceID, nil
}

// DeleteSession tears down a WHIP or WHEP session by resource ID.
func (e *Engine) DeleteSession(resourceID string) {
	e.mu.Lock()
	defer e.mu.Unlock()

	if pc, ok := e.viewers[resourceID]; ok {
		pc.Close()
		delete(e.viewers, resourceID)
		e.viewerCount.Add(-1)
		return
	}
}

func (e *Engine) removeViewer(resourceID string) {
	e.mu.Lock()
	defer e.mu.Unlock()

	if pc, ok := e.viewers[resourceID]; ok {
		pc.Close()
		delete(e.viewers, resourceID)
		e.viewerCount.Add(-1)
	}
}

// StopPublisher stops the current publisher and all viewers.
func (e *Engine) StopPublisher() {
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

	for id, pc := range e.viewers {
		pc.Close()
		delete(e.viewers, id)
	}
	e.viewerCount.Store(0)
}

// SetRTMPTracks registers pre-created local tracks (from the RTMP-to-RTP bridge)
// so that viewers can subscribe to them via WHEP.
func (e *Engine) SetRTMPTracks(video, audio *webrtc.TrackLocalStaticRTP, user *auth.UserInfo) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.videoTrack = video
	e.audioTrack = audio
	e.live = true
	e.streamer = user
}

// Stop shuts down all connections.
func (e *Engine) Stop() {
	e.StopPublisher()
}
