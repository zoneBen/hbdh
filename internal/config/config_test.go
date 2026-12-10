package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zoneBen/hbdh/internal/auth"
)

func baseline(t *testing.T) Config {
	t.Helper()
	hash, err := auth.HashPassword("dtct+123")
	if err != nil {
		t.Fatalf("hash password: %v", err)
	}
	cfg := Default(hash)
	cfg.Mappings = []Mapping{{ID: 1, OneKey: "26100206"}}
	return cfg
}

func TestPortFor(t *testing.T) {
	cases := []struct {
		offset int
		id     uint16
		num    int
		want   int
	}{
		{0, 1, 2, 10102},
		{0, 1, 0, 10100},
		{-10, 2, 5, 10205 - 10},
		{100, 3, 1, 10301 + 100},
	}
	for _, c := range cases {
		if got := PortFor(c.offset, c.id, c.num); got != c.want {
			t.Errorf("PortFor(%d,%d,%d)=%d want %d", c.offset, c.id, c.num, got, c.want)
		}
	}
}

func TestValidate(t *testing.T) {
	tests := []struct {
		name    string
		mutate  func(*Config)
		wantSub string
	}{
		{"valid", func(c *Config) {}, ""},
		{"bad listen port", func(c *Config) { c.ListenPort = 0 }, "listen port"},
		{"duplicate id", func(c *Config) {
			c.Mappings = append(c.Mappings, Mapping{ID: 1, OneKey: "other"})
		}, "duplicate id"},
		{"duplicate onekey", func(c *Config) {
			c.Mappings = append(c.Mappings, Mapping{ID: 2, OneKey: "26100206"})
		}, "duplicate onekey"},
		{"bad onekey", func(c *Config) { c.Mappings[0].OneKey = "has space" }, "onekey"},
		{"bad source", func(c *Config) { c.Mappings[0].SourceIP = "not-an-ip" }, "source IP"},
		{"port overflow", func(c *Config) { c.Mappings[0].ID = 600 }, "outside"},
		{"web collision", func(c *Config) { c.ListenPort = 10102 }, "collides"},
		{"privileged modbus port", func(c *Config) { c.PortOffset = -9600 }, "outside"},
		{"bad version", func(c *Config) { c.Version = 99 }, "version"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := baseline(t)
			tt.mutate(&cfg)
			err := Validate(cfg)
			if tt.wantSub == "" {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantSub) {
				t.Fatalf("error %v does not contain %q", err, tt.wantSub)
			}
		})
	}
}

func TestSourceAllowed(t *testing.T) {
	tests := []struct {
		spec   string
		remote string
		want   bool
	}{
		{"", "192.168.12.2", true},
		{"192.168.12.2", "192.168.12.2", true},
		{"192.168.12.2", "192.168.12.3", false},
		{"192.168.12.0/24", "192.168.12.99", true},
		{"192.168.12.0/24", "192.168.13.1", false},
		{"10.0.0.1, 192.168.12.0/24", "192.168.12.7", true},
		{"10.0.0.1 192.168.12.0/24", "10.0.0.1", true},
		{"192.168.12.2", "not-an-ip", false},
		{"garbage", "192.168.12.2", false},
	}
	for _, tt := range tests {
		if got := SourceAllowed(tt.spec, tt.remote); got != tt.want {
			t.Errorf("SourceAllowed(%q,%q)=%v want %v", tt.spec, tt.remote, got, tt.want)
		}
	}
}

func TestManagerPersistsAndRecovers(t *testing.T) {
	dir := t.TempDir()
	manager, warnings, err := NewManager(dir)
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	if len(warnings) == 0 {
		t.Fatalf("expected a warning about factory defaults")
	}
	cfg := manager.Get()
	if cfg.ListenPort != DefaultListenPort {
		t.Fatalf("listen port=%d", cfg.ListenPort)
	}
	if !auth.VerifyPassword(cfg.Admin.PasswordHash, "dtct+123") {
		t.Fatalf("default password does not verify")
	}

	cfg.Mappings = []Mapping{{ID: 3, OneKey: "device-a"}}
	if err := manager.Set(cfg); err != nil {
		t.Fatalf("Set: %v", err)
	}
	cfg.Mappings = []Mapping{{ID: 4, OneKey: "device-b"}}
	if err := manager.Set(cfg); err != nil {
		t.Fatalf("Set second: %v", err)
	}

	reloaded, _, err := NewManager(dir)
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	if got := reloaded.Get().Mappings; len(got) != 1 || got[0].OneKey != "device-b" {
		t.Fatalf("unexpected mappings after reload: %+v", got)
	}

	path := filepath.Join(dir, configFileName)
	if err := os.WriteFile(path, []byte("broken"), 0o600); err != nil {
		t.Fatalf("corrupt config: %v", err)
	}
	recovered, warnings, err := NewManager(dir)
	if err != nil {
		t.Fatalf("recover: %v", err)
	}
	if len(warnings) == 0 {
		t.Fatalf("expected recovery warnings")
	}
	if got := recovered.Get().Mappings; len(got) != 1 || got[0].OneKey != "device-a" {
		t.Fatalf("expected backup mapping device-a, got %+v", got)
	}
	entries, _ := os.ReadDir(dir)
	foundCorrupt := false
	for _, entry := range entries {
		if strings.Contains(entry.Name(), ".corrupt-") {
			foundCorrupt = true
		}
	}
	if !foundCorrupt {
		t.Fatalf("corrupt file was not preserved")
	}
}

func TestManagerRejectsInvalidUpdate(t *testing.T) {
	dir := t.TempDir()
	manager, _, err := NewManager(dir)
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	cfg := manager.Get()
	cfg.Mappings = []Mapping{{ID: 1, OneKey: "a"}, {ID: 1, OneKey: "b"}}
	if err := manager.Set(cfg); err == nil {
		t.Fatalf("expected validation error")
	}
	if got := manager.Get().Mappings; len(got) != 0 {
		t.Fatalf("invalid update changed in-memory config: %+v", got)
	}
}
