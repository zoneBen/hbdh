package config

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// Paths describes every directory the application writes to.
type Paths struct {
	Home      string
	ConfigDir string
	LogDir    string
	DataDir   string
}

// ResolvePaths derives the directory layout. An explicit home (normally the
// --home flag or HBDH_HOME) always wins; otherwise the platform default is
// used. On Linux the packaging specification mandates /opt/apps/hbdh.
func ResolvePaths(home string) (Paths, error) {
	home = strings.TrimSpace(home)
	if home == "" {
		home = DefaultHome()
	}
	abs, err := filepath.Abs(home)
	if err != nil {
		return Paths{}, fmt.Errorf("resolve home %q: %w", home, err)
	}
	return Paths{
		Home:      abs,
		ConfigDir: filepath.Join(abs, "config"),
		LogDir:    filepath.Join(abs, "logs"),
		DataDir:   filepath.Join(abs, "data"),
	}, nil
}

// DefaultHome returns the platform specific default application directory.
func DefaultHome() string {
	if v := strings.TrimSpace(os.Getenv("HBDH_HOME")); v != "" {
		return v
	}
	if runtime.GOOS != "windows" {
		return "/opt/apps/hbdh"
	}
	// Portable Windows build: keep everything next to the executable. The
	// packaged Windows service passes --home explicitly.
	if exe, err := os.Executable(); err == nil {
		return filepath.Dir(exe)
	}
	if dir, err := os.UserConfigDir(); err == nil {
		return filepath.Join(dir, "hbdh")
	}
	return "hbdh"
}

// Ensure creates the application directory tree with restrictive permissions.
func (p Paths) Ensure() error {
	for _, dir := range []string{p.Home, p.ConfigDir, p.LogDir, p.DataDir} {
		if err := os.MkdirAll(dir, 0o750); err != nil {
			return fmt.Errorf("create %s: %w", dir, err)
		}
	}
	return nil
}
