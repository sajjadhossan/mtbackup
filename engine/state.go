package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"time"
)

// FileRecord describes one file that has been uploaded to Telegram.
type FileRecord struct {
	Size       int64     `json:"size"`
	MTime      int64     `json:"mtime"`
	MsgID      int       `json:"msg_id,omitempty"`
	ChatID     int64     `json:"chat_id,omitempty"`
	UploadedAt time.Time `json:"uploaded_at"`
	RemotePath string    `json:"remote_path,omitempty"`

	// Gallery metadata (optional; older records are completed on the fly).
	Kind    string `json:"kind,omitempty"`     // image | video | audio | doc
	MIME    string `json:"mime,omitempty"`     // content type
	TakenAt int64  `json:"taken_at,omitempty"` // unix seconds (EXIF for photos, else mtime)
	Thumb   bool   `json:"thumb,omitempty"`    // cached thumbnail exists
	Width   int    `json:"width,omitempty"`
	Height  int    `json:"height,omitempty"`

	// Multi-device profile support. Device is the profile name that owns the
	// file. Name is the original file name (needed for records discovered from
	// the vault, whose map key is synthetic). Remote is true for records that
	// were indexed from another device through the Telegram vault.
	Device string `json:"device,omitempty"`
	Name   string `json:"name,omitempty"`
	Remote bool   `json:"remote,omitempty"`
}

// State is the persistent backup index (state.json).
type State struct {
	Files          map[string]*FileRecord `json:"files"`
	ManifestMsgID  int                    `json:"manifest_msg_id,omitempty"`
	ManifestChatID int64                  `json:"manifest_chat_id,omitempty"`
	LastScan       time.Time              `json:"last_scan,omitempty"`
	LastBackup     time.Time              `json:"last_backup,omitempty"`

	// Vault index cursor for multi-device gallery sync.
	VaultKey      string    `json:"vault_key,omitempty"`
	VaultTopID    int       `json:"vault_top_id,omitempty"`
	VaultSyncedAt time.Time `json:"vault_synced_at,omitempty"`
}

func newState() *State {
	return &State{Files: map[string]*FileRecord{}}
}

func statePath(dataDir string) string { return filepath.Join(dataDir, "state.json") }

func loadState(dataDir string) (*State, error) {
	st := newState()
	raw, err := os.ReadFile(statePath(dataDir))
	if errors.Is(err, os.ErrNotExist) {
		return st, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read state: %w", err)
	}
	if err := json.Unmarshal(raw, st); err != nil {
		// Corrupt state should not brick the app; keep a backup copy and start fresh.
		_ = os.Rename(statePath(dataDir), statePath(dataDir)+".corrupt")
		return newState(), nil
	}
	if st.Files == nil {
		st.Files = map[string]*FileRecord{}
	}
	return st, nil
}

func saveState(dataDir string, st *State) error {
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	return atomicWrite(statePath(dataDir), data, 0o600)
}

// totalBytes returns the total uploaded bytes recorded in state.
func (s *State) totalBytes() int64 {
	var total int64
	for _, rec := range s.Files {
		if rec != nil {
			total += rec.Size
		}
	}
	return total
}

// sortedPaths returns all backed-up file paths in a stable order.
func (s *State) sortedPaths() []string {
	paths := make([]string, 0, len(s.Files))
	for p := range s.Files {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	return paths
}

// isBackedUp reports whether path is already backed up with the same size/mtime.
func (s *State) isBackedUp(path string, size, mtime int64) bool {
	rec, ok := s.Files[path]
	return ok && rec != nil && rec.Size == size && rec.MTime == mtime
}

// backupStats returns the number of backed up files and their total size.
func (s *State) backupStats() (count int, bytes int64) {
	for _, rec := range s.Files {
		if rec != nil {
			count++
			bytes += rec.Size
		}
	}
	return count, bytes
}
