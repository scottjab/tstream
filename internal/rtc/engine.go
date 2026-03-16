package rtc

import (
	"fmt"
	"log"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/pion/interceptor"
	"github.com/pion/interceptor/pkg/intervalpli"
	"github.com/pion/rtcp"
	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"
	"github.com/scottjab/tstream/internal/auth"
	"github.com/scottjab/tstream/internal/media"
)

// viewerState tracks a viewer's peer connection and simulcast layer info.
type viewerState struct {
	pc           *webrtc.PeerConnection
	videoTrack   *webrtc.TrackLocalStaticRTP // per-viewer track (simulcast only)
	currentLayer string                      // current RID (simulcast only)
}

// simulcastLayer fans out RTP packets from one remote track to subscribed viewers.
type simulcastLayer struct {
	remote      *webrtc.TrackRemote
	mu          sync.RWMutex
	viewers     map[string]*webrtc.TrackLocalStaticRTP
	transcodeCh chan *rtp.Packet // optional: tees packets to H264 fallback transcoder
}

// RTMPQualityLayer fans out RTP packets from an RTMP multi-quality
// ffmpeg output to subscribed viewer tracks.
type RTMPQualityLayer struct {
	mu      sync.RWMutex
	viewers map[string]*webrtc.TrackLocalStaticRTP
}

// NewRTMPQualityLayer creates a new layer for RTMP multi-quality fan-out.
func NewRTMPQualityLayer() *RTMPQualityLayer {
	return &RTMPQualityLayer{viewers: make(map[string]*webrtc.TrackLocalStaticRTP)}
}

// WriteRTP fans out an RTP packet to all subscribed viewer tracks.
func (l *RTMPQualityLayer) WriteRTP(pkt *rtp.Packet) {
	l.mu.RLock()
	for _, vt := range l.viewers {
		_ = vt.WriteRTP(pkt)
	}
	l.mu.RUnlock()
}

