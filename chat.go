package main

import (
	"context"
	"encoding/json"
	"log"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

// ChatMessage represents a single chat message.
type ChatMessage struct {
	Type      string `json:"type"`                // "message", "system", "history"
	User      string `json:"user,omitempty"`       // sender login name
	AvatarURL string `json:"avatar_url,omitempty"` // sender profile pic
	Content   string `json:"content"`              // message text
	Timestamp string `json:"timestamp,omitempty"`  // RFC3339
}

// ChatClient is a middleman between a WebSocket connection and the hub.
type ChatClient struct {
	hub  *ChatHub
	conn *websocket.Conn
	user *UserInfo
	send chan []byte
}

// ChatHub maintains the set of active clients and broadcasts messages.
type ChatHub struct {
	clients    map[*ChatClient]bool
	broadcast  chan ChatMessage
	register   chan *ChatClient
	unregister chan *ChatClient
	history    []ChatMessage
	mu         sync.RWMutex
}

const maxHistory = 50

// NewChatHub creates a new ChatHub.
func NewChatHub() *ChatHub {
	return &ChatHub{
		clients:    make(map[*ChatClient]bool),
		broadcast:  make(chan ChatMessage, 256),
		register:   make(chan *ChatClient),
		unregister: make(chan *ChatClient),
		history:    make([]ChatMessage, 0, maxHistory),
	}
}

// Run starts the hub's main event loop. It should be called in a goroutine.
func (h *ChatHub) Run() {
	for {
		select {
		case client := <-h.register:
			h.clients[client] = true

			// Send chat history to the new client.
			h.mu.RLock()
			for _, msg := range h.history {
				histMsg := msg
				histMsg.Type = "history"
				data, err := json.Marshal(histMsg)
				if err != nil {
					continue
				}
				select {
				case client.send <- data:
				default:
				}
			}
			h.mu.RUnlock()

			// Broadcast join notification.
			h.broadcastMsg(ChatMessage{
				Type:      "system",
				User:      client.user.DisplayName,
				Content:   "joined the chat",
				Timestamp: time.Now().UTC().Format(time.RFC3339),
			})

		case client := <-h.unregister:
			if _, ok := h.clients[client]; ok {
				delete(h.clients, client)
				close(client.send)
				h.broadcastMsg(ChatMessage{
					Type:      "system",
					User:      client.user.DisplayName,
					Content:   "left the chat",
					Timestamp: time.Now().UTC().Format(time.RFC3339),
				})
			}

		case msg := <-h.broadcast:
			// Add to history.
			h.mu.Lock()
			h.history = append(h.history, msg)
			if len(h.history) > maxHistory {
				h.history = h.history[len(h.history)-maxHistory:]
			}
			h.mu.Unlock()

			data, err := json.Marshal(msg)
			if err != nil {
				log.Printf("chat: marshal error: %v", err)
				continue
			}
			for client := range h.clients {
				select {
				case client.send <- data:
				default:
					close(client.send)
					delete(h.clients, client)
				}
			}
		}
	}
}

// broadcastMsg sends a message through the broadcast channel.
func (h *ChatHub) broadcastMsg(msg ChatMessage) {
	select {
	case h.broadcast <- msg:
	default:
		log.Println("chat: broadcast channel full, dropping message")
	}
}

// readPump reads messages from the WebSocket and forwards them to the hub.
func (c *ChatClient) readPump(ctx context.Context) {
	defer func() {
		c.hub.unregister <- c
		c.conn.Close(websocket.StatusNormalClosure, "")
	}()

	for {
		var incoming struct {
			Content string `json:"content"`
		}
		err := wsjson.Read(ctx, c.conn, &incoming)
		if err != nil {
			if websocket.CloseStatus(err) == websocket.StatusNormalClosure ||
				websocket.CloseStatus(err) == websocket.StatusGoingAway {
				return
			}
			log.Printf("chat: read error from %s: %v", c.user.LoginName, err)
			return
		}

		if incoming.Content == "" {
			continue
		}

		c.hub.broadcast <- ChatMessage{
			Type:      "message",
			User:      c.user.DisplayName,
			AvatarURL: c.user.ProfilePicURL,
			Content:   incoming.Content,
			Timestamp: time.Now().UTC().Format(time.RFC3339),
		}
	}
}

// writePump writes messages from the send channel to the WebSocket.
func (c *ChatClient) writePump(ctx context.Context) {
	defer c.conn.Close(websocket.StatusNormalClosure, "")

	for {
		select {
		case data, ok := <-c.send:
			if !ok {
				return
			}
			err := c.conn.Write(ctx, websocket.MessageText, data)
			if err != nil {
				log.Printf("chat: write error to %s: %v", c.user.LoginName, err)
				return
			}
		case <-ctx.Done():
			return
		}
	}
}
