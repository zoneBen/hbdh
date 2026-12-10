package state

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/zoneBen/hbdh/internal/fsutil"
	"github.com/zoneBen/hbdh/internal/gateway"
)

const (
	registerFileName = "registers.json"
	registerBackup   = ".bak"
)

// RegisterStore persists the recoverable register state with one rolling
// backup, so a crash during a write cannot destroy the previous snapshot.
type RegisterStore struct {
	mu        sync.Mutex
	path      string
	lastSaved time.Time
}

// OpenRegisters loads the latest register snapshot. A missing file is normal;
// a corrupt file falls back to the previous snapshot.
func OpenRegisters(dir string) (*RegisterStore, *gateway.RegisterSnapshot, []string, error) {
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return nil, nil, nil, fmt.Errorf("create data directory %s: %w", dir, err)
	}
	store := &RegisterStore{path: filepath.Join(dir, registerFileName)}
	var warnings []string

	snapshot, err := readRegisterSnapshot(store.path)
	if err == nil {
		store.lastSaved = snapshot.SavedAt
		return store, &snapshot, nil, nil
	}
	if !os.IsNotExist(err) {
		warnings = append(warnings, fmt.Sprintf("register state could not be loaded: %v", err))
	}
	backup, backupErr := readRegisterSnapshot(store.path + registerBackup)
	if backupErr == nil {
		store.lastSaved = backup.SavedAt
		warnings = append(warnings, "restored register state from "+store.path+registerBackup)
		return store, &backup, warnings, nil
	}
	if !os.IsNotExist(backupErr) {
		warnings = append(warnings, fmt.Sprintf("register state backup could not be loaded: %v", backupErr))
	}
	if !os.IsNotExist(err) {
		warnings = append(warnings, "starting without persisted register state")
	}
	return store, nil, warnings, nil
}

// Save atomically writes a snapshot and rotates the previous file to .bak.
func (s *RegisterStore) Save(snapshot gateway.RegisterSnapshot) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if snapshot.SavedAt.IsZero() {
		snapshot.SavedAt = time.Now()
	}
	data, err := json.Marshal(snapshot)
	if err != nil {
		return fmt.Errorf("marshal register state: %w", err)
	}
	data = append(data, '\n')

	_ = os.Remove(s.path + registerBackup)
	if _, statErr := os.Stat(s.path); statErr == nil {
		if err := os.Rename(s.path, s.path+registerBackup); err != nil {
			return fmt.Errorf("backup register state: %w", err)
		}
	}
	if err := fsutil.WriteFileAtomic(s.path, data, 0o600); err != nil {
		return fmt.Errorf("write register state: %w", err)
	}
	s.lastSaved = snapshot.SavedAt
	return nil
}

// LastSaved returns the timestamp of the most recently written snapshot.
func (s *RegisterStore) LastSaved() time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lastSaved
}

// Path returns the snapshot file path.
func (s *RegisterStore) Path() string { return s.path }

func readRegisterSnapshot(path string) (gateway.RegisterSnapshot, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return gateway.RegisterSnapshot{}, err
	}
	var snapshot gateway.RegisterSnapshot
	if err := json.Unmarshal(data, &snapshot); err != nil {
		return gateway.RegisterSnapshot{}, fmt.Errorf("parse register state: %w", err)
	}
	if snapshot.Version != gateway.RegisterSnapshotVersion {
		return gateway.RegisterSnapshot{}, fmt.Errorf(
			"unsupported register state version %d (want %d)",
			snapshot.Version, gateway.RegisterSnapshotVersion)
	}
	return snapshot, nil
}
