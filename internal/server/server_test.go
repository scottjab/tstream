package server

import (
	"testing"

	"github.com/scottjab/tstream/internal/auth"
)

func TestCanBroadcast(t *testing.T) {
	tests := []struct {
		name         string
		broadcasters []string
		user         *auth.UserInfo
		want         bool
	}{
		{"empty list allows anyone", nil, &auth.UserInfo{LoginName: "alice"}, true},
		{"empty slice allows anyone", []string{}, &auth.UserInfo{LoginName: "bob"}, true},
		{"allowed user", []string{"alice", "bob"}, &auth.UserInfo{LoginName: "alice"}, true},
		{"second allowed user", []string{"alice", "bob"}, &auth.UserInfo{LoginName: "bob"}, true},
		{"denied user", []string{"alice"}, &auth.UserInfo{LoginName: "bob"}, false},
		{"case insensitive match", []string{"Alice"}, &auth.UserInfo{LoginName: "alice"}, true},
		{"case insensitive reverse", []string{"alice"}, &auth.UserInfo{LoginName: "Alice"}, true},
		{"single broadcaster allowed", []string{"streamer"}, &auth.UserInfo{LoginName: "streamer"}, true},
		{"single broadcaster denied", []string{"streamer"}, &auth.UserInfo{LoginName: "viewer"}, false},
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

func TestPageData(t *testing.T) {
	user := &auth.UserInfo{
		LoginName:   "viewer",
		DisplayName: "Viewer",
	}
	streamer := &auth.UserInfo{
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
