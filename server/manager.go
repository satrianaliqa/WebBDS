package server

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sync"
	"time"

	"github.com/shirou/gopsutil/v3/process"
)

const maxHistoryLines = 500

// Manager handles the lifecycle of the BDS process.
type Manager struct {
	cmd            *exec.Cmd
	stdin          io.WriteCloser
	status         string
	players        map[string]bool
	config         *Config
	hub            *Hub
	mutex          sync.RWMutex
	process        *os.Process
	logFile        *os.File
	consoleHistory []string
}

var (
	manager *Manager
	once    sync.Once
)

// GetManager returns the singleton instance of the Manager.
func GetManager() *Manager {
	once.Do(func() {
		manager = &Manager{
			status:  "STOPPED",
			players: make(map[string]bool),
		}
	})
	return manager
}

func (m *Manager) Configure(cfg *Config, hub *Hub) {
	m.config = cfg
	m.hub = hub
}

// GetStatus returns the current status of the server and players.
func (m *Manager) GetStatus() (string, []string) {
	m.mutex.RLock()
	defer m.mutex.RUnlock()

	playerList := make([]string, 0, len(m.players))
	for p := range m.players {
		playerList = append(playerList, p)
	}

	log.Printf("DEBUG: GetStatus called. Returning status '%s' and %d players.", m.status, len(playerList))

	return m.status, playerList
}

// Start the BDS process.
func (m *Manager) Start() error {
	m.mutex.Lock()
	defer m.mutex.Unlock()

	if m.status == "RUNNING" {
		return fmt.Errorf("server is already running")
	}

	log.Println("INFO: Starting BDS process...")

	// Create logs directory and file
	if err := os.MkdirAll(m.config.LogsPath, 0755); err != nil {
		log.Printf("ERROR: could not create logs directory: %v", err)
		return err
	}
	timestamp := time.Now().Format("2006-01-02_15-04-05")
	logFileName := filepath.Join(m.config.LogsPath, fmt.Sprintf("%s.log", timestamp))
	logFile, err := os.Create(logFileName)
	if err != nil {
		log.Printf("ERROR: could not create log file: %v", err)
		return err
	}
	m.logFile = logFile

	m.cmd = exec.Command("./" + m.config.BDSExecutable)

	stdout, _ := m.cmd.StdoutPipe()
	stdin, _ := m.cmd.StdinPipe()
	m.stdin = stdin

	if err := m.cmd.Start(); err != nil {
		log.Printf("ERROR: could not start BDS process: %v", err)
		return err
	}

	m.process = m.cmd.Process
	m.status = "RUNNING"
	m.hub.Broadcast("status", m.status)
	m.hub.Broadcast("console", "Server process started.")

	go m.monitorProcess()
	go m.scanLogs(stdout)

	return nil
}

// Stop the BDS process.
func (m *Manager) Stop() {
	m.mutex.Lock()
	defer m.mutex.Unlock()

	if m.status == "STOPPED" || m.process == nil {
		return
	}

	log.Println("INFO: Stopping server process...")
	m.hub.Broadcast("console", "Sending stop command to server...")

	// Graceful shutdown
	if m.stdin != nil {
		m.stdin.Write([]byte("stop\n"))
	}

	// Wait a bit before killing
	time.AfterFunc(5*time.Second, func() {
		m.mutex.Lock()
		defer m.mutex.Unlock()
		if m.status == "RUNNING" {
			log.Println("WARN: Server did not stop gracefully, killing process.")
			m.hub.Broadcast("console", "Server did not stop gracefully, killing process.")
			if err := m.process.Kill(); err != nil {
				log.Printf("ERROR: failed to kill process: %v", err)
			}
			m.cleanup()
		}
	})
}

// SendCommand sends a command string to the BDS process stdin.
func (m *Manager) SendCommand(command string) {
	log.Printf("DEBUG: Received command: '%s'", command)
	m.mutex.Lock()
	defer m.mutex.Unlock()
	if m.status == "RUNNING" && m.stdin != nil {
		m.hub.Broadcast("console", "> "+command)
		m.stdin.Write([]byte(command + "\n"))
	}
}

// cleanup resets the manager state after the process has stopped.
func (m *Manager) cleanup() {
	log.Println("INFO: Cleaning up server process resources.")
	if m.logFile != nil {
		m.logFile.Close()
		m.logFile = nil
	}
	m.status = "STOPPED"
	m.process = nil
	m.stdin = nil
	m.players = make(map[string]bool)
	m.consoleHistory = nil // Clear history
	m.hub.Broadcast("status", m.status)
	m.hub.Broadcast("players", []string{})
	m.hub.Broadcast("stats", Stats{CPU: 0, Memory: 0}) // Reset stats on UI
	m.hub.Broadcast("console", "Server process stopped.")
}

