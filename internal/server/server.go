package server

import (
	"context"
	"crypto/rand"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"html/template"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"strings"

	"github.com/coder/websocket"
	"tailscale.com/client/local"
	"tailscale.com/tsnet"

	"github.com/scottjab/tstream/internal/auth"
	"github.com/scottjab/tstream/internal/chat"
	"github.com/scottjab/tstream/internal/media"
	"github.com/scottjab/tstream/internal/rtc"
	"github.com/scottjab/tstream/internal/stream"
)

// PageData is the data passed to HTML templates.
type PageData struct {
	User         *auth.UserInfo
	Hostname     string
	IsLive       bool
	Streamer     *auth.UserInfo
	CanBroadcast bool
	Viewers      int32
	StreamKey    string
}

// Server is the main HTTP server holding all dependencies.
type Server struct {
	ts           *tsnet.Server
	lc           *local.Client
	chat         *chat.Hub
	engine       *rtc.Engine
	stream       *stream.Manager
	broadcasters []string
	tmpl         *template.Template
	streamKey    string
}

// New creates a new Server and parses embedded templates.
func New(ts *tsnet.Server, lc *local.Client, chatHub *chat.Hub, engine *rtc.Engine, streamMgr *stream.Manager, broadcasters []string, webFS embed.FS) *Server {
	tmpl, err := template.ParseFS(webFS, "web/templates/*.html")
	if err != nil {
		log.Fatalf("server: failed to parse templates: %v", err)
	}

	keyBytes := make([]byte, 16)
	if _, err := rand.Read(keyBytes); err != nil {
		log.Fatalf("server: generate stream key: %v", err)
	}
	streamKey := "tstream-" + hex.EncodeToString(keyBytes)

	return &Server{
		ts:           ts,
		lc:           lc,
		chat:         chatHub,
		engine:       engine,
		stream:       streamMgr,
		broadcasters: broadcasters,
		tmpl:         tmpl,
		streamKey:    streamKey,
	}
}

// Handler returns the HTTP handler with all routes registered.
func (s *Server) Handler(webFS embed.FS) http.Handler {
	mux := http.NewServeMux()

	mux.HandleFunc("GET /", s.handleIndex)
	mux.HandleFunc("GET /watch", s.handleWatch)
	mux.HandleFunc("GET /broadcast", s.handleBroadcast)
	mux.HandleFunc("GET /api/status", s.handleStatus)
	mux.HandleFunc("GET /ws/chat", s.handleChatWS)

	mux.HandleFunc("POST /api/title", s.handleSetTitle)
	mux.HandleFunc("GET /api/quality", s.handleGetQuality)
	mux.HandleFunc("POST /api/quality", s.handleSetQuality)

	mux.HandleFunc("POST /whip", s.handleWHIP)
	mux.HandleFunc("DELETE /whip/resource/{id}", s.handleWHIPDelete)
	mux.HandleFunc("POST /whep", s.handleWHEP)
	mux.HandleFunc("DELETE /whep/resource/{id}", s.handleWHEPDelete)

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

	user, err := auth.IdentifyRequest(r, s.lc)
	if err != nil {
		log.Printf("server: identify error: %v", err)
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	data := PageData{
		User:         user,
		Hostname:     s.hostname(),
		IsLive:       s.engine.IsLive(),
		Streamer:     s.engine.Streamer(),
		CanBroadcast: s.canBroadcast(user),
		Viewers:      s.engine.ViewerCount(),
	}

	if err := s.tmpl.ExecuteTemplate(w, "index.html", data); err != nil {
		log.Printf("server: template error: %v", err)
	}
}

func (s *Server) handleWatch(w http.ResponseWriter, r *http.Request) {
	user, err := auth.IdentifyRequest(r, s.lc)
	if err != nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	data := PageData{
		User:         user,
		Hostname:     s.hostname(),
		IsLive:       s.engine.IsLive(),
		Streamer:     s.engine.Streamer(),
		CanBroadcast: s.canBroadcast(user),
		Viewers:      s.engine.ViewerCount(),
	}

	if err := s.tmpl.ExecuteTemplate(w, "viewer.html", data); err != nil {
		log.Printf("server: template error: %v", err)
	}
}

func (s *Server) handleBroadcast(w http.ResponseWriter, r *http.Request) {
	user, err := auth.IdentifyRequest(r, s.lc)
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
		StreamKey:    s.streamKey,
		IsLive:       s.engine.IsLive(),
		Streamer:     s.engine.Streamer(),
		CanBroadcast: true,
		Viewers:      s.engine.ViewerCount(),
	}

	if err := s.tmpl.ExecuteTemplate(w, "broadcast.html", data); err != nil {
		log.Printf("server: template error: %v", err)
	}
}

