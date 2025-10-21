package main

import (
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"webbds/server"
)

func main() {
	log.SetFlags(log.LstdFlags | log.Lshortfile)

	// Load configuration
	cfg, err := server.LoadConfig("config.json")
	if err != nil {
		log.Fatalf("FATAL: Failed to load config.json: %v", err)
	}

	// Initialize services
	server.SetJwtKey(cfg.JwtSecret)
	if err := server.InitUserManager(cfg.UsersDbPath); err != nil {
		log.Fatalf("FATAL: Failed to initialize user manager: %v", err)
	}

	hub := server.NewHub()
	go hub.Run()

	manager := server.GetManager()
	manager.Configure(cfg, hub)

	// Setup HTTP routes
	mux := http.NewServeMux()

	// --- Public Routes ---
	mux.HandleFunc("/api/login", loginHandler)

	// --- WebSocket Route (special auth) ---
	mux.HandleFunc("/ws", server.WsAuthMiddleware(hub.ServeWs))

	// --- Protected API Routes ---
	api := http.NewServeMux()
	api.HandleFunc("/api/start", apiWrapper(manager.Start))
	api.HandleFunc("/api/stop", apiWrapper(func() error { manager.Stop(); return nil })) // Stop doesn't return an error
	api.HandleFunc("/api/status", statusApiHandler(manager))
	api.HandleFunc("/api/properties", propertiesApiHandler(cfg))
	api.HandleFunc("/api/backups", backupsListApiHandler(cfg))
	api.HandleFunc("/api/backups/create", backupCreateApiHandler(cfg))
	api.HandleFunc("/api/backups/delete", backupDeleteApiHandler(cfg))
	api.HandleFunc("/api/backups/download/", downloadBackupHandler(cfg))
	api.HandleFunc("/api/files/list", server.FilesListHandler)
	api.HandleFunc("/api/files/read", server.FileReadHandler)
	api.HandleFunc("/api/files/write", server.FileWriteHandler)

	mux.Handle("/api/", server.AuthMiddleware(api))

	// --- Static File Server ---
	mux.Handle("/", http.FileServer(http.Dir(cfg.HTTPPath)))

	// Start server with logging middleware
	listenAddr := fmt.Sprintf("%s:%s", cfg.ListenIP, cfg.ListenPort)
	log.Printf("=============================================")
	log.Printf("BDS Web Dashboard Refactored")
	log.Printf("Access at: http://%s", listenAddr)
	log.Printf("=============================================")

	if err := http.ListenAndServe(listenAddr, loggingMiddleware(mux)); err != nil {
		log.Fatalf("FATAL: Could not start web server: %v", err)
	}
}

// --- Middlewares ---

func loggingMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		log.Printf("INFO: Received request: %s %s", r.Method, r.URL.Path)
		next.ServeHTTP(w, r)
	})
}

// --- Route Handlers & Wrappers ---

func loginHandler(w http.ResponseWriter, r *http.Request) {
	type credentials struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	var creds credentials
	if err := json.NewDecoder(r.Body).Decode(&creds); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}

	user, ok := server.GetUser(creds.Username)
	if !ok || !server.CheckPassword(user.PasswordHash, creds.Password) {
		http.Error(w, "Invalid credentials", http.StatusUnauthorized)
		return
	}

	expirationTime := time.Now().Add(24 * time.Hour)
	claims := &jwt.RegisteredClaims{
		Subject:   user.Username,
		ExpiresAt: jwt.NewNumericDate(expirationTime),
	}

	token := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
	tokenString, err := token.SignedString(server.GetJwtKey())
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{"token": tokenString})
}

// apiWrapper simplifies wrapping manager methods that change state.
func apiWrapper(action func() error) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if err := action(); err != nil {
			log.Printf("ERROR: API action failed: %v", err)
			// Send a more specific error message to the client
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusOK)
	}
}

func statusApiHandler(m *server.Manager) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		status, players := m.GetStatus()
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]interface{}{
			"status":  status,
			"players": players,
		})
	}
}

func propertiesApiHandler(cfg *server.Config) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			data, err := os.ReadFile(cfg.ServerPropertiesPath)
			if err != nil {
				http.Error(w, "Could not read properties", http.StatusInternalServerError)
				return
			}
			w.Write(data)
		case http.MethodPost:
			body, _ := io.ReadAll(r.Body)
			defer r.Body.Close()
			if err := os.WriteFile(cfg.ServerPropertiesPath, body, 0644); err != nil {
				http.Error(w, "Could not write properties", http.StatusInternalServerError)
				return
			}
			w.WriteHeader(http.StatusOK)
		}
	}
}

func backupsListApiHandler(cfg *server.Config) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		backups, err := server.ListBackups(cfg.BackupsPath)
		if err != nil {
			log.Printf("ERROR: could not list backups: %v", err)
			http.Error(w, "Could not list backups", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(backups)
	}
}

func backupCreateApiHandler(cfg *server.Config) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		go func() {
			log.Println("INFO: Starting backup creation...")
			if err := server.CreateBackup(cfg.WorldsPath, cfg.BackupsPath); err != nil {
				log.Printf("ERROR: backup creation failed: %v", err)
			} else {
				log.Println("INFO: Backup created successfully.")
			}
		}()
		w.WriteHeader(http.StatusAccepted)
		w.Write([]byte("Backup creation started in the background."))
	}
}

func backupDeleteApiHandler(cfg *server.Config) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
			return
		}
		filename := r.URL.Query().Get("file")
		if err := server.DeleteBackup(cfg.BackupsPath, filename); err != nil {
			log.Printf("ERROR: could not delete backup %s: %v", filename, err)
			http.Error(w, "Could not delete backup", http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusOK)
	}
}

func downloadBackupHandler(cfg *server.Config) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		filename := strings.TrimPrefix(r.URL.Path, "/api/backups/download/")
		cleanFilename := filepath.Base(filename)
		if cleanFilename != filename {
			http.Error(w, "Invalid filename", http.StatusBadRequest)
			return
		}
		
		fileLocation := filepath.Join(cfg.BackupsPath, cleanFilename)
		w.Header().Set("Content-Disposition", "attachment; filename="+cleanFilename)
		http.ServeFile(w, r, fileLocation)
	}
}
