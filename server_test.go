package main

import (
	"testing"
)

func TestCanBroadcast(t *testing.T) {
	tests := []struct {
		name         string
		broadcasters []string
		user         *UserInfo
		want         bool
	}{
		{"empty list allows anyone", nil, &UserInfo{LoginName: "alice"}, true},
		{"empty slice allows anyone", []string{}, &UserInfo{LoginName: "bob"}, true},
		{"allowed user", []string{"alice", "bob"}, &UserInfo{LoginName: "alice"}, true},
		{"second allowed user", []string{"alice", "bob"}, &UserInfo{LoginName: "bob"}, true},
		{"denied user", []string{"alice"}, &UserInfo{LoginName: "bob"}, false},
		{"case insensitive match", []string{"Alice"}, &UserInfo{LoginName: "alice"}, true},
		{"case insensitive reverse", []string{"alice"}, &UserInfo{LoginName: "Alice"}, true},
		{"single broadcaster allowed", []string{"streamer"}, &UserInfo{LoginName: "streamer"}, true},
		{"single broadcaster denied", []string{"streamer"}, &UserInfo{LoginName: "viewer"}, false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := &Server{broadcasters: tt.broadcasters}
			got := s.canBroadcast(tt.user)
			if got != tt.want {
				t.Errorf("canBroadcast() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestWebRTCEngineState(t *testing.T) {
	engine := NewWebRTCEngine()
	defer engine.Stop()

	if engine.IsLive() {
		t.Error("should not be live initially")
	}
	if engine.ViewerCount() != 0 {
		t.Error("viewer count should be 0 initially")
	}
	if engine.Streamer() != nil {
		t.Error("streamer should be nil initially")
	}

	engine.AddViewer()
	engine.AddViewer()
	if engine.ViewerCount() != 2 {
		t.Errorf("viewer count = %d, want 2", engine.ViewerCount())
	}

	engine.RemoveViewer()
	if engine.ViewerCount() != 1 {
		t.Errorf("viewer count = %d, want 1", engine.ViewerCount())
	}
}

func TestPageData(t *testing.T) {
	user := &UserInfo{
		LoginName:   "viewer",
		DisplayName: "Viewer",
	}
	streamer := &UserInfo{
		LoginName:   "streamer",
		DisplayName: "Streamer",
	}

	data := PageData{
		User:         user,
		Hostname:     "tstream.example.com",
		IsLive:       true,
		Streamer:     streamer,
		CanBroadcast: false,
		Viewers:      5,
	}

	if data.User.LoginName != "viewer" {
		t.Errorf("User.LoginName = %q, want %q", data.User.LoginName, "viewer")
	}
	if data.Hostname != "tstream.example.com" {
		t.Errorf("Hostname = %q, want %q", data.Hostname, "tstream.example.com")
	}
	if !data.IsLive {
		t.Error("IsLive should be true")
	}
	if data.Streamer.LoginName != "streamer" {
		t.Errorf("Streamer.LoginName = %q, want %q", data.Streamer.LoginName, "streamer")
	}
	if data.CanBroadcast {
		t.Error("CanBroadcast should be false")
	}
	if data.Viewers != 5 {
		t.Errorf("Viewers = %d, want 5", data.Viewers)
	}
}