// monitorProcess waits for the process to end and handles stats.
func (m *Manager) monitorProcess() {
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()

	proc, err := process.NewProcess(int32(m.process.Pid))
	if err != nil {
		log.Printf("ERROR: could not get process for stats: %v", err)
	}
	for {
		select {
		case <-ticker.C:
			// If we couldn't obtain a proc earlier, try to recreate it.
			if proc == nil {
				if m.process != nil {
					if p, err := process.NewProcess(int32(m.process.Pid)); err == nil {
						proc = p
					}
				}
			}
			if proc != nil {
				cpu, _ := proc.CPUPercent()
				mem, _ := proc.MemoryInfo()
				stats := Stats{
					CPU:    cpu,
					Memory: float64(mem.RSS) / 1024 / 1024, // to MB
				}
				m.hub.Broadcast("stats", stats)
			}
		}
		// Determine whether we should continue monitoring.
		// If we don't have a proc handle yet, but the Manager still has a process
		// reference, wait a bit and continue; if Manager has no process, exit loop.
		if proc == nil {
			m.mutex.RLock()
			procExists := m.process != nil
			m.mutex.RUnlock()
			if !procExists {
				break
			}
			// short sleep to avoid busy loop while waiting for proc to become available
			time.Sleep(1 * time.Second)
			continue
		}
		// Safe to call IsRunning on a non-nil proc
		isRunning, _ := proc.IsRunning()
		if !isRunning {
			break
		}
	}

	m.mutex.Lock()
	m.cleanup()
	m.mutex.Unlock()
}

// scanLogs reads the stdout of the process and parses it.
func (m *Manager) scanLogs(stdout io.ReadCloser) {
	scanner := bufio.NewScanner(stdout)
	// Regex updated to be more robust, making the ', xuid' part optional.
	playerConnected := regexp.MustCompile(`Player connected: (.*?)(, xuid:.*)?$`) 
	playerDisconnected := regexp.MustCompile(`Player disconnected: (.*?)(, xuid:.*)?$`)

	for scanner.Scan() {
		line := scanner.Text()

		// Broadcast to live clients
		m.hub.Broadcast("console", line)

		// Write to persistent log file
		if m.logFile != nil {
			m.logFile.WriteString(line + "\n")
		}

		// Add to in-memory history buffer
	m.mutex.Lock()
	m.consoleHistory = append(m.consoleHistory, line)
	if len(m.consoleHistory) > maxHistoryLines {
		m.consoleHistory = m.consoleHistory[len(m.consoleHistory)-maxHistoryLines:]
		}
	m.mutex.Unlock()

		// Player parsing logic
	if matches := playerConnected.FindStringSubmatch(line); len(matches) > 1 {
			player := matches[1]
			m.addPlayer(player)
		} else if matches := playerDisconnected.FindStringSubmatch(line); len(matches) > 1 {
			player := matches[1]
			m.removePlayer(player)
		}
	}
}

func (m *Manager) addPlayer(name string) {
	m.mutex.Lock()
	defer m.mutex.Unlock()
	m.players[name] = true
	log.Printf("INFO: Player connected: %s", name)
	_, players := m.GetStatus()
	m.hub.Broadcast("players", players)
}

func (m *Manager) removePlayer(name string) {
	m.mutex.Lock()
	defer m.mutex.Unlock()
	delete(m.players, name)
	log.Printf("INFO: Player disconnected: %s", name)
	_, players := m.GetStatus()
	m.hub.Broadcast("players", players)
}

// GetConsoleHistory returns a copy of the recent console history.
func (m *Manager) GetConsoleHistory() []string {
	m.mutex.RLock()
	defer m.mutex.RUnlock()
	// Return a copy to avoid race conditions with the caller
	historyCopy := make([]string, len(m.consoleHistory))
	copy(historyCopy, m.consoleHistory)
	return historyCopy
}

// Config struct to be loaded from config.json
type Config struct {
	ListenIP             string `json:"listen_ip"`
	ListenPort           string `json:"listen_port"`
	HTTPPath             string `json:"http_path"`
	BDSExecutable        string `json:"bds_executable"`
	ServerPropertiesPath string `json:"server_properties_path"`
	WorldsPath           string `json:"worlds_path"`
	UsersDbPath          string `json:"users_db_path"`
	JwtSecret            string `json:"jwt_secret"`
	BackupsPath          string `json:"backups_path"`
	LogsPath             string `json:"logs_path"`
}

func LoadConfig(path string) (*Config, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()

	cfg := &Config{}
	decoder := json.NewDecoder(file)
	if err = decoder.Decode(cfg); err != nil {
		return nil, err
	}

	// Set default values for any empty paths to make config loading more robust.
	if cfg.HTTPPath == "" {
		cfg.HTTPPath = "public"
	}
	if cfg.BackupsPath == "" {
		cfg.BackupsPath = "backups"
	}
	if cfg.LogsPath == "" {
		cfg.LogsPath = "logs"
	}
	if cfg.UsersDbPath == "" {
		cfg.UsersDbPath = "users.json"
	}

	return cfg, nil
}
