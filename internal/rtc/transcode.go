package rtc

import (
	"context"
	"errors"
	"log"
	"time"

	"github.com/asticode/go-astiav"
	"github.com/pion/rtp"
	"github.com/pion/rtp/codecs"
	"github.com/pion/webrtc/v4"
	"github.com/pion/webrtc/v4/pkg/media"
	"github.com/scottjab/tstream/internal/auth"
	mediautil "github.com/scottjab/tstream/internal/media"
)

// startVideoTranscode transcodes a VP8 video track to H264 using in-process
// libav (go-astiav) instead of an external ffmpeg subprocess.
func (e *Engine) startVideoTranscode(remoteTrack *webrtc.TrackRemote, user *auth.UserInfo) {
	h264Track, err := webrtc.NewTrackLocalStaticSample(
		webrtc.RTPCodecCapability{
			MimeType:    webrtc.MimeTypeH264,
			ClockRate:   90000,
			SDPFmtpLine: "level-asymmetry-allowed=1;packetization-mode=1;profile-level-id=42e01f",
		},
		"video", "tstream",
	)
	if err != nil {
		log.Printf("rtc: transcode: create h264 track: %v", err)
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

	go runLibavTranscode(ctx, cancel, remoteTrack, h264Track, e)
}

// startSimulcastFallbackTranscode creates an H264 fallback track by
// transcoding VP8 RTP packets teed from the highest simulcast layer.
// This allows viewers that don't support VP8 (e.g. iOS Safari) to watch.
func (e *Engine) startSimulcastFallbackTranscode(ch <-chan *rtp.Packet) {
	h264Track, err := webrtc.NewTrackLocalStaticSample(
		webrtc.RTPCodecCapability{
			MimeType:    webrtc.MimeTypeH264,
			ClockRate:   90000,
			SDPFmtpLine: "level-asymmetry-allowed=1;packetization-mode=1;profile-level-id=42e01f",
		},
		"video", "tstream-fallback",
	)
	if err != nil {
		log.Printf("rtc: fallback transcode: create h264 track: %v", err)
		return
	}

	e.mu.Lock()
	e.h264Fallback = h264Track
	e.mu.Unlock()

	log.Printf("rtc: starting H264 fallback transcoder for simulcast")
	runLibavTranscodeFromChannel(ch, h264Track, e, "source")
}

// runLibavTranscode reads VP8 RTP from a WebRTC TrackRemote, reassembles
// frames, decodes, scales, encodes to H264, and writes samples.
func runLibavTranscode(ctx context.Context, cancel context.CancelFunc, remoteTrack *webrtc.TrackRemote, h264Track *webrtc.TrackLocalStaticSample, e *Engine) {
	defer cancel()

	// Wrap the TrackRemote read into a channel so we can share the pipeline.
	ch := make(chan *rtp.Packet, 300)
	go func() {
		defer close(ch)
		buf := make([]byte, 1500)
		for {
			select {
			case <-ctx.Done():
				return
			default:
			}
			n, _, err := remoteTrack.Read(buf)
			if err != nil {
				log.Printf("rtc: transcode: publisher track ended: %v", err)
				return
			}
			pkt := &rtp.Packet{}
			if err := pkt.Unmarshal(buf[:n]); err != nil {
				continue
			}
			select {
			case ch <- pkt:
			case <-ctx.Done():
				return
			}
		}
	}()

	runLibavTranscodeFromChannel(ch, h264Track, e, "")
}

// runLibavTranscodeFromChannel is the shared VP8→H264 transcode pipeline.
// It reads pre-parsed RTP packets from a channel, reassembles VP8 frames,
// decodes with libvpx, scales, encodes to H264, and writes samples.
func runLibavTranscodeFromChannel(ch <-chan *rtp.Packet, h264Track *webrtc.TrackLocalStaticSample, e *Engine, presetOverride string) {
	presetName := presetOverride
	if presetName == "" {
		presetName = e.Quality()
	}
	preset := mediautil.Presets[presetName]

	// --- Decoder setup ---
	vp8Codec := astiav.FindDecoder(astiav.CodecIDVp8)
	if vp8Codec == nil {
		log.Printf("rtc: transcode: VP8 decoder not found")
		return
	}
	decCtx := astiav.AllocCodecContext(vp8Codec)
	if decCtx == nil {
		log.Printf("rtc: transcode: alloc decoder context failed")
		return
	}
	defer decCtx.Free()
	decCtx.SetThreadCount(2)
	if err := decCtx.Open(vp8Codec, nil); err != nil {
		log.Printf("rtc: transcode: open VP8 decoder: %v", err)
		return
	}

	// --- Encoder setup ---
	encoderName := pickH264Encoder()
	h264Enc := astiav.FindEncoderByName(encoderName)
	if h264Enc == nil {
		log.Printf("rtc: transcode: H264 encoder %q not found", encoderName)
		return
	}
	encCtx := astiav.AllocCodecContext(h264Enc)
	if encCtx == nil {
		log.Printf("rtc: transcode: alloc encoder context failed")
		return
	}
	defer encCtx.Free()

	targetHeight := 720
	switch preset.Height {
	case "1080":
		targetHeight = 1080
	case "720":
		targetHeight = 720
	case "480":
		targetHeight = 480
	case "360":
		targetHeight = 360
	}

	encCtx.SetHeight(targetHeight)
	encCtx.SetPixelFormat(astiav.PixelFormatYuv420P)
	encCtx.SetTimeBase(astiav.NewRational(1, 30))
	encCtx.SetFramerate(astiav.NewRational(30, 1))
	encCtx.SetGopSize(60)
	encCtx.SetThreadCount(0) // let libav pick optimal thread count

	// Allocate reusable libav objects.
	inPkt := astiav.AllocPacket()
	if inPkt == nil {
		log.Printf("rtc: transcode: alloc input packet failed")
		return
	}
	defer inPkt.Free()

	decodedFrame := astiav.AllocFrame()
	if decodedFrame == nil {
		log.Printf("rtc: transcode: alloc decoded frame failed")
		return
	}
	defer decodedFrame.Free()

	scaledFrame := astiav.AllocFrame()
	if scaledFrame == nil {
		log.Printf("rtc: transcode: alloc scaled frame failed")
		return
	}
	defer scaledFrame.Free()

	outPkt := astiav.AllocPacket()
	if outPkt == nil {
		log.Printf("rtc: transcode: alloc output packet failed")
		return
	}
	defer outPkt.Free()

	log.Printf("rtc: transcode: in-process VP8 → H264 (%s) at %dp", encoderName, targetHeight)

	// State for VP8 frame reassembly from RTP.
	var frameBuf []byte
	var frameCount int64
	const frameDuration = time.Second / 30

	encoderOpened := false
	needsScale := false
	var swsCtx *astiav.SoftwareScaleContext
	var pts int64
	vp8Depacketizer := &codecs.VP8Packet{}

	for rtpPacket := range ch {
		// Depacketize VP8 payload.
		vp8Payload, err := vp8Depacketizer.Unmarshal(rtpPacket.Payload)
		if err != nil {
			continue
		}

		// Start of new VP8 partition resets accumulator if we somehow
		// missed the marker bit on the previous frame.
		if vp8Depacketizer.S == 1 && vp8Depacketizer.PID == 0 && len(frameBuf) > 0 {
			frameBuf = frameBuf[:0]
		}

		frameBuf = append(frameBuf, vp8Payload...)

		// Marker bit signals the end of a complete VP8 frame.
		if !rtpPacket.Marker {
			continue
		}

		if len(frameBuf) == 0 {
			continue
		}

		// Feed to decoder.
		if err := inPkt.FromData(frameBuf); err != nil {
			log.Printf("rtc: transcode: packet from data: %v", err)
			frameBuf = frameBuf[:0]
			continue
		}
		inPkt.SetPts(pts)
		inPkt.SetDts(pts)

		if err := decCtx.SendPacket(inPkt); err != nil {
			log.Printf("rtc: transcode: send packet: %v", err)
			inPkt.Unref()
			frameBuf = frameBuf[:0]
			continue
		}
		inPkt.Unref()
		frameBuf = frameBuf[:0]

		// Drain decoded frames.
		for {
			if err := decCtx.ReceiveFrame(decodedFrame); err != nil {
				if !errors.Is(err, astiav.ErrEagain) && !errors.Is(err, astiav.ErrEof) {
					log.Printf("rtc: transcode: receive frame: %v", err)
				}
				break
			}

			// Lazy encoder init: we need the source dimensions.
			if !encoderOpened {
				srcW := decodedFrame.Width()
				srcH := decodedFrame.Height()
				srcFmt := decodedFrame.PixelFormat()

				targetWidth := srcW * targetHeight / srcH
				if targetWidth%2 != 0 {
					targetWidth++
				}
				encCtx.SetWidth(targetWidth)

				// Skip scaling entirely if dimensions and pixel format match.
				needsScale = srcW != targetWidth || srcH != targetHeight || srcFmt != astiav.PixelFormatYuv420P

				// Set encoder options for low-latency realtime encoding.
				encOpts := astiav.NewDictionary()
				defer encOpts.Free()
				if encoderName == "libx264" {
					encOpts.Set("preset", "ultrafast", astiav.NewDictionaryFlags())
					encOpts.Set("tune", "zerolatency", astiav.NewDictionaryFlags())
					encOpts.Set("crf", "23", astiav.NewDictionaryFlags())
				} else if encoderName == "h264_nvenc" {
					encOpts.Set("preset", "p1", astiav.NewDictionaryFlags())
					encOpts.Set("tune", "ll", astiav.NewDictionaryFlags())
					encOpts.Set("rc", "vbr", astiav.NewDictionaryFlags())
					encOpts.Set("cq", "23", astiav.NewDictionaryFlags())
				} else if encoderName == "h264_vaapi" {
					encOpts.Set("global_quality", "23", astiav.NewDictionaryFlags())
				} else if encoderName == "h264_qsv" {
					encOpts.Set("preset", "veryfast", astiav.NewDictionaryFlags())
					encOpts.Set("global_quality", "23", astiav.NewDictionaryFlags())
				}
				if err := encCtx.Open(h264Enc, encOpts); err != nil {
					log.Printf("rtc: transcode: open H264 encoder: %v", err)
					decodedFrame.Unref()
					return
				}
				encoderOpened = true

				if needsScale {
					var scaleErr error
					swsCtx, scaleErr = astiav.CreateSoftwareScaleContext(
						srcW, srcH, srcFmt,
						targetWidth, targetHeight, astiav.PixelFormatYuv420P,
						astiav.NewSoftwareScaleContextFlags(astiav.SoftwareScaleContextFlagBilinear),
					)
					if scaleErr != nil {
						log.Printf("rtc: transcode: create swscale context: %v", scaleErr)
						decodedFrame.Unref()
						return
					}
					defer swsCtx.Free()

					scaledFrame.SetWidth(targetWidth)
					scaledFrame.SetHeight(targetHeight)
					scaledFrame.SetPixelFormat(astiav.PixelFormatYuv420P)
					if err := scaledFrame.AllocBuffer(32); err != nil {
						log.Printf("rtc: transcode: alloc scaled frame buffer: %v", err)
						decodedFrame.Unref()
						return
					}
					log.Printf("rtc: transcode: initialized %dx%d → %dx%d (scaling)", srcW, srcH, targetWidth, targetHeight)
				} else {
					log.Printf("rtc: transcode: initialized %dx%d (no scaling needed)", srcW, srcH)
				}
			}

			// Scale if needed, otherwise encode decoded frame directly.
			encFrame := decodedFrame
			if needsScale {
				if err := swsCtx.ScaleFrame(decodedFrame, scaledFrame); err != nil {
					log.Printf("rtc: transcode: scale: %v", err)
					decodedFrame.Unref()
					continue
				}
				encFrame = scaledFrame
			}
			encFrame.SetPts(pts)
			pts++

			// Encode.
			if err := encCtx.SendFrame(encFrame); err != nil {
				log.Printf("rtc: transcode: send frame to encoder: %v", err)
				decodedFrame.Unref()
				continue
			}

			// Drain encoded packets.
			for {
				if err := encCtx.ReceivePacket(outPkt); err != nil {
					if !errors.Is(err, astiav.ErrEagain) && !errors.Is(err, astiav.ErrEof) {
						log.Printf("rtc: transcode: receive packet: %v", err)
					}
					break
				}

				frameCount++
				if frameCount <= 5 {
					log.Printf("rtc: transcode: frame#%d size=%d", frameCount, outPkt.Size())
				} else if frameCount%500 == 0 {
					log.Printf("rtc: transcode: forwarded %d frames", frameCount)
				}

				if err := h264Track.WriteSample(media.Sample{
					Data:     outPkt.Data(),
					Duration: frameDuration,
				}); err != nil {
					log.Printf("rtc: transcode: write sample: %v", err)
				}
				outPkt.Unref()
			}

			decodedFrame.Unref()
		}
	}
}

// pickH264Encoder probes for available H264 encoders via the linked libav
// libraries. Tries hardware encoders first, falls back to libx264.
func pickH264Encoder() string {
	candidates := []string{
		"h264_nvenc",
		"h264_vaapi",
		"h264_qsv",
		"h264_videotoolbox",
	}
	for _, name := range candidates {
		if enc := astiav.FindEncoderByName(name); enc != nil {
			return name
		}
	}
	return "libx264"
}
