package main

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"html/template"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"path/filepath"
	"strings"

	"github.com/coder/websocket"
	"tailscale.com/client/local"
	"tailscale.com/tsnet"
)

//go:embed web
var webFS embed.FS

// PageData is the data passed to HTML templates.
type PageData struct {
	User         *UserInfo
	Hostname     string
	IsLive       bool
	Streamer     *UserInfo
	CanBroadcast bool
	Viewers      int32
}

// Server is the main HTTP server holding all dependencies.
type Server struct {
	ts           *tsnet.Server
	lc           *local.Client
	chat         *ChatHub
	stream       *StreamManager
	broadcasters []string
	tmpl         *template.Template
}

// NewServer creates a new Server and parses embedded templates.
func NewServer(ts *tsnet.Server, lc *local.Client, chat *ChatHub, stream *StreamManager, broadcasters []string) *Server {
	tmpl, err := template.ParseFS(webFS, "web/templates/*.html")
	if err != nil {
		log.Fatalf("server: failed to parse templates: %v", err)
	}
	return &Server{
		ts:           ts,
		lc:           lc,
		chat:         chat,
		stream:       stream,
		broadcasters: broadcasters,
		tmpl:         tmpl,
	}
}

// Handler returns the HTTP handler with all routes registered.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()

	mux.HandleFunc("GET /", s.handleIndex)
	mux.HandleFunc("GET /watch", s.handleWatch)
	mux.HandleFunc("GET /broadcast", s.handleBroadcast)
	mux.HandleFunc("GET /api/status", s.handleStatus)
	mux.HandleFunc("GET /ws/chat", s.handleChatWS)
	mux.HandleFunc("GET /ws/broadcast", s.handleBroadcastWS)

	// HLS file server with CORS headers.
	mux.HandleFunc("GET /hls/", s.handleHLS)

	// Static file server from embedded FS.
	staticFS, err := fs.Sub(webFS, "web/static")
	if err != nil {
		log.Fatalf("server: failed to create static sub FS: %v", err)
	}
	mux.Handle("GET /static/", http.StripPrefix("/static/", http.FileServer(http.FS(staticFS))))

	return mux
}

func (s *Server) hostname() string {
	domains := s.ts.CertDomains()
	if len(domains) > 0 {
		return domains[0]
	}
	return "tstream"
}

func (s *Server) handleIndex(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}

	user, err := identifyRequest(r, s.lc)
	if err != nil {
		log.Printf("server: identify error: %v", err)
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	data := PageData{
		User:         user,
		Hostname:     s.hostname(),
		IsLive:       s.stream.IsLive(),
		Streamer:     s.stream.Streamer(),
		CanBroadcast: s.canBroadcast(user),
		Viewers:      s.stream.ViewerCount(),
	}

	if err := s.tmpl.ExecuteTemplate(w, "index.html", data); err != nil {
		log.Printf("server: template error: %v", err)
	}
}

func (s *Server) handleWatch(w http.ResponseWriter, r *http.Request) {
	user, err := identifyRequest(r, s.lc)
	if err != nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	data := PageData{
		User:         user,
		Hostname:     s.hostname(),
		IsLive:       s.stream.IsLive(),
		Streamer:     s.stream.Streamer(),
		CanBroadcast: s.canBroadcast(user),
		Viewers:      s.stream.ViewerCount(),
	}

	if err := s.tmpl.ExecuteTemplate(w, "viewer.html", data); err != nil {
		log.Printf("server: template error: %v", err)
	}
}

func (s *Server) handleBroadcast(w http.ResponseWriter, r *http.Request) {
	user, err := identifyRequest(r, s.lc)
	if err != nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	if !s.canBroadcast(user) {
		http.Error(w, "not authorized to broadcast", http.StatusForbidden)
		return
	}

	data := PageData{
		User:         user,
		Hostname:     s.hostname(),
		IsLive:       s.stream.IsLive(),
		Streamer:     s.stream.Streamer(),
		CanBroadcast: true,
		Viewers:      s.stream.ViewerCount(),
	}

	if err := s.tmpl.ExecuteTemplate(w, "broadcast.html", data); err != nil {
		log.Printf("server: template error: %v", err)
	}
}

