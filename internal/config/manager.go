package config

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/zoneBen/hbdh/internal/auth"
	"github.com/zoneBen/hbdh/internal/fsutil"
)

const (
	configFileName = "config.json"
	backupSuffix   = ".bak"
)

// Manager owns the in-memory configuration and serializes all updates so that
// the HTTP handlers and packet processing always observe a consistent view.
type Manager struct {
	mu   sync.RWMutex
	cfg  Config
	path string
}

// NewManager loads (or creates) the configuration in dir. Recoverable problems
// such as a corrupt file are reported as warnings while the service keeps
// running with a usable configuration.
func NewManager(dir string) (*Manager, []string, error) {
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return nil, nil, fmt.Errorf("create config directory %s: %w", dir, err)
	}
	path := filepath.Join(dir, configFileName)
	cfg, warnings, err := loadOrCreate(path)
	if err != nil {
		return nil, warnings, err
	}
	return &Manager{cfg: cfg, path: path}, warnings, nil
}

// Get returns a deep copy of the current configuration.
func (m *Manager) Get() Config {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.cfg.Clone()
}

// Set validates, persists and then publishes a new configuration. On any error
// the previous configuration remains active and unchanged.
func (m *Manager) Set(next Config) error {
	next.Normalize()
	if err := Validate(next); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := saveLocked(m.path, next); err != nil {
		return err
	}
	m.cfg = next.Clone()
	return nil
}

// Path returns the configuration file path (useful for logs and the UI).
func (m *Manager) Path() string { return m.path }

func loadOrCreate(path string) (Config, []string, error) {
	cfg, err := readConfig(path)
	if err == nil {
		return cfg, nil, nil
	}
	if !os.IsNotExist(err) {
		warnings := []string{fmt.Sprintf("configuration %s could not be loaded: %v", path, err)}
		corrupt := path + ".corrupt-" + time.Now().Format("20060102-150405")
		if renameErr := os.Rename(path, corrupt); renameErr == nil {
			warnings = append(warnings, "corrupt configuration moved to "+corrupt)
		}
		if backup, backupErr := readConfig(path + backupSuffix); backupErr == nil {
			warnings = append(warnings, "restored configuration from "+path+backupSuffix)
			return backup, warnings, nil
		}
		warnings = append(warnings, "no usable backup found; starting with factory defaults")
		return createDefault(path, warnings)
	}
	return createDefault(path, nil)
}

func createDefault(path string, warnings []string) (Config, []string, error) {
	hash, err := auth.HashPassword("dtct+123")
	if err != nil {
		return Config{}, warnings, fmt.Errorf("hash default password: %w", err)
	}
	cfg := Default(hash)
	if err := saveConfig(path, cfg); err != nil {
		return Config{}, warnings, fmt.Errorf("write default configuration: %w", err)
	}
	warnings = append(warnings, "created default configuration with username admin and the factory password")
	return cfg, warnings, nil
}

func readConfig(path string) (Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Config{}, err
	}
	var cfg Config
	if err := json.Unmarshal(data, &cfg); err != nil {
		return Config{}, fmt.Errorf("parse json: %w", err)
	}
	cfg.Normalize()
	if err := Validate(cfg); err != nil {
		return Config{}, fmt.Errorf("validate: %w", err)
	}
	return cfg, nil
}

func saveConfig(path string, cfg Config) error {
	next := cfg.Clone()
	next.Normalize()
	data, err := json.MarshalIndent(next, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal configuration: %w", err)
	}
	data = append(data, '\n')
	return saveBytes(path, data)
}

func saveLocked(path string, cfg Config) error {
	next := cfg.Clone()
	next.Normalize()
	data, err := json.MarshalIndent(next, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal configuration: %w", err)
	}
	data = append(data, '\n')

	// Keep the last good file as a recovery point. Ignore a missing backup.
	_ = os.Remove(path + backupSuffix)
	if _, err := os.Stat(path); err == nil {
		if err := os.Rename(path, path+backupSuffix); err != nil {
			return fmt.Errorf("backup existing configuration: %w", err)
		}
	}
	if err := fsutil.WriteFileAtomic(path, data, 0o600); err != nil {
		return fmt.Errorf("write configuration: %w", err)
	}
	return nil
}

func saveBytes(path string, data []byte) error {
	return fsutil.WriteFileAtomic(path, data, 0o600)
}