func (s *Server) handleStatus(w http.ResponseWriter, r *http.Request) {
	status := struct {
		Live     bool           `json:"live"`
		Streamer *auth.UserInfo `json:"streamer"`
		Viewers  int32          `json:"viewers"`
		Hostname string         `json:"hostname"`
		Title    string         `json:"title"`
		Quality  string         `json:"quality"`
	}{
		Live:     s.engine.IsLive(),
		Streamer: s.engine.Streamer(),
		Viewers:  s.engine.ViewerCount(),
		Hostname: s.hostname(),
		Title:    s.engine.Title(),
		Quality:  s.engine.Quality(),
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(status)
}

func (s *Server) handleSetTitle(w http.ResponseWriter, r *http.Request) {
	user, err := auth.IdentifyRequest(r, s.lc)
	if err != nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	if !s.canBroadcast(user) {
		http.Error(w, "not authorized", http.StatusForbidden)
		return
	}

	var req struct {
		Title string `json:"title"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}

	s.engine.SetTitle(req.Title)
	w.WriteHeader(http.StatusOK)
}

func (s *Server) handleGetQuality(w http.ResponseWriter, r *http.Request) {
	resp := struct {
		Current string                    `json:"current"`
		Presets map[string]media.QualityPreset `json:"presets"`
		Order   []string                  `json:"order"`
	}{
		Current: s.engine.Quality(),
		Presets: media.Presets,
		Order:   media.PresetNames(),
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(resp)
}

func (s *Server) handleSetQuality(w http.ResponseWriter, r *http.Request) {
	user, err := auth.IdentifyRequest(r, s.lc)
	if err != nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	if !s.canBroadcast(user) {
		http.Error(w, "not authorized", http.StatusForbidden)
		return
	}

	var req struct {
		Quality string `json:"quality"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}

	if !s.engine.SetQuality(req.Quality) {
		http.Error(w, "invalid quality preset", http.StatusBadRequest)
		return
	}

	log.Printf("server: quality set to %q by %s", req.Quality, user.LoginName)
	w.WriteHeader(http.StatusOK)
}

func (s *Server) handleWHIP(w http.ResponseWriter, r *http.Request) {
	user, err := auth.IdentifyRequest(r, s.lc)
	if err != nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	if !s.canBroadcast(user) {
		http.Error(w, "not authorized to broadcast", http.StatusForbidden)
		return
	}

	if ct := r.Header.Get("Content-Type"); !strings.HasPrefix(ct, "application/sdp") {
		http.Error(w, "Content-Type must be application/sdp", http.StatusUnsupportedMediaType)
		return
	}

	body, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, "failed to read body", http.StatusBadRequest)
		return
	}

	answerSDP, resourceID, err := s.engine.HandleWHIP(string(body), user)
	if err != nil {
		log.Printf("server: WHIP error: %v", err)
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}

	w.Header().Set("Content-Type", "application/sdp")
	w.Header().Set("Location", "/whip/resource/"+resourceID)
	w.WriteHeader(http.StatusCreated)
	w.Write([]byte(answerSDP))
}

func (s *Server) handleWHIPDelete(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	s.engine.DeleteSession(id)
	s.engine.StopPublisher()
	w.WriteHeader(http.StatusOK)
}

func (s *Server) handleWHEP(w http.ResponseWriter, r *http.Request) {
	_, err := auth.IdentifyRequest(r, s.lc)
	if err != nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	if ct := r.Header.Get("Content-Type"); !strings.HasPrefix(ct, "application/sdp") {
		http.Error(w, "Content-Type must be application/sdp", http.StatusUnsupportedMediaType)
		return
	}

	body, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, "failed to read body", http.StatusBadRequest)
		return
	}

	answerSDP, resourceID, err := s.engine.HandleWHEP(string(body))
	if err != nil {
		log.Printf("server: WHEP error: %v", err)
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}

	w.Header().Set("Content-Type", "application/sdp")
	w.Header().Set("Location", "/whep/resource/"+resourceID)
	w.WriteHeader(http.StatusCreated)
	w.Write([]byte(answerSDP))
}

func (s *Server) handleWHEPDelete(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	s.engine.DeleteSession(id)
	w.WriteHeader(http.StatusOK)
}

func (s *Server) handleChatWS(w http.ResponseWriter, r *http.Request) {
	user, err := auth.IdentifyRequest(r, s.lc)
	if err != nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	conn, err := websocket.Accept(w, r, nil)
	if err != nil {
		log.Printf("server: websocket accept error: %v", err)
		return
	}

	client := &chat.Client{
		Hub:  s.chat,
		Conn: conn,
		User: user,
		Send: make(chan []byte, 256),
	}

	s.chat.Register <- client

	ctx := r.Context()
	go client.WritePump(ctx)
	client.ReadPump(ctx)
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

		user, err := auth.IdentifyConn(ctx, conn.RemoteAddr().String(), s.lc)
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
			if err := s.stream.StartRTMPStream(ctx, conn, user, s.engine); err != nil {
				log.Printf("server: rtmp stream error: %v", err)
			}
		}()
	}
}

func (s *Server) canBroadcast(user *auth.UserInfo) bool {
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
