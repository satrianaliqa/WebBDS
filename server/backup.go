package server

import (
	"archive/zip"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

type BackupInfo struct {
	Name    string    `json:"name"`
	Size    int64     `json:"size"`
	ModTime time.Time `json:"mod_time"`
}

// ListBackups returns a sorted list of backup files.
func ListBackups(backupDir string) ([]BackupInfo, error) {
	if err := os.MkdirAll(backupDir, 0755); err != nil {
		return nil, err
	}

	files, err := os.ReadDir(backupDir)
	if err != nil {
		return nil, err
	}

	var backups []BackupInfo
	for _, file := range files {
		if !file.IsDir() && strings.HasSuffix(file.Name(), ".zip") {
			info, err := file.Info()
			if err != nil {
				log.Printf("WARN: could not get info for backup file %s: %v", file.Name(), err)
				continue
			}
			backups = append(backups, BackupInfo{Name: info.Name(), Size: info.Size(), ModTime: info.ModTime()})
		}
	}

	// Sort by modification time, newest first
	sort.Slice(backups, func(i, j int) bool {
		return backups[i].ModTime.After(backups[j].ModTime)
	})

	return backups, nil
}

// CreateBackup creates a zip archive of the specified source directory.
func CreateBackup(sourceDir, destDir string) error {
	if err := os.MkdirAll(destDir, 0755); err != nil {
		return err
	}

	timestamp := time.Now().Format("2006-01-02_15-04-05")
	zipFileName := filepath.Join(destDir, fmt.Sprintf("backup-%s.zip", timestamp))

	zipFile, err := os.Create(zipFileName)
	if err != nil {
		return err
	}
	defer zipFile.Close()

	zipWriter := zip.NewWriter(zipFile)
	defer zipWriter.Close()

	return filepath.Walk(sourceDir, func(path string, info fs.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if info.IsDir() {
			return nil
		}

		relPath, err := filepath.Rel(sourceDir, path)
		if err != nil {
			return err
		}

		zipEntry, err := zipWriter.Create(relPath)
		if err != nil {
			return err
		}

		fileToZip, err := os.Open(path)
		if err != nil {
			return err
		}
		defer fileToZip.Close()

		_, err = io.Copy(zipEntry, fileToZip)
		return err
	})
}

// DeleteBackup securely deletes a backup file.
func DeleteBackup(backupDir, filename string) error {
	// Security: ensure the filename is clean and does not traverse directories.
	cleanFilename := filepath.Base(filename)
	if cleanFilename != filename || !strings.HasSuffix(cleanFilename, ".zip") {
		return fmt.Errorf("invalid or malicious filename")
	}

	fullPath := filepath.Join(backupDir, cleanFilename)

	// Security: double-check we are still inside the backup directory.
	// This is a defense-in-depth measure.
	absBackupDir, _ := filepath.Abs(backupDir)
	absFullPath, _ := filepath.Abs(fullPath)
	if !strings.HasPrefix(absFullPath, absBackupDir) {
		return fmt.Errorf("directory traversal attempt detected")
	}

	return os.Remove(fullPath)
}
