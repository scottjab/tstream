package rtc

import (
	"context"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/pion/webrtc/v4"
	"github.com/pion/webrtc/v4/pkg/media"
	"github.com/pion/webrtc/v4/pkg/media/h264reader"
	"github.com/scottjab/tstream/internal/auth"
	mediautil "github.com/scottjab/tstream/internal/media"
)

// startVideoTranscode transcodes a VP8/VP9 video track to H264 via ffmpeg.
func (e *Engine) startVideoTranscode(remoteTrack *webrtc.TrackRemote, user *auth.UserInfo) {
	inPort, err := mediautil.FindFreePort()
	if err != nil {
		log.Printf("rtc: transcode: find input port: %v", err)
		return
	}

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

	sdpContent := fmt.Sprintf("v=0\r\no=- 0 0 IN IP4 127.0.0.1\r\ns=tstream\r\nc=IN IP4 127.0.0.1\r\nt=0 0\r\nm=video %d RTP/AVP %d\r\na=rtpmap:%s\r\n",
		inPort, codec.PayloadType, rtpMap)

	sdpFile, err := os.CreateTemp("", "tstream-transcode-*.sdp")
	if err != nil {
		log.Printf("rtc: transcode: create sdp file: %v", err)
		cancel()
		return
	}
	sdpPath := sdpFile.Name()
	sdpFile.WriteString(sdpContent)
	sdpFile.Close()

	preset := mediautil.Presets[e.Quality()]
	hw := mediautil.HwEncoder().WithPreset(preset)

	ffArgs := []string{
		"-fflags", "nobuffer",
		"-flags", "low_delay",
		"-probesize", "5000000",
		"-analyzeduration", "5000000",
		"-protocol_whitelist", "file,rtp,udp",
		"-threads", "4",
		"-i", sdpPath,
	}
	ffArgs = append(ffArgs, hw.Args...)
	ffArgs = append(ffArgs,
		"-vf", hw.VF,
		"-c:v", hw.Encoder,
	)
	ffArgs = append(ffArgs, hw.RateControl...)
	ffArgs = append(ffArgs,
		"-maxrate", preset.MaxRate,
		"-bufsize", preset.BufSize,
		"-g", "60",
		"-fps_mode", "cfr",
		"-r", "30",
		"-an",
		"-f", "h264",
		"pipe:1",
	)

	cmd := exec.CommandContext(ctx, "ffmpeg", ffArgs...)
	cmd.Stderr = os.Stderr

	h264Pipe, err := cmd.StdoutPipe()
	if err != nil {
		log.Printf("rtc: transcode: stdout pipe: %v", err)
		os.Remove(sdpPath)
		cancel()
		return
	}

	if err := cmd.Start(); err != nil {
		log.Printf("rtc: transcode: start ffmpeg: %v", err)
		os.Remove(sdpPath)
		cancel()
		return
	}

	log.Printf("rtc: transcoding %s -> H264 via %s (in :%d, pipe output)", codecName, hw.Encoder, inPort)
	log.Printf("rtc: ffmpeg args: %v", ffArgs)

	// Goroutine: read H264 NAL units from ffmpeg's stdout, accumulate them
	// into complete access units (frames), and write each frame as one sample.
	go func() {
		reader, err := h264reader.NewReader(h264Pipe)
		if err != nil {
			log.Printf("rtc: transcode: create h264reader: %v", err)
			return
		}
		const frameDuration = time.Second / 30
		annexBPrefix := []byte{0x00, 0x00, 0x00, 0x01}
		var frameBuf []byte
		var frameCount int64
		var nalCount int64
		var hasVCL bool

		flushFrame := func() {
			if len(frameBuf) == 0 {
				return
			}
			frameCount++
			if frameCount <= 5 {
				log.Printf("rtc: transcode: frame#%d size=%d", frameCount, len(frameBuf))
			} else if frameCount%500 == 0 {
				log.Printf("rtc: transcode: forwarded %d frames (%d NALs)", frameCount, nalCount)
			}
			if err := h264Track.WriteSample(media.Sample{
				Data:     frameBuf,
				Duration: frameDuration,
			}); err != nil {
				log.Printf("rtc: transcode: WriteSample error at frame %d: %v", frameCount, err)
			}
			frameBuf = nil
			hasVCL = false
		}

		for {
			nal, err := reader.NextNAL()
			if err != nil {
				flushFrame()
				if err != io.EOF {
					log.Printf("rtc: transcode: h264reader ended after %d NALs: %v", nalCount, err)
				}
				return
			}
			nalCount++

			nalType := nal.UnitType
			isVCL := nalType >= h264reader.NalUnitTypeCodedSliceNonIdr &&
				nalType <= h264reader.NalUnitTypeCodedSliceIdr
			isAUBoundary := nalType == h264reader.NalUnitTypeAUD ||
				nalType == h264reader.NalUnitTypeSPS

			if ((isVCL && hasVCL) || isAUBoundary) && len(frameBuf) > 0 {
				flushFrame()
			}
			if isVCL {
				hasVCL = true
			}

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
			log.Printf("rtc: transcode: resolve input addr: %v", err)
			return
		}
		inConn, err := net.ListenPacket("udp", "127.0.0.1:0")
		if err != nil {
			log.Printf("rtc: transcode: create sender socket: %v", err)
			return
		}
		defer inConn.Close()

		buf := make([]byte, 1500)
		for {
			n, _, readErr := remoteTrack.Read(buf)
			if readErr != nil {
				log.Printf("rtc: transcode: publisher track ended: %v", readErr)
				return
			}
			if _, writeErr := inConn.WriteTo(buf[:n], inAddr); writeErr != nil {
				log.Printf("rtc: transcode: write to ffmpeg: %v", writeErr)
				return
			}
		}
	}()
}
