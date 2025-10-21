package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// --- Structs & Global Vars ---

type Config struct {
	ListenIP             string
	ListenPort           string
	HTTPPath             string
	BDSExecutable        string
	ServerPropertiesPath string
}

var (
	config       Config
	bdsProcess   *os.Process
	bdsStdin     io.WriteCloser
	serverStatus string
	mutex        = &sync.Mutex{}
	consoleHub   *Hub
)

const (
	StatusRunning = "RUNNING"
	StatusStopped = "STOPPED"
)

// --- Configuration Management ---

func createDefaultConfig(path string) error {
	content := `
# WebBDS Configuration File

# --- Web Server Settings ---
# IP address for the web dashboard to listen on. 0.0.0.0 means it's accessible from other devices on the network.
listen_ip = 0.0.0.0
# Port for the web dashboard.
listen_port = 19130
# Path to the frontend files (HTML, CSS, JS).
frontend_path = public

# --- Minecraft Server Settings ---
# The name of the BDS executable file.
bds_executable = bedrock_server.exe
# The path to the server.properties file for Minecraft.
server_properties_path = server.properties
`
	return os.WriteFile(path, []byte(strings.TrimSpace(content)), 0644)
}

func loadConfig(path string) (Config, error) {
	cfg := Config{
		ListenIP:             "0.0.0.0",
		ListenPort:           "19130",
		HTTPPath:             "http",
		BDSExecutable:        "bedrock_server.exe",
		ServerPropertiesPath: "server.properties",
	}

	if _, err := os.Stat(path); os.IsNotExist(err) {
		log.Printf("INFO: %s not found. Creating a default one.", path)
		if createErr := createDefaultConfig(path); createErr != nil {
			return cfg, fmt.Errorf("could not create default config: %w", createErr)
		}
	}

	file, err := os.Open(path)
	if err != nil {
		return cfg, fmt.Errorf("could not open config file: %w", err)
	}
	defer file.Close()

	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		parts := strings.SplitN(line, "=", 2)
		if len(parts) != 2 {
			continue
		}
		key := strings.TrimSpace(parts[0])
		value := strings.TrimSpace(parts[1])

		switch key {
		case "listen_ip":
			cfg.ListenIP = value
		case "listen_port":
			cfg.ListenPort = value
		case "frontend_path":
			cfg.HTTPPath = value
		case "bds_executable":
			cfg.BDSExecutable = value
		case "server_properties_path":
			cfg.ServerPropertiesPath = value
		}
	}
	log.Println("INFO: Configuration loaded successfully.")
	return cfg, scanner.Err()
}

// --- Console Hub (for SSE) ---

type Hub struct {
	clients    map[chan string]bool
	broadcast  chan string
	register   chan chan string
	unregister chan chan string
	mutex      sync.Mutex
}

func newHub() *Hub {
	return &Hub{
		broadcast:  make(chan string, 100), // Buffered channel
		register:   make(chan chan string),
		unregister: make(chan chan string),
		clients:    make(map[chan string]bool),
	}
}

func (h *Hub) run() {
	for {
		select {
		case client := <-h.register:
			h.mutex.Lock()
			h.clients[client] = true
			h.mutex.Unlock()
			log.Println("INFO: SSE client registered.")
		case client := <-h.unregister:
			h.mutex.Lock()
			if _, ok := h.clients[client]; ok {
				delete(h.clients, client)
				close(client)
			}
			h.mutex.Unlock()
			log.Println("INFO: SSE client unregistered.")
		case message := <-h.broadcast:
			h.mutex.Lock()
			for client := range h.clients {
				select {
				case client <- message:
				default:
					// Don't block if a client is slow
				}
			}
			h.mutex.Unlock()
		}
	}
}

// --- API Handlers ---

func statusHandler(w http.ResponseWriter, r *http.Request) {
	mutex.Lock()
	currentStatus := serverStatus
	mutex.Unlock()
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{"status": currentStatus})
}

func startServerHandler(w http.ResponseWriter, r *http.Request) {
	mutex.Lock()
	defer mutex.Unlock()

	if serverStatus == StatusRunning {
		http.Error(w, `{"error": "Server is already running"}`, http.StatusBadRequest)
		return
	}

	cmd := exec.Command("./" + config.BDSExecutable)
	cmd.Dir, _ = filepath.Abs(filepath.Dir(os.Args[0]))

	var err error
	bdsStdin, err = cmd.StdinPipe()
	if err != nil {
		log.Printf("ERROR: Failed to get stdin pipe: %v", err)
		http.Error(w, `{"error": "Failed to get stdin pipe"}`, http.StatusInternalServerError)
		return
	}

	stdout, _ := cmd.StdoutPipe()
	stderr, _ := cmd.StderrPipe()

	if err := cmd.Start(); err != nil {
		log.Printf("ERROR: Failed to start %s: %v", config.BDSExecutable, err)
		http.Error(w, `{"error": "Failed to start server process"}`, http.StatusInternalServerError)
		return
	}

	bdsProcess = cmd.Process
	serverStatus = StatusRunning
	log.Printf("INFO: BDS process started successfully with PID: %d", bdsProcess.Pid)
	consoleHub.broadcast <- "Server process started."

	// Goroutines to stream stdout/stderr to the hub
	go streamToHub(bufio.NewScanner(stdout))
	go streamToHub(bufio.NewScanner(stderr))

	go func() {
		cmd.Wait()
		mutex.Lock()
		defer mutex.Unlock()
		if serverStatus == StatusRunning {
			log.Println("INFO: BDS process exited unexpectedly.")
			consoleHub.broadcast <- "Server process stopped."
			serverStatus = StatusStopped
			bdsProcess = nil
			bdsStdin = nil
		}
	}()

	w.WriteHeader(http.StatusOK)
}

