# CLAUDE.md

This file provides guidance to Claude Code (claude.ai/code) when working with code in this repository.

## Project Overview

tstream is a Twitch-like live streaming server that runs on a Tailscale network. It combines WebRTC (WHIP/WHEP) for sub-second latency streaming, RTMP ingest for OBS compatibility, server-side VP8→H264 transcoding, and WebSocket chat. Authentication is handled by Tailscale identity (no passwords).

## Build & Test Commands

```bash
go build ./...              # Build all packages
go test ./...               # Run all tests
go test -run TestName ./... # Run a single test
go build ./cmd/tstream      # Build just the binary
nix build .                 # Nix build (includes ffmpeg with HW encoding)
nix run .                   # Build and run via Nix
nix develop                 # Enter dev shell (Go 1.26, gopls, ffmpeg)
```

After adding or removing dependencies:
```bash
go mod vendor               # Re-vendor dependencies
nix hash path vendor/       # Get new hash for flake.nix vendorHash
```

## Runtime Flags

```bash
-hostname string        # Tailnet hostname (default: "tstream")
-data-dir string        # tsnet state directory
-broadcasters string    # Comma-separated allowed login names (empty = anyone)
-verbose bool           # Verbose logging
```

## Architecture

```
Browser (WHIP) ──→ rtc.Engine (SFU) ──→ Browser (WHEP)
OBS (RTMP:1935) ──→ stream.Manager ──→ ffmpeg ──→ rtc.Engine
Browser ←──→ chat.Hub (WebSocket) ←──→ Browser
All connections ──→ Tailscale tsnet (auth + encryption)
```

**Package structure:**
- `cmd/tstream/` — Entry point: starts tsnet, RTMP listener (:1935), HTTPS (:443)
- `assets.go` — Root-level `//go:embed web` (must be at repo root for embed path)
- `internal/server/` — HTTP routing, template rendering, RTMP accept loop
- `internal/rtc/` — WebRTC SFU (package `rtc` to avoid shadowing `pion/webrtc`): one publisher → N viewers via Pion. Handles WHIP (publish) and WHEP (subscribe). `engine.go` has the SFU logic, `transcode.go` has VP8→H264 transcode via ffmpeg pipe + h264reader + TrackLocalStaticSample
- `internal/stream/` — RTMP-to-WebRTC bridge: accepts OBS RTMP, runs ffmpeg to transcode to RTP, feeds into rtc.Engine
- `internal/chat/` — WebSocket chat hub with 50-message history buffer
- `internal/auth/` — Tailscale WhoIs identity extraction from HTTP requests and TCP connections
- `internal/media/` — Shared utilities: `FindFreePort()` and `HwEncoder()` (NVENC → VAAPI → QSV → libx264 detection)

**Dependency graph (no cycles):**
```
cmd/tstream → server, chat, rtc, stream, assets
server → auth, chat, rtc, stream
stream → auth, rtc, media
rtc → auth, media
chat → auth
media → (none)
auth → (none)
```

## Key Technical Details

**Video codec pipeline:** The MediaEngine registers VP8 (PT 96), H264 (PT 102), and Opus (PT 111). When a browser publishes VP8 (e.g. screen share), `startVideoTranscode` in `internal/rtc/transcode.go` decodes via ffmpeg and outputs raw H264 Annex-B to stdout. NAL units are parsed with Pion's h264reader, accumulated into complete access units (frames), and written via `TrackLocalStaticSample.WriteSample` so Pion handles RTP packetization. Frame boundaries are detected by VCL NAL types (1-5) and AUD/SPS markers.

**H264 SDPFmtpLine:** Must be `level-asymmetry-allowed=1;packetization-mode=1;profile-level-id=42e01f` — this must match between track creation and MediaEngine registration or Pion won't bind the correct payload type.

**Viewer codec restriction:** HandleWHEP uses `SetCodecPreferences` on the video transceiver to restrict the SDP answer to only the active track's codec, preventing ambiguous codec negotiation.

**videoTrack field:** `Engine.videoTrack` is typed as `webrtc.TrackLocal` (interface) because it may be either `TrackLocalStaticRTP` (H264 passthrough, RTMP) or `TrackLocalStaticSample` (transcode path). HandleWHEP uses a type switch to call `.Codec()`.

**RTMP path:** stream.Manager uses `media.FindFreePort()` for ephemeral ports. ffmpeg listens on RTMP (`-listen 1`), then a TCP proxy copies data between OBS and ffmpeg. RTP output goes to separate UDP listeners for video and audio tracks.

## Nix Build

The flake.nix uses `buildGoModule` with Go 1.26 and `subPackages = [ "cmd/tstream" ]`. The binary is wrapped with ffmpeg (including NVENC/VAAPI/VDPAU support on Linux) and GPU driver library paths. The `vendorHash` in flake.nix must be updated whenever `vendor/` contents change.

## Web Frontend

Embedded via `//go:embed web` in root `assets.go`. Templates in `web/templates/`, static assets in `web/static/`. The broadcast page (broadcast.js) handles both camera and screen share sources with optional microphone mixing. The viewer page (app.js) connects via WHEP with H264 codec preference.
