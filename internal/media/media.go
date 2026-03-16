package media

import (
	"log"
	"net"
	"os/exec"
	"strings"
)

// Video bitrate constants used by both transcode and RTMP paths.
const (
	VideoBitrate    = "10M"
	VideoMaxRate    = "14M"
	VideoBufSize    = "20M"
)

// HwEncoderResult holds the encoder name, extra args, and video filter for scaling.
type HwEncoderResult struct {
	Encoder string
	Args    []string
	VF      string // video filter for scaling
}

// HwEncoder probes ffmpeg for a hardware H.264 encoder and returns the encoder
// name and any extra flags needed. Falls back to libx264 software encoding.
func HwEncoder() HwEncoderResult {
	candidates := []struct {
		name    string
		args    []string
		vf      string
		probeVF string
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

	enumCmd := exec.Command("ffmpeg", "-hide_banner", "-encoders")
	enumOut, err := enumCmd.Output()
	if err != nil {
		log.Printf("media: no hardware encoder found, using libx264")
		return HwEncoderResult{"libx264", []string{"-preset", "ultrafast", "-tune", "zerolatency"}, "scale=-2:1080"}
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
			return HwEncoderResult{c.name, c.args, c.vf}
		}
	}

	log.Printf("media: no hardware encoder found, using libx264")
	return HwEncoderResult{"libx264", []string{"-preset", "ultrafast", "-tune", "zerolatency"}, "scale=-2:1080"}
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
