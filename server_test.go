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

func TestHandleStatus(t *testing.T) {
	sm := NewStreamManager()
	defer sm.Stop()

	// Validate stream manager state used by the status endpoint
	if sm.IsLive() {
		t.Error("should not be live initially")
	}
	if sm.ViewerCount() != 0 {
		t.Error("viewer count should be 0 initially")
	}
	if sm.Streamer() != nil {
		t.Error("streamer should be nil initially")
	}

	// Simulate live state
	sm.mu.Lock()
	sm.live = true
	sm.streamer = &UserInfo{LoginName: "broadcaster", DisplayName: "Broadcaster"}
	sm.mu.Unlock()
	sm.AddViewer()
	sm.AddViewer()

	if !sm.IsLive() {
		t.Error("should be live after setting state")
	}
	if sm.ViewerCount() != 2 {
		t.Errorf("viewer count = %d, want 2", sm.ViewerCount())
	}
	if sm.Streamer() == nil {
		t.Error("streamer should not be nil")
	}
	if sm.Streamer().LoginName != "broadcaster" {
		t.Errorf("streamer LoginName = %q, want %q", sm.Streamer().LoginName, "broadcaster")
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
