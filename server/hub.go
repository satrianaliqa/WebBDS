package server

import (
	"encoding/json"
	"log"
	"net/http"
	"sync"

	"github.com/gorilla/websocket"
)

// Hub maintains the set of active clients and broadcasts messages to the
// clients.
type Hub struct {
	clients    map[*websocket.Conn]bool
	broadcast  chan []byte
	register   chan *websocket.Conn
	unregister chan *websocket.Conn
	mutex      sync.Mutex
}

func NewHub() *Hub {
	return &Hub{
		broadcast:  make(chan []byte),
		register:   make(chan *websocket.Conn),
		unregister: make(chan *websocket.Conn),
		clients:    make(map[*websocket.Conn]bool),
	}
}

func (h *Hub) Run() {
	for {
		select {
		case client := <-h.register:
			h.mutex.Lock()
			h.clients[client] = true
			h.mutex.Unlock()
			log.Println("INFO: WebSocket client registered")

			// Send existing console history to the new client
			history := GetManager().GetConsoleHistory()
			for _, line := range history {
				msg := Message{Type: "console", Payload: line}
				bytes, _ := json.Marshal(msg)
				if err := client.WriteMessage(websocket.TextMessage, bytes); err != nil {
					log.Printf("ERROR: could not send history to client: %v", err)
					h.unregister <- client
					break
				}
			}
		case client := <-h.unregister:
			h.mutex.Lock()
			if _, ok := h.clients[client]; ok {
				delete(h.clients, client)
				client.Close()
			}
			h.mutex.Unlock()
			log.Println("INFO: WebSocket client unregistered")
		case message := <-h.broadcast:
			h.mutex.Lock()
			for client := range h.clients {
				if err := client.WriteMessage(websocket.TextMessage, message); err != nil {
					log.Printf("ERROR: writing message to client: %v", err)
					h.unregister <- client // Unregister on error
				}
			}
			h.mutex.Unlock()
		}
	}
}

// Broadcast sends a message to all connected clients.
func (h *Hub) Broadcast(msgType string, payload interface{}) {
	msg := Message{Type: msgType, Payload: payload}
	bytes, err := json.Marshal(msg)
	if err != nil {
		log.Printf("ERROR: could not marshal broadcast message: %v", err)
		return
	}
	h.broadcast <- bytes
}

var upgrader = websocket.Upgrader{
	ReadBufferSize:  1024,
	WriteBufferSize: 1024,
	CheckOrigin: func(r *http.Request) bool { return true }, // Allow all origins
}

// ServeWs handles websocket requests from the peer.
func (h *Hub) ServeWs(w http.ResponseWriter, r *http.Request) {
	conn, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		log.Println(err)
		return
	}
	h.register <- conn

	// This function will be called when the read loop exits, which happens
	// on connection close.
	defer func() { h.unregister <- conn }()

	// Read messages from the client (e.g., commands)
	for {
		_, message, err := conn.ReadMessage()
		if err != nil {
			if websocket.IsUnexpectedCloseError(err, websocket.CloseGoingAway, websocket.CloseAbnormalClosure) {
				log.Printf("ERROR: websocket read error: %v", err)
			}
			break
		}

		// We expect commands to be in a simple JSON structure
		var msg Message
		if err := json.Unmarshal(message, &msg); err != nil {
			log.Printf("WARN: could not unmarshal client message: %v", err)
			continue
		}

		if msg.Type == "command" {
			if cmdStr, ok := msg.Payload.(string); ok {
				GetManager().SendCommand(cmdStr)
			}
		}
	}
}
