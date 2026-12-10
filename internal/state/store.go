// Package state persists small pieces of runtime knowledge that should survive
// a restart, such as how many cabinet/sensor slots each device has reported.
package state

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/zoneBen/hbdh/internal/config"
	"github.com/zoneBen/hbdh/internal/fsutil"
)

const (
	fileName     = "runtime.json"
	flushEvery   = 2 * time.Second
	maxSlotValue = config.MaxNum
)

// Data is the persisted runtime snapshot.
type Data struct {
	Slots map[string]int `json:"slots"`
}

// Store is a concurrency-safe, debounced runtime state store.
type Store struct {
	mu    sync.Mutex
	path  string
	data  Data
	dirty bool
	log   *slog.Logger
}

// Open loads the runtime state from dir, tolerating a missing or corrupt file.
func Open(dir string, log *slog.Logger) (*Store, []string, error) {
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return nil, nil, fmt.Errorf("create data directory %s: %w", dir, err)
	}
	s := &Store{
		path: filepath.Join(dir, fileName),
		data: Data{Slots: map[string]int{}},
		log:  log,
	}
	var warnings []string
	raw, err := os.ReadFile(s.path)
	switch {
	case err == nil:
		var loaded Data
		if err := json.Unmarshal(raw, &loaded); err != nil {
			warnings = append(warnings, fmt.Sprintf("runtime state could not be parsed: %v", err))
		} else if loaded.Slots != nil {
			for key, slot := range loaded.Slots {
				if slot < 0 {
					continue
				}
				if slot > maxSlotValue {
					slot = maxSlotValue
				}
				s.data.Slots[key] = slot
			}
		}
	case !os.IsNotExist(err):
		warnings = append(warnings, fmt.Sprintf("runtime state could not be read: %v", err))
	}
	return s, warnings, nil
}

// Slots returns a copy of the known onekey→max-slot map.
func (s *Store) Slots() map[string]int {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[string]int, len(s.data.Slots))
	for k, v := range s.data.Slots {
		out[k] = v
	}
	return out
}

// SetSlot records a slot count, extending it monotonically.
func (s *Store) SetSlot(onekey string, slot int) {
	if onekey == "" || slot < 0 {
		return
	}
	if slot > maxSlotValue {
		slot = maxSlotValue
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if current, ok := s.data.Slots[onekey]; ok && current >= slot {
		return
	}
	s.data.Slots[onekey] = slot
	s.dirty = true
}

// Run flushes dirty state periodically until ctx is cancelled.
func (s *Store) Run(ctx context.Context) {
	ticker := time.NewTicker(flushEvery)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			if err := s.Save(); err != nil && s.log != nil {
				s.log.Warn("failed to flush runtime state", "error", err)
			}
			return
		case <-ticker.C:
			if err := s.Save(); err != nil && s.log != nil {
				s.log.Warn("failed to persist runtime state", "error", err)
			}
		}
	}
}

// Save writes the state immediately when dirty.
func (s *Store) Save() error {
	s.mu.Lock()
	if !s.dirty {
		s.mu.Unlock()
		return nil
	}
	snapshot := Data{Slots: make(map[string]int, len(s.data.Slots))}
	for k, v := range s.data.Slots {
		snapshot.Slots[k] = v
	}
	s.dirty = false
	s.mu.Unlock()

	data, err := json.MarshalIndent(snapshot, "", "  ")
	if err != nil {
		s.markDirty()
		return fmt.Errorf("marshal runtime state: %w", err)
	}
	data = append(data, '\n')
	if err := fsutil.WriteFileAtomic(s.path, data, 0o600); err != nil {
		s.markDirty()
		return fmt.Errorf("write runtime state: %w", err)
	}
	return nil
}

func (s *Store) markDirty() {
	s.mu.Lock()
	s.dirty = true
	s.mu.Unlock()
}
