package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestNewStreamManager(t *testing.T) {
	sm := NewStreamManager()
	defer sm.Stop()

	if sm.hlsDir == "" {
		t.Fatal("hlsDir is empty")
	}
	if _, err := os.Stat(sm.hlsDir); os.IsNotExist(err) {
		t.Fatal("hlsDir does not exist")
	}
	if sm.IsLive() {
		t.Fatal("should not be live initially")
	}
	if sm.Streamer() != nil {
		t.Fatal("streamer should be nil initially")
	}
}

func TestStreamManagerHLSDir(t *testing.T) {
	sm := NewStreamManager()
	defer sm.Stop()

	dir := sm.HLSDir()
	if dir == "" {
		t.Fatal("HLSDir() returned empty string")
	}
	if dir != sm.hlsDir {
		t.Errorf("HLSDir() = %q, want %q", dir, sm.hlsDir)
	}
}

func TestStreamManagerViewerCount(t *testing.T) {
	sm := NewStreamManager()
	defer sm.Stop()

	if sm.ViewerCount() != 0 {
		t.Fatalf("initial viewer count = %d, want 0", sm.ViewerCount())
	}

	sm.AddViewer()
	sm.AddViewer()
	sm.AddViewer()
	if sm.ViewerCount() != 3 {
		t.Fatalf("viewer count = %d, want 3", sm.ViewerCount())
	}

	sm.RemoveViewer()
	if sm.ViewerCount() != 2 {
		t.Fatalf("viewer count = %d, want 2", sm.ViewerCount())
	}
}

func TestStreamManagerCleanHLS(t *testing.T) {
	sm := NewStreamManager()
	defer sm.Stop()

	// Create fake HLS files
	os.WriteFile(filepath.Join(sm.hlsDir, "stream.m3u8"), []byte("test"), 0644)
	os.WriteFile(filepath.Join(sm.hlsDir, "stream0.ts"), []byte("test"), 0644)
	os.WriteFile(filepath.Join(sm.hlsDir, "stream1.ts"), []byte("test"), 0644)
	os.WriteFile(filepath.Join(sm.hlsDir, "other.txt"), []byte("test"), 0644)

	sm.cleanHLS()

	entries, err := os.ReadDir(sm.hlsDir)
	if err != nil {
		t.Fatalf("ReadDir error: %v", err)
	}
	if len(entries) != 1 {
		t.Fatalf("expected 1 remaining file, got %d", len(entries))
	}
	if entries[0].Name() != "other.txt" {
		t.Fatalf("expected other.txt to remain, got %s", entries[0].Name())
	}
}

func TestStreamManagerCleanHLSEmpty(t *testing.T) {
	sm := NewStreamManager()
	defer sm.Stop()

	// cleanHLS on an already-empty dir should not error
	sm.cleanHLS()

	entries, err := os.ReadDir(sm.hlsDir)
	if err != nil {
		t.Fatalf("ReadDir error: %v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("expected 0 files, got %d", len(entries))
	}
}

func TestStreamManagerStop(t *testing.T) {
	sm := NewStreamManager()
	dir := sm.hlsDir

	sm.Stop()

	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatal("hlsDir should be removed after Stop")
	}
}

func TestStreamManagerConcurrentLive(t *testing.T) {
	sm := NewStreamManager()
	defer sm.Stop()

	// Simulate setting live state
	sm.mu.Lock()
	sm.live = true
	sm.streamer = &UserInfo{LoginName: "test"}
	sm.mu.Unlock()

	if !sm.IsLive() {
		t.Fatal("should be live")
	}
	if sm.Streamer() == nil {
		t.Fatal("streamer should not be nil")
	}
	if sm.Streamer().LoginName != "test" {
		t.Errorf("streamer LoginName = %q, want %q", sm.Streamer().LoginName, "test")
	}

	sm.StopStream()
	if sm.IsLive() {
		t.Fatal("should not be live after StopStream")
	}
	if sm.Streamer() != nil {
		t.Fatal("streamer should be nil after StopStream")
	}
}

func TestFindFreePort(t *testing.T) {
	port, err := findFreePort()
	if err != nil {
		t.Fatalf("findFreePort: %v", err)
	}
	if port <= 0 || port > 65535 {
		t.Fatalf("invalid port: %d", port)
	}

	// Should get a valid port on subsequent calls too
	port2, err := findFreePort()
	if err != nil {
		t.Fatalf("findFreePort second call: %v", err)
	}
	if port2 <= 0 || port2 > 65535 {
		t.Fatalf("invalid port on second call: %d", port2)
	}
}
