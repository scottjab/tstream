package chat

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/scottjab/tstream/internal/auth"
)

func TestNewHub(t *testing.T) {
	hub := NewHub()
	if hub == nil {
		t.Fatal("NewHub returned nil")
	}
	if hub.clients == nil {
		t.Fatal("clients map is nil")
	}
	if hub.Broadcast == nil {
		t.Fatal("broadcast channel is nil")
	}
	if hub.Register == nil {
		t.Fatal("register channel is nil")
	}
	if hub.Unregister == nil {
		t.Fatal("unregister channel is nil")
	}
	if hub.history == nil {
		t.Fatal("history slice is nil")
	}
}

func TestHubRegisterUnregister(t *testing.T) {
	hub := NewHub()
	go hub.Run()

	client := &Client{
		Hub:  hub,
		User: &auth.UserInfo{LoginName: "test", DisplayName: "Test User"},
		Send: make(chan []byte, 256),
	}

	// Register
	hub.Register <- client
	time.Sleep(50 * time.Millisecond)

	// Should receive the join system message
	var joinMsg Message
	select {
	case data := <-client.Send:
		if err := json.Unmarshal(data, &joinMsg); err != nil {
			t.Fatalf("unmarshal join message: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("timeout waiting for join message")
	}

	if joinMsg.Type != "system" {
		t.Errorf("join message type = %q, want %q", joinMsg.Type, "system")
	}
	if joinMsg.Content != "joined the chat" {
		t.Errorf("join message content = %q, want %q", joinMsg.Content, "joined the chat")
	}
	if joinMsg.User != "Test User" {
		t.Errorf("join message user = %q, want %q", joinMsg.User, "Test User")
	}

	// Unregister
	hub.Unregister <- client
	time.Sleep(50 * time.Millisecond)

	// Channel should be closed
	_, ok := <-client.Send
	if ok {
		select {
		case _, stillOpen := <-client.Send:
			if stillOpen {
				t.Error("send channel should be closed after unregister")
			}
		default:
		}
	}
}

func TestHubBroadcast(t *testing.T) {
	hub := NewHub()
	go hub.Run()

	client1 := &Client{
		Hub:  hub,
		User: &auth.UserInfo{LoginName: "user1", DisplayName: "User One"},
		Send: make(chan []byte, 256),
	}
	client2 := &Client{
		Hub:  hub,
		User: &auth.UserInfo{LoginName: "user2", DisplayName: "User Two"},
		Send: make(chan []byte, 256),
	}

	hub.Register <- client1
	time.Sleep(50 * time.Millisecond)
	hub.Register <- client2
	time.Sleep(50 * time.Millisecond)

	drainChannel(client1.Send)
	drainChannel(client2.Send)

	msg := Message{
		Type:      "message",
		User:      "User One",
		Content:   "hello world",
		Timestamp: time.Now().UTC().Format(time.RFC3339),
	}
	hub.Broadcast <- msg
	time.Sleep(50 * time.Millisecond)

	assertReceived(t, client1.Send, "hello world")
	assertReceived(t, client2.Send, "hello world")
}

func TestHubHistory(t *testing.T) {
	hub := NewHub()
	go hub.Run()

	client1 := &Client{
		Hub:  hub,
		User: &auth.UserInfo{LoginName: "user1", DisplayName: "User One"},
		Send: make(chan []byte, 256),
	}
	hub.Register <- client1
	time.Sleep(50 * time.Millisecond)
	drainChannel(client1.Send)

	for i := 0; i < 5; i++ {
		hub.Broadcast <- Message{
			Type:      "message",
			User:      "User One",
			Content:   fmt.Sprintf("msg %d", i),
			Timestamp: time.Now().UTC().Format(time.RFC3339),
		}
	}
	time.Sleep(100 * time.Millisecond)
	drainChannel(client1.Send)

	client2 := &Client{
		Hub:  hub,
		User: &auth.UserInfo{LoginName: "user2", DisplayName: "User Two"},
		Send: make(chan []byte, 256),
	}
	hub.Register <- client2
	time.Sleep(100 * time.Millisecond)

	msgs := collectMessages(client2.Send)
	historyCount := 0
	for _, m := range msgs {
		if m.Type == "history" {
			historyCount++
		}
	}
	// 5 broadcast messages + 1 join system message for client1 = 6
	if historyCount != 6 {
		t.Errorf("expected 6 history messages, got %d", historyCount)
	}
}

func TestHubMaxHistory(t *testing.T) {
	hub := NewHub()
	go hub.Run()

	client := &Client{
		Hub:  hub,
		User: &auth.UserInfo{LoginName: "user1", DisplayName: "User"},
		Send: make(chan []byte, 256),
	}
	hub.Register <- client
	time.Sleep(50 * time.Millisecond)
	drainChannel(client.Send)

	for i := 0; i < MaxHistory+20; i++ {
		hub.Broadcast <- Message{
			Type:      "message",
			Content:   fmt.Sprintf("msg %d", i),
			Timestamp: time.Now().UTC().Format(time.RFC3339),
		}
	}
	time.Sleep(200 * time.Millisecond)
	drainChannel(client.Send)

	histLen := hub.HistoryLen()
	if histLen != MaxHistory {
		t.Errorf("history length = %d, want %d", histLen, MaxHistory)
	}
}

func TestMessageJSON(t *testing.T) {
	msg := Message{
		Type:      "message",
		User:      "alice",
		AvatarURL: "https://example.com/alice.png",
		Content:   "hello",
		Timestamp: "2024-01-01T00:00:00Z",
	}

	data, err := json.Marshal(msg)
	if err != nil {
		t.Fatalf("Marshal error: %v", err)
	}

	var got Message
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatalf("Unmarshal error: %v", err)
	}

	if got != msg {
		t.Errorf("round-trip mismatch: got %+v, want %+v", got, msg)
	}
}

func TestMessageOmitEmpty(t *testing.T) {
	msg := Message{
		Type:    "system",
		Content: "someone joined",
	}

	data, err := json.Marshal(msg)
	if err != nil {
		t.Fatalf("Marshal error: %v", err)
	}

	var raw map[string]any
	if err := json.Unmarshal(data, &raw); err != nil {
		t.Fatalf("Unmarshal error: %v", err)
	}

	if _, ok := raw["user"]; ok {
		t.Error("expected 'user' field to be omitted when empty")
	}
	if _, ok := raw["avatar_url"]; ok {
		t.Error("expected 'avatar_url' field to be omitted when empty")
	}
	if _, ok := raw["timestamp"]; ok {
		t.Error("expected 'timestamp' field to be omitted when empty")
	}
}

// Helper functions

func drainChannel(ch chan []byte) {
	for {
		select {
		case <-ch:
		default:
			return
		}
	}
}

func assertReceived(t *testing.T, ch chan []byte, expectedContent string) {
	t.Helper()
	select {
	case data := <-ch:
		var msg Message
		if err := json.Unmarshal(data, &msg); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		if msg.Content != expectedContent {
			t.Errorf("content = %q, want %q", msg.Content, expectedContent)
		}
	case <-time.After(time.Second):
		t.Fatal("timeout waiting for message")
	}
}

func collectMessages(ch chan []byte) []Message {
	var msgs []Message
	for {
		select {
		case data := <-ch:
			var msg Message
			json.Unmarshal(data, &msg)
			msgs = append(msgs, msg)
		default:
			return msgs
		}
	}
}
