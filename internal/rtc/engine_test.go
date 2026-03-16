package rtc

import (
	"testing"
)

func TestEngineState(t *testing.T) {
	engine := NewEngine()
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
