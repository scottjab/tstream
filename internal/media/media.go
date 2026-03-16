package media

import (
	"fmt"
	"log"
	"net"
	"os/exec"
	"strings"
)

// Video quality constants used by both transcode and RTMP paths.
// CRF mode lets ffmpeg allocate bits where they matter — more for motion,
// less for static scenes — with a hard maxrate ceiling.
const (
	VideoCRF     = "23"  // Quality target (lower = better, 18-28 typical)
	VideoMaxRate = "12M" // Hard ceiling prevents bandwidth spikes
	VideoBufSize = "24M" // 2x maxrate for smooth rate control
)

// HwEncoderResult holds the encoder name, extra args, video filter, and
// encoder-specific rate control flags (CRF is libx264-only; HW encoders
// use their own equivalents).
type HwEncoderResult struct {
	Encoder     string
	Args        []string
	VF          string   // video filter for scaling
	RateControl []string // encoder-specific rate control args
}

// HwEncoder probes ffmpeg for a hardware H.264 encoder and returns the encoder
// name and any extra flags needed. Falls back to libx264 software encoding.
func HwEncoder() HwEncoderResult {
	candidates := []struct {
		name        string
		args        []string
		vf          string
		probeVF     string
		rateControl []string
	}{
		{
			name:        "h264_nvenc",
			args:        []string{"-preset", "p1", "-tune", "ll"},
			vf:          "scale=-2:1080",
			rateControl: []string{"-rc", "vbr", "-cq", VideoCRF},
		},
		{
			name:        "h264_vaapi",
			args:        []string{"-vaapi_device", "/dev/dri/renderD128"},
			vf:          "format=nv12,hwupload,scale_vaapi=w=-2:h=1080",
			probeVF:     "format=nv12,hwupload",
			rateControl: []string{"-global_quality", VideoCRF},
		},
		{
			name:        "h264_qsv",
			args:        []string{"-preset", "veryfast"},
			vf:          "scale=-2:1080",
			rateControl: []string{"-global_quality", VideoCRF},
		},
	}

	enumCmd := exec.Command("ffmpeg", "-hide_banner", "-encoders")
	enumOut, err := enumCmd.Output()
	if err != nil {
		log.Printf("media: no hardware encoder found, using libx264")
		return HwEncoderResult{
			Encoder:     "libx264",
			Args:        []string{"-preset", "ultrafast", "-tune", "zerolatency"},
			VF:          "scale=-2:1080",
			RateControl: []string{"-crf", VideoCRF},
		}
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
			log.Printf("media: using hardware encoder %s", c.name)
			return HwEncoderResult{
				Encoder:     c.name,
				Args:        c.args,
				VF:          c.vf,
				RateControl: c.rateControl,
			}
		}
	}

	log.Printf("media: no hardware encoder found, using libx264")
	return HwEncoderResult{
		Encoder:     "libx264",
		Args:        []string{"-preset", "ultrafast", "-tune", "zerolatency"},
		VF:          "scale=-2:1080",
		RateControl: []string{"-crf", VideoCRF},
	}
}

// QualityPreset defines a named encoding quality level.
type QualityPreset struct {
	Name    string `json:"name"`
	Height  string `json:"height"`
	CRF     string `json:"crf"`
	MaxRate string `json:"maxRate"`
	BufSize string `json:"bufSize"`
}

// DefaultPresetName is the preset used when none is explicitly selected.
const DefaultPresetName = "high"

// Presets maps preset keys to their encoding parameters.
var Presets = map[string]QualityPreset{
	"source": {Name: "Source", Height: "1080", CRF: "20", MaxRate: "30M", BufSize: "60M"},
	"high":   {Name: "High", Height: "720", CRF: "23", MaxRate: "8M", BufSize: "16M"},
	"medium": {Name: "Medium", Height: "480", CRF: "26", MaxRate: "4M", BufSize: "8M"},
	"low":    {Name: "Low", Height: "360", CRF: "30", MaxRate: "2M", BufSize: "4M"},
}

// PresetNames returns the preset keys in order from highest to lowest quality.
func PresetNames() []string {
	return []string{"source", "high", "medium", "low"}
}

// WithPreset returns a copy of the HwEncoderResult adjusted for the given preset,
// replacing the scale height and CRF value in the rate control args.
func (h HwEncoderResult) WithPreset(p QualityPreset) HwEncoderResult {
	result := h
	result.VF = strings.Replace(h.VF, "1080", p.Height, 1)
	rc := make([]string, len(h.RateControl))
	copy(rc, h.RateControl)
	for i, v := range rc {
		if v == VideoCRF {
			rc[i] = p.CRF
		}
	}
	result.RateControl = rc
	return result
}

// MultiQualityFilterComplex builds a -filter_complex string that splits the
// input video into multiple scaled outputs for multi-quality RTMP encoding.
func (h HwEncoderResult) MultiQualityFilterComplex(heights []string) string {
	n := len(heights)
	var parts []string

	// Build the split filter. VAAPI needs hwupload before splitting.
	var splitStr string
	if h.Encoder == "h264_vaapi" {
		splitStr = fmt.Sprintf("[0:v]format=nv12,hwupload,split=%d", n)
	} else {
		splitStr = fmt.Sprintf("[0:v]split=%d", n)
	}
	for i := 0; i < n; i++ {
		splitStr += fmt.Sprintf("[v%d]", i)
	}
	parts = append(parts, splitStr)

	// Per-stream scale filters.
	for i, height := range heights {
		if h.Encoder == "h264_vaapi" {
			parts = append(parts, fmt.Sprintf("[v%d]scale_vaapi=w=-2:h=%s[out%d]", i, height, i))
		} else {
			parts = append(parts, fmt.Sprintf("[v%d]scale=-2:%s[out%d]", i, height, i))
		}
	}

	return strings.Join(parts, ";")
}

// RTMPQualityLevels returns the quality levels used for multi-quality RTMP encoding,
// mapped by RID (h/m/l) for compatibility with the simulcast layer selection.
func RTMPQualityLevels() []struct {
	RID    string
	Preset QualityPreset
} {
	return []struct {
		RID    string
		Preset QualityPreset
	}{
		{"h", Presets["high"]},
		{"m", Presets["medium"]},
		{"l", Presets["low"]},
	}
}

// FindFreePort finds an available TCP port by listening on :0.
func FindFreePort() (int, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	port := ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	return port, nil
}