func (s *Server) handleStatus(w http.ResponseWriter, r *http.Request) {
	status := struct {
		Live     bool      `json:"live"`
		Streamer *UserInfo `json:"streamer"`
		Viewers  int32     `json:"viewers"`
		Hostname string    `json:"hostname"`
	}{
		Live:     s.stream.IsLive(),
		Streamer: s.stream.Streamer(),
		Viewers:  s.stream.ViewerCount(),
		Hostname: s.hostname(),
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(status)
}

func (s *Server) handleHLS(w http.ResponseWriter, r *http.Request) {
	// CORS headers
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Cache-Control", "no-cache")

	// Set correct content type based on file extension.
	name := filepath.Base(r.URL.Path)
	switch {
	case strings.HasSuffix(name, ".m3u8"):
		w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
	case strings.HasSuffix(name, ".ts"):
		w.Header().Set("Content-Type", "video/mp2t")
	}

	// Serve from HLS directory.
	handler := http.StripPrefix("/hls/", http.FileServer(http.Dir(s.stream.HLSDir())))
	handler.ServeHTTP(w, r)
}

func (s *Server) handleChatWS(w http.ResponseWriter, r *http.Request) {
	user, err := identifyRequest(r, s.lc)
	if err != nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	conn, err := websocket.Accept(w, r, nil)
	if err != nil {
		log.Printf("server: websocket accept error: %v", err)
		return
	}

	client := &ChatClient{
		hub:  s.chat,
		conn: conn,
		user: user,
		send: make(chan []byte, 256),
	}

	s.chat.register <- client

	ctx := r.Context()
	go client.writePump(ctx)
	client.readPump(ctx)
}

func (s *Server) handleBroadcastWS(w http.ResponseWriter, r *http.Request) {
	user, err := identifyRequest(r, s.lc)
	if err != nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	if !s.canBroadcast(user) {
		http.Error(w, "not authorized to broadcast", http.StatusForbidden)
		return
	}

	conn, err := websocket.Accept(w, r, nil)
	if err != nil {
		log.Printf("server: websocket accept error: %v", err)
		return
	}
	conn.SetReadLimit(10 << 20) // 10 MB

	pr, pw := io.Pipe()

	ctx := r.Context()

	// Read binary WebSocket messages and write to pipe.
	go func() {
		defer pw.Close()
		for {
			_, data, err := conn.Read(ctx)
			if err != nil {
				if websocket.CloseStatus(err) != websocket.StatusNormalClosure {
					log.Printf("server: broadcast ws read error: %v", err)
				}
				return
			}
			if _, err := pw.Write(data); err != nil {
				return
			}
		}
	}()

	if err := s.stream.StartBrowserStream(ctx, pr, user); err != nil {
		log.Printf("server: browser stream error: %v", err)
	}

	conn.Close(websocket.StatusNormalClosure, "stream ended")
}

// AcceptRTMP accepts incoming RTMP TCP connections from the listener.
func (s *Server) AcceptRTMP(ctx context.Context, ln net.Listener) {
	for {
		conn, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return
			}
			log.Printf("server: rtmp accept error: %v", err)
			continue
		}

		user, err := identifyConn(ctx, conn.RemoteAddr().String(), s.lc)
		if err != nil {
			log.Printf("server: rtmp identify error: %v", err)
			conn.Close()
			continue
		}

		if !s.canBroadcast(user) {
			log.Printf("server: rtmp denied for %s", user.LoginName)
			conn.Close()
			continue
		}

		log.Printf("server: RTMP connection from %s", user.LoginName)
		go func() {
			if err := s.stream.StartRTMPStream(ctx, conn, user); err != nil {
				log.Printf("server: rtmp stream error: %v", err)
			}
		}()
	}
}

// canBroadcast checks if a user is allowed to broadcast.
func (s *Server) canBroadcast(user *UserInfo) bool {
	if len(s.broadcasters) == 0 {
		return true
	}
	for _, b := range s.broadcasters {
		if strings.EqualFold(b, user.LoginName) {
			return true
		}
	}
	return false
}
