package main

import (
	"testing"
)

func TestNewStreamManager(t *testing.T) {
	sm := NewStreamManager()
	defer sm.Stop()
	// StreamManager is now a thin wrapper; just verify it creates without error.
}

func TestFindFreePort(t *testing.T) {
	port, err := findFreePort()
	if err != nil {
		t.Fatalf("findFreePort: %v", err)
	}
	if port <= 0 || port > 65535 {
		t.Fatalf("invalid port: %d", port)
	}

	port2, err := findFreePort()
	if err != nil {
		t.Fatalf("findFreePort second call: %v", err)
	}
	if port2 <= 0 || port2 > 65535 {
		t.Fatalf("invalid port on second call: %d", port2)
	}
}
