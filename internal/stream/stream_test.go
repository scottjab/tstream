package stream

import (
	"testing"
)

func TestNewManager(t *testing.T) {
	sm := NewManager()
	defer sm.Stop()
}
