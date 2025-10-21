package server

import (
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// FileInfo represents a single file or directory in the file manager.
type FileInfo struct {
	Name    string      `json:"name"`
	IsDir   bool        `json:"is_dir"`
	Size    int64       `json:"size"`
	ModTime int64       `json:"mod_time"` // Unix timestamp
}

var projectRoot string

func init() {
	// Store the absolute path of the working directory on startup.
	// All file access will be validated against this root.
	var err error
	projectRoot, err = os.Getwd()
	if err != nil {
		log.Fatalf("FATAL: Could not get working directory: %v", err)
	}
}

// sanitizeAndValidatePath takes a relative path from the client and returns a
// secure, absolute path. It returns an error if the path is outside the project root.
func sanitizeAndValidatePath(relativePath string) (string, error) {
	// Clean the path and ensure it's relative
	cleanRel := filepath.Clean(relativePath)
	if filepath.IsAbs(cleanRel) {
		// Convert absolute to relative (strip leading '/')
		cleanRel = strings.TrimPrefix(cleanRel, string(filepath.Separator))
	}
	absPath := filepath.Join(projectRoot, cleanRel)

	// Security Check: Ensure the final absolute path is still within the project's root directory.
	rel, err := filepath.Rel(projectRoot, absPath)
	if err != nil || strings.HasPrefix(rel, "..") || filepath.IsAbs(rel) {
		return "", fmt.Errorf("permission denied: path is outside the allowed directory")
	}

	return absPath, nil
}

// ListFiles returns the contents of a given directory.
func ListFiles(relativePath string) ([]FileInfo, error) {
	absPath, err := sanitizeAndValidatePath(relativePath)
	if err != nil {
		return nil, err
	}

	files, err := os.ReadDir(absPath)
	if err != nil {
		return nil, err
	}

	var fileInfos []FileInfo
	for _, file := range files {
		info, err := file.Info()
		if err != nil {
			continue // Skip files we can't get info for
		}
		fileInfos = append(fileInfos, FileInfo{
			Name:    info.Name(),
			IsDir:   info.IsDir(),
			Size:    info.Size(),
			ModTime: info.ModTime().Unix(),
		})
	}

	// Sort files: directories first, then by name.
	sort.Slice(fileInfos, func(i, j int) bool {
		if fileInfos[i].IsDir != fileInfos[j].IsDir {
			return fileInfos[i].IsDir
		}
		return fileInfos[i].Name < fileInfos[j].Name
	})

	return fileInfos, nil
}

// ReadFileContent reads the content of a specific file.
func ReadFileContent(relativePath string) ([]byte, error) {
	absPath, err := sanitizeAndValidatePath(relativePath)
	if err != nil {
		return nil, err
	}

	info, err := os.Stat(absPath)
	if err != nil {
		return nil, err
	}
	if info.IsDir() {
		return nil, fmt.Errorf("path is a directory, not a file")
	}

	return os.ReadFile(absPath)
}

// WriteFileContent writes content to a specific file.
func WriteFileContent(relativePath string, content []byte) error {
	absPath, err := sanitizeAndValidatePath(relativePath)
	if err != nil {
		return err
	}

	info, err := os.Stat(absPath)
	if err != nil {
		// If file doesn't exist, it's okay, we'll create it.
		// But if another error occurs, return it.
		if !os.IsNotExist(err) {
			return err
		}
	} else if info.IsDir() {
		// If path exists and is a directory, we can't write to it.
		return fmt.Errorf("path is a directory, not a file")
	}

	return os.WriteFile(absPath, content, 0644)
}

// --- API Handlers for File Manager ---

func FilesListHandler(w http.ResponseWriter, r *http.Request) {
	var req struct{
		Path string `json:"path"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "Invalid request body", http.StatusBadRequest)
		return
	}

	files, err := ListFiles(req.Path)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(files)
}

func FileReadHandler(w http.ResponseWriter, r *http.Request) {
	var req struct{
		Path string `json:"path"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "Invalid request body", http.StatusBadRequest)
		return
	}

	content, err := ReadFileContent(req.Path)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "text/plain")
	w.Write(content)
}

func FileWriteHandler(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Path    string `json:"path"`
		Content string `json:"content"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "Invalid request body", http.StatusBadRequest)
		return
	}

	if err := WriteFileContent(req.Path, []byte(req.Content)); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	w.WriteHeader(http.StatusOK)
}
