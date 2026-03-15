package main

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"
)

func TestNewChatHub(t *testing.T) {
	hub := NewChatHub()
	if hub == nil {
		t.Fatal("NewChatHub returned nil")
	}
	if hub.clients == nil {
		t.Fatal("clients map is nil")
	}
	if hub.broadcast == nil {
		t.Fatal("broadcast channel is nil")
	}
	if hub.register == nil {
		t.Fatal("register channel is nil")
	}
	if hub.unregister == nil {
		t.Fatal("unregister channel is nil")
	}
	if hub.history == nil {
		t.Fatal("history slice is nil")
	}
}

func TestChatHubRegisterUnregister(t *testing.T) {
	hub := NewChatHub()
	go hub.Run()

	client := &ChatClient{
		hub:  hub,
		user: &UserInfo{LoginName: "test", DisplayName: "Test User"},
		send: make(chan []byte, 256),
	}

	// Register
	hub.register <- client
	time.Sleep(50 * time.Millisecond)

	// Should receive the join system message
	var joinMsg ChatMessage
	select {
	case data := <-client.send:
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
	hub.unregister <- client
	time.Sleep(50 * time.Millisecond)

	// Channel should be closed
	_, ok := <-client.send
	if ok {
		// Drain any remaining leave message, then check closure
		select {
		case _, stillOpen := <-client.send:
			if stillOpen {
				t.Error("send channel should be closed after unregister")
			}
		default:
		}
	}
}

func TestChatHubBroadcast(t *testing.T) {
	hub := NewChatHub()
	go hub.Run()

	client1 := &ChatClient{
		hub:  hub,
		user: &UserInfo{LoginName: "user1", DisplayName: "User One"},
		send: make(chan []byte, 256),
	}
	client2 := &ChatClient{
		hub:  hub,
		user: &UserInfo{LoginName: "user2", DisplayName: "User Two"},
		send: make(chan []byte, 256),
	}

	hub.register <- client1
	time.Sleep(50 * time.Millisecond)
	hub.register <- client2
	time.Sleep(50 * time.Millisecond)

	// Drain registration messages
	drainChannel(client1.send)
	drainChannel(client2.send)

	// Broadcast a message
	msg := ChatMessage{
		Type:      "message",
		User:      "User One",
		Content:   "hello world",
		Timestamp: time.Now().UTC().Format(time.RFC3339),
	}
	hub.broadcast <- msg
	time.Sleep(50 * time.Millisecond)

	// Both clients should receive the message
	assertReceived(t, client1.send, "hello world")
	assertReceived(t, client2.send, "hello world")
}

func TestChatHubHistory(t *testing.T) {
	hub := NewChatHub()
	go hub.Run()

	client1 := &ChatClient{
		hub:  hub,
		user: &UserInfo{LoginName: "user1", DisplayName: "User One"},
		send: make(chan []byte, 256),
	}
	hub.register <- client1
	time.Sleep(50 * time.Millisecond)
	drainChannel(client1.send)

	// Send messages through the hub
	for i := 0; i < 5; i++ {
		hub.broadcast <- ChatMessage{
			Type:      "message",
			User:      "User One",
			Content:   fmt.Sprintf("msg %d", i),
			Timestamp: time.Now().UTC().Format(time.RFC3339),
		}
	}
	time.Sleep(100 * time.Millisecond)
	drainChannel(client1.send)

	// New client joins - should receive history
	client2 := &ChatClient{
		hub:  hub,
		user: &UserInfo{LoginName: "user2", DisplayName: "User Two"},
		send: make(chan []byte, 256),
	}
	hub.register <- client2
	time.Sleep(100 * time.Millisecond)

	// Count history messages received.
	// We expect 5 broadcast messages plus the join message for client1
	// (which was also broadcast and added to history) = 6 history messages.
	msgs := collectMessages(client2.send)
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

func TestChatHubMaxHistory(t *testing.T) {
	hub := NewChatHub()
	go hub.Run()

	client := &ChatClient{
		hub:  hub,
		user: &UserInfo{LoginName: "user1", DisplayName: "User"},
		send: make(chan []byte, 256),
	}
	hub.register <- client
	time.Sleep(50 * time.Millisecond)
	drainChannel(client.send)

	// Send more than maxHistory messages
	for i := 0; i < maxHistory+20; i++ {
		hub.broadcast <- ChatMessage{
			Type:      "message",
			Content:   fmt.Sprintf("msg %d", i),
			Timestamp: time.Now().UTC().Format(time.RFC3339),
		}
	}
	time.Sleep(200 * time.Millisecond)
	drainChannel(client.send)

	// Check history size
	hub.mu.RLock()
	histLen := len(hub.history)
	hub.mu.RUnlock()

	if histLen != maxHistory {
		t.Errorf("history length = %d, want %d", histLen, maxHistory)
	}
}

func TestChatMessageJSON(t *testing.T) {
	msg := ChatMessage{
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

	var got ChatMessage
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatalf("Unmarshal error: %v", err)
	}

	if got != msg {
		t.Errorf("round-trip mismatch: got %+v, want %+v", got, msg)
	}
}

func TestChatMessageOmitEmpty(t *testing.T) {
	msg := ChatMessage{
		Type:    "system",
		Content: "someone joined",
	}

	data, err := json.Marshal(msg)
	if err != nil {
		t.Fatalf("Marshal error: %v", err)
	}

	var raw map[string]interface{}
	if err := json.Unmarshal(data, &raw); err != nil {
		t.Fatalf("Unmarshal error: %v", err)
	}

	// These fields have omitempty, so they should not appear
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
		var msg ChatMessage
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

func collectMessages(ch chan []byte) []ChatMessage {
	var msgs []ChatMessage
	for {
		select {
		case data := <-ch:
			var msg ChatMessage
			json.Unmarshal(data, &msg)
			msgs = append(msgs, msg)
		default:
			return msgs
		}
	}
}