// Engine is a simple SFU that receives one publisher and fans out to
// multiple viewers via Pion WebRTC.
type Engine struct {
	mu          sync.RWMutex
	api         *webrtc.API
	live        bool
	streamer    *auth.UserInfo
	title       string
	viewerCount atomic.Int32

	quality         string // quality preset name
	publisherPC     *webrtc.PeerConnection
	resourceSeq     int
	transcodeCancel func()

	// Local tracks that viewers subscribe to (non-simulcast path).
	videoTrack webrtc.TrackLocal
	audioTrack *webrtc.TrackLocalStaticRTP

	// Simulcast state (nil when not using simulcast).
	simulcastLayers map[string]*simulcastLayer
	simulcastCodec  webrtc.RTPCodecCapability

	// H264 fallback track for viewers that don't support VP8 (e.g. iOS Safari).
	// Produced by transcoding the highest simulcast layer.
	h264Fallback *webrtc.TrackLocalStaticSample

	// RTMP multi-quality state (nil when not using multi-quality RTMP).
	rtmpLayers     map[string]*RTMPQualityLayer
	rtmpLayerCodec webrtc.RTPCodecCapability

	viewers map[string]*viewerState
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
		quality: media.DefaultPresetName,
		viewers: make(map[string]*viewerState),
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

// Quality returns the current quality preset name.
func (e *Engine) Quality() string {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return e.quality
}

// SetQuality sets the quality preset by key name. Returns false if the name is invalid.
func (e *Engine) SetQuality(name string) bool {
	if _, ok := media.Presets[name]; !ok {
		return false
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.quality = name
	return true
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
			// Don't set e.live here — let the video track handler do it.
			// Setting live before the video track is ready causes a race
			// where viewers connect via WHEP and get audio but no video.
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

		// Check for simulcast (RID present on track).
		if rid := remoteTrack.RID(); rid != "" {
			e.mu.Lock()
			if e.simulcastLayers == nil {
				e.simulcastLayers = make(map[string]*simulcastLayer)
			}
			layer := &simulcastLayer{
				remote:  remoteTrack,
				viewers: make(map[string]*webrtc.TrackLocalStaticRTP),
			}
			// For the high layer, set up an H264 fallback transcoder
			// so iOS/Safari viewers can watch the stream.
			if rid == "h" {
				layer.transcodeCh = make(chan *rtp.Packet, 300)
				go e.startSimulcastFallbackTranscode(layer.transcodeCh)
			}
			e.simulcastLayers[rid] = layer
			if !e.live {
				e.live = true
				e.streamer = user
				e.simulcastCodec = codec.RTPCodecCapability
			}
			e.mu.Unlock()

			log.Printf("rtc: simulcast layer %s: %s", rid, codec.MimeType)

			// Fan-out goroutine: read RTP from this layer and write to all subscribed viewers.
			buf := make([]byte, 1500)
			for {
				n, _, readErr := remoteTrack.Read(buf)
				if readErr != nil {
					log.Printf("rtc: simulcast layer %s ended: %v", rid, readErr)
					if layer.transcodeCh != nil {
						close(layer.transcodeCh)
					}
					return
				}
				pkt := &rtp.Packet{}
				if err := pkt.Unmarshal(buf[:n]); err != nil {
					continue
				}
				layer.mu.RLock()
				for _, vt := range layer.viewers {
					_ = vt.WriteRTP(pkt)
				}
				layer.mu.RUnlock()
				// Tee to H264 fallback transcoder if active.
				if layer.transcodeCh != nil {
					select {
					case layer.transcodeCh <- pkt.Clone():
					default: // drop if transcoder can't keep up
					}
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
	simulcastActive := len(e.simulcastLayers) > 0
	simulcastCodec := e.simulcastCodec
	h264Fallback := e.h264Fallback
	rtmpMQActive := len(e.rtmpLayers) > 0
	rtmpMQCodec := e.rtmpLayerCodec
	resourceID = e.nextResourceID("whep")
	e.mu.Unlock()

	// Check if the viewer supports VP8. iOS Safari only supports H264.
	viewerSupportsVP8 := strings.Contains(offerSDP, "VP8")

	pc, err := e.api.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		return "", "", fmt.Errorf("new peer connection: %w", err)
	}

	vs := &viewerState{pc: pc}

	if simulcastActive && !viewerSupportsVP8 && h264Fallback != nil {
		// Viewer doesn't support VP8 (e.g. iOS Safari) — use H264 fallback track.
		sender, err := pc.AddTrack(h264Fallback)
		if err != nil {
			pc.Close()
			return "", "", fmt.Errorf("add h264 fallback track: %w", err)
		}
		// Set codec preferences to H264 only.
		for _, tr := range pc.GetTransceivers() {
			if tr.Sender() == sender {
				if err := tr.SetCodecPreferences([]webrtc.RTPCodecParameters{{
					RTPCodecCapability: webrtc.RTPCodecCapability{
						MimeType:    webrtc.MimeTypeH264,
						ClockRate:   90000,
						SDPFmtpLine: "level-asymmetry-allowed=1;packetization-mode=1;profile-level-id=42e01f",
					},
					PayloadType: 0,
				}}); err != nil {
					log.Printf("rtc: SetCodecPreferences H264 fallback: %v", err)
				}
				break
			}
		}
		log.Printf("rtc: viewer %s using H264 fallback (no VP8 support)", resourceID)
	} else if simulcastActive {
		// Simulcast: create a per-viewer track and subscribe to best layer.
		viewerVideoTrack, err := webrtc.NewTrackLocalStaticRTP(
			simulcastCodec,
			"video", "tstream-sim",
		)
		if err != nil {
			pc.Close()
			return "", "", fmt.Errorf("create simulcast viewer track: %w", err)
		}

		sender, err := pc.AddTrack(viewerVideoTrack)
		if err != nil {
			pc.Close()
			return "", "", fmt.Errorf("add simulcast video track: %w", err)
		}

		// Set codec preferences to match simulcast codec.
		for _, tr := range pc.GetTransceivers() {
			if tr.Sender() == sender {
				if err := tr.SetCodecPreferences([]webrtc.RTPCodecParameters{{
					RTPCodecCapability: simulcastCodec,
					PayloadType:        0,
				}}); err != nil {
					log.Printf("rtc: SetCodecPreferences: %v", err)
				}
				break
			}
		}

		defaultRID := e.selectDefaultLayer()
		vs.videoTrack = viewerVideoTrack
		vs.currentLayer = defaultRID

		// Register in the layer's fan-out map.
		e.mu.RLock()
		if layer, ok := e.simulcastLayers[defaultRID]; ok {
			layer.mu.Lock()
			layer.viewers[resourceID] = viewerVideoTrack
			layer.mu.Unlock()
		}
		e.mu.RUnlock()

		log.Printf("rtc: viewer %s subscribed to simulcast layer %s", resourceID, defaultRID)

		// Read RTCP from viewer for bandwidth-based layer switching.
		go e.readViewerRTCP(resourceID, sender)
	} else if rtmpMQActive {
		// RTMP multi-quality: per-viewer track with layer selection.
		viewerVideoTrack, err := webrtc.NewTrackLocalStaticRTP(
			rtmpMQCodec,
			"video", "tstream-mq",
		)
		if err != nil {
			pc.Close()
			return "", "", fmt.Errorf("create rtmp-mq viewer track: %w", err)
		}

		sender, err := pc.AddTrack(viewerVideoTrack)
		if err != nil {
			pc.Close()
			return "", "", fmt.Errorf("add rtmp-mq video track: %w", err)
		}

		for _, tr := range pc.GetTransceivers() {
			if tr.Sender() == sender {
				if err := tr.SetCodecPreferences([]webrtc.RTPCodecParameters{{
					RTPCodecCapability: rtmpMQCodec,
					PayloadType:        0,
				}}); err != nil {
					log.Printf("rtc: SetCodecPreferences: %v", err)
				}
				break
			}
		}

		defaultRID := e.selectDefaultLayer()
		vs.videoTrack = viewerVideoTrack
		vs.currentLayer = defaultRID

		e.mu.RLock()
		if layer, ok := e.rtmpLayers[defaultRID]; ok {
			layer.mu.Lock()
			layer.viewers[resourceID] = viewerVideoTrack
			layer.mu.Unlock()
		}
		e.mu.RUnlock()

		log.Printf("rtc: viewer %s subscribed to RTMP quality layer %s", resourceID, defaultRID)

		go e.readViewerRTCP(resourceID, sender)
	} else if videoTrack != nil {
		// Non-simulcast, non-multi-quality: shared video track.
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
	e.viewers[resourceID] = vs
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

	if vs, ok := e.viewers[resourceID]; ok {
		vs.pc.Close()
		e.unsubLayerLocked(resourceID, vs)
		delete(e.viewers, resourceID)
		e.viewerCount.Add(-1)
		return
	}
}

func (e *Engine) removeViewer(resourceID string) {
	e.mu.Lock()
	defer e.mu.Unlock()

	if vs, ok := e.viewers[resourceID]; ok {
		vs.pc.Close()
		e.unsubLayerLocked(resourceID, vs)
		delete(e.viewers, resourceID)
		e.viewerCount.Add(-1)
	}
}

// unsubLayerLocked removes a viewer from its quality layer's fan-out map.
// Caller must hold e.mu.
func (e *Engine) unsubLayerLocked(resourceID string, vs *viewerState) {
	if vs.currentLayer == "" {
		return
	}
	if layer, ok := e.simulcastLayers[vs.currentLayer]; ok {
		layer.mu.Lock()
		delete(layer.viewers, resourceID)
		layer.mu.Unlock()
	}
	if layer, ok := e.rtmpLayers[vs.currentLayer]; ok {
		layer.mu.Lock()
		delete(layer.viewers, resourceID)
		layer.mu.Unlock()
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

	// Clear simulcast state.
	for _, layer := range e.simulcastLayers {
		layer.mu.Lock()
		for id := range layer.viewers {
			delete(layer.viewers, id)
		}
		layer.mu.Unlock()
	}
	e.simulcastLayers = nil
	e.h264Fallback = nil

	// Clear RTMP multi-quality state.
	for _, layer := range e.rtmpLayers {
		layer.mu.Lock()
		for id := range layer.viewers {
			delete(layer.viewers, id)
		}
		layer.mu.Unlock()
	}
	e.rtmpLayers = nil

	for id, vs := range e.viewers {
		vs.pc.Close()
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

// SetRTMPMultiQuality registers RTMP multi-quality layers and an audio track
// so that viewers can subscribe via WHEP with per-viewer quality selection.
func (e *Engine) SetRTMPMultiQuality(layers map[string]*RTMPQualityLayer, codec webrtc.RTPCodecCapability, audio *webrtc.TrackLocalStaticRTP, user *auth.UserInfo) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.rtmpLayers = layers
	e.rtmpLayerCodec = codec
	e.audioTrack = audio
	e.live = true
	e.streamer = user
}

// Stop shuts down all connections.
func (e *Engine) Stop() {
	e.StopPublisher()
}

// selectDefaultLayer returns the highest-quality RID available
// from either simulcast or RTMP quality layers.
func (e *Engine) selectDefaultLayer() string {
	e.mu.RLock()
	defer e.mu.RUnlock()
	for _, rid := range []string{"h", "m", "l"} {
		if _, ok := e.simulcastLayers[rid]; ok {
			return rid
		}
		if _, ok := e.rtmpLayers[rid]; ok {
			return rid
		}
	}
	for rid := range e.simulcastLayers {
		return rid
	}
	for rid := range e.rtmpLayers {
		return rid
	}
	return "h"
}

// readViewerRTCP reads RTCP packets from a viewer's sender and switches
// simulcast layers based on REMB bandwidth estimates.
func (e *Engine) readViewerRTCP(viewerID string, sender *webrtc.RTPSender) {
	for {
		packets, _, err := sender.ReadRTCP()
		if err != nil {
			return
		}
		for _, pkt := range packets {
			remb, ok := pkt.(*rtcp.ReceiverEstimatedMaximumBitrate)
			if !ok {
				continue
			}
			newRID := layerForBitrate(remb.Bitrate)

			e.mu.RLock()
			vs, exists := e.viewers[viewerID]
			e.mu.RUnlock()
			if !exists || vs.currentLayer == newRID {
				continue
			}

			e.switchViewerLayer(viewerID, newRID)
		}
	}
}

// layerForBitrate maps an estimated bitrate to a simulcast RID.
func layerForBitrate(bps float32) string {
	switch {
	case bps > 10_000_000:
		return "h"
	case bps > 4_000_000:
		return "m"
	default:
		return "l"
	}
}

// switchViewerLayer moves a viewer from its current quality layer to newRID.
// Works for both simulcast and RTMP multi-quality layers.
func (e *Engine) switchViewerLayer(viewerID, newRID string) {
	e.mu.Lock()
	vs, ok := e.viewers[viewerID]
	if !ok {
		e.mu.Unlock()
		return
	}
	oldRID := vs.currentLayer
	vs.currentLayer = newRID
	videoTrack := vs.videoTrack
	e.mu.Unlock()

	// Unsubscribe from old layer (check both simulcast and RTMP).
	if oldLayer, ok := e.simulcastLayers[oldRID]; ok {
		oldLayer.mu.Lock()
		delete(oldLayer.viewers, viewerID)
		oldLayer.mu.Unlock()
	}
	if oldLayer, ok := e.rtmpLayers[oldRID]; ok {
		oldLayer.mu.Lock()
		delete(oldLayer.viewers, viewerID)
		oldLayer.mu.Unlock()
	}

	// Subscribe to new layer.
	if newLayer, ok := e.simulcastLayers[newRID]; ok {
		newLayer.mu.Lock()
		newLayer.viewers[viewerID] = videoTrack
		newLayer.mu.Unlock()
	}
	if newLayer, ok := e.rtmpLayers[newRID]; ok {
		newLayer.mu.Lock()
		newLayer.viewers[viewerID] = videoTrack
		newLayer.mu.Unlock()
	}

	log.Printf("rtc: viewer %s switched from layer %s to %s", viewerID, oldRID, newRID)
}