func streamToHub(scanner *bufio.Scanner) {
	for scanner.Scan() {
		consoleHub.broadcast <- scanner.Text()
	}
}

func stopServerHandler(w http.ResponseWriter, r *http.Request) {
	mutex.Lock()
	defer mutex.Unlock()

	if serverStatus == StatusStopped || bdsProcess == nil {
		http.Error(w, `{"error": "Server is not running"}`, http.StatusBadRequest)
		return
	}

	log.Println("INFO: Stopping server process...")
	consoleHub.broadcast <- "Stopping server process..."

	// For BDS, sending "stop" to stdin is a graceful shutdown
	if bdsStdin != nil {
		io.WriteString(bdsStdin, "stop\n")
		bdsStdin.Close()
		time.Sleep(3 * time.Second) // Give it a moment to shut down
	}

	// If it's still running, kill it
	if bdsProcess != nil {
		if err := bdsProcess.Kill(); err != nil {
			log.Printf("WARN: Failed to kill process, it might have already stopped: %v", err)
		}
	}

	serverStatus = StatusStopped
	bdsProcess = nil
	bdsStdin = nil
	log.Println("INFO: Server process stopped.")
	consoleHub.broadcast <- "Server process stopped."
	w.WriteHeader(http.StatusOK)
}

func commandHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	body, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, `{"error": "Could not read request body"}`, http.StatusInternalServerError)
		return
	}
	defer r.Body.Close()

	command := string(body)

	mutex.Lock()
	defer mutex.Unlock()

	if serverStatus != StatusRunning || bdsStdin == nil {
		http.Error(w, `{"error": "Server is not running"}`, http.StatusBadRequest)
		return
	}

	if _, err := io.WriteString(bdsStdin, command+"\n"); err != nil {
		log.Printf("ERROR: Failed to write to BDS stdin: %v", err)
		http.Error(w, `{"error": "Failed to send command"}`, http.StatusInternalServerError)
		return
	}

	w.WriteHeader(http.StatusOK)
}

func propertiesHandler(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		data, err := os.ReadFile(config.ServerPropertiesPath)
		if err != nil {
			http.Error(w, `{"error": "Could not read server.properties"}`, http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/plain")
		w.Write(data)
	case http.MethodPost:
		body, _ := io.ReadAll(r.Body)
		defer r.Body.Close()
		if err := os.WriteFile(config.ServerPropertiesPath, body, 0644); err != nil {
			http.Error(w, `{"error": "Could not write to server.properties"}`, http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusOK)
	default:
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
	}
}

func consoleStreamHandler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")

	messageChan := make(chan string)
	consoleHub.register <- messageChan
	defer func() { consoleHub.unregister <- messageChan }()

	for {
		select {
		case msg, open := <-messageChan:
			if !open {
				return // Channel closed
			}
			fmt.Fprintf(w, "data: %s\n\n", msg)
			w.(http.Flusher).Flush()
		case <-r.Context().Done():
			return // Client disconnected
		}
	}
}

// --- Main Function ---

func main() {
	log.SetFlags(log.LstdFlags | log.Lshortfile)

	var err error
	config, err = loadConfig("web.properties")
	if err != nil {
		log.Fatalf("FATAL: Failed to load configuration: %v", err)
	}

	serverStatus = StatusStopped
	consoleHub = newHub()
	go consoleHub.run()

	mux := http.NewServeMux()
	mux.HandleFunc("/api/status", statusHandler)
	mux.HandleFunc("/api/start", startServerHandler)
	mux.HandleFunc("/api/stop", stopServerHandler)
	mux.HandleFunc("/api/command", commandHandler)
	mux.HandleFunc("/api/properties", propertiesHandler)
	mux.HandleFunc("/api/console", consoleStreamHandler)

	mux.Handle("/", http.FileServer(http.Dir(config.HTTPPath)))

	listenAddr := fmt.Sprintf("%s:%s", config.ListenIP, config.ListenPort)
	log.Printf("=============================================")
	log.Printf("BDS Web Dashboard Started")
	log.Printf("Access at: http://%s", listenAddr)
	log.Printf("=============================================")

	if err := http.ListenAndServe(listenAddr, mux); err != nil {
		log.Fatalf("FATAL: Could not start web server: %v", err)
	}
}
