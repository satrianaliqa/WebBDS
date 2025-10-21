package server

// Message defines the structure for messages sent over WebSocket.
// This allows the frontend to know what type of data it's receiving.
type Message struct {
	Type    string      `json:"type"`
	Payload interface{} `json:"payload"`
}

// Stats defines the structure for server resource usage statistics.
type Stats struct {
	CPU    float64 `json:"cpu"`
	Memory float64 `json:"memory"` // Memory usage in MB
}
