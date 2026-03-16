package chat

import (
	"context"
	"encoding/json"
	"log"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/scottjab/tstream/internal/auth"
)

// Message represents a single chat message.
type Message struct {
	Type      string `json:"type"`                // "message", "system", "history"
	User      string `json:"user,omitempty"`       // sender login name
	AvatarURL string `json:"avatar_url,omitempty"` // sender profile pic
	Content   string `json:"content"`              // message text
	Timestamp string `json:"timestamp,omitempty"`  // RFC3339
}

// Client is a middleman between a WebSocket connection and the hub.
type Client struct {
	Hub  *Hub
	Conn *websocket.Conn
	User *auth.UserInfo
	Send chan []byte
}

// Hub maintains the set of active clients and broadcasts messages.
type Hub struct {
	clients    map[*Client]bool
	Broadcast  chan Message
	Register   chan *Client
	Unregister chan *Client
	history    []Message
	mu         sync.RWMutex
}

const MaxHistory = 50

// NewHub creates a new Hub.
func NewHub() *Hub {
	return &Hub{
		clients:    make(map[*Client]bool),
		Broadcast:  make(chan Message, 256),
		Register:   make(chan *Client),
		Unregister: make(chan *Client),
		history:    make([]Message, 0, MaxHistory),
	}
}

// Run starts the hub's main event loop. It should be called in a goroutine.
func (h *Hub) Run() {
	for {
		select {
		case client := <-h.Register:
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
				case client.Send <- data:
				default:
				}
			}
			h.mu.RUnlock()

			// Broadcast join notification.
			h.broadcastMsg(Message{
				Type:      "system",
				User:      client.User.DisplayName,
				Content:   "joined the chat",
				Timestamp: time.Now().UTC().Format(time.RFC3339),
			})

		case client := <-h.Unregister:
			if _, ok := h.clients[client]; ok {
				delete(h.clients, client)
				close(client.Send)
				h.broadcastMsg(Message{
					Type:      "system",
					User:      client.User.DisplayName,
					Content:   "left the chat",
					Timestamp: time.Now().UTC().Format(time.RFC3339),
				})
			}

		case msg := <-h.Broadcast:
			// Add to history.
			h.mu.Lock()
			h.history = append(h.history, msg)
			if len(h.history) > MaxHistory {
				h.history = h.history[len(h.history)-MaxHistory:]
			}
			h.mu.Unlock()

			data, err := json.Marshal(msg)
			if err != nil {
				log.Printf("chat: marshal error: %v", err)
				continue
			}
			for client := range h.clients {
				select {
				case client.Send <- data:
				default:
					close(client.Send)
					delete(h.clients, client)
				}
			}
		}
	}
}

// broadcastMsg sends a message through the broadcast channel.
func (h *Hub) broadcastMsg(msg Message) {
	select {
	case h.Broadcast <- msg:
	default:
		log.Println("chat: broadcast channel full, dropping message")
	}
}

// HistoryLen returns the current history length (for testing).
func (h *Hub) HistoryLen() int {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return len(h.history)
}

// ReadPump reads messages from the WebSocket and forwards them to the hub.
func (c *Client) ReadPump(ctx context.Context) {
	defer func() {
		c.Hub.Unregister <- c
		c.Conn.Close(websocket.StatusNormalClosure, "")
	}()

	for {
		var incoming struct {
			Content string `json:"content"`
		}
		err := wsjson.Read(ctx, c.Conn, &incoming)
		if err != nil {
			if websocket.CloseStatus(err) == websocket.StatusNormalClosure ||
				websocket.CloseStatus(err) == websocket.StatusGoingAway {
				return
			}
			log.Printf("chat: read error from %s: %v", c.User.LoginName, err)
			return
		}

		if incoming.Content == "" {
			continue
		}

		c.Hub.Broadcast <- Message{
			Type:      "message",
			User:      c.User.DisplayName,
			AvatarURL: c.User.ProfilePicURL,
			Content:   incoming.Content,
			Timestamp: time.Now().UTC().Format(time.RFC3339),
		}
	}
}

// WritePump writes messages from the send channel to the WebSocket.
func (c *Client) WritePump(ctx context.Context) {
	defer c.Conn.Close(websocket.StatusNormalClosure, "")

	for {
		select {
		case data, ok := <-c.Send:
			if !ok {
				return
			}
			err := c.Conn.Write(ctx, websocket.MessageText, data)
			if err != nil {
				log.Printf("chat: write error to %s: %v", c.User.LoginName, err)
				return
			}
		case <-ctx.Done():
			return
		}
	}
}
