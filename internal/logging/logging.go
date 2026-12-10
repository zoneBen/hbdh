// Package logging configures structured logging with size based rotation.
package logging

import (
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	logFileName = "hbdh.log"
	maxLogBytes = 50 << 20
	maxLogFiles = 7
)

// RotatingWriter is a concurrency safe, size based rotating log sink.
type RotatingWriter struct {
	mu       sync.Mutex
	dir      string
	path     string
	maxBytes int64
	maxFiles int
	file     *os.File
	size     int64
	closed   bool
}

// NewRotatingWriter opens (or creates) the active log file.
func NewRotatingWriter(dir string, maxBytes int64, maxFiles int) (*RotatingWriter, error) {
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return nil, fmt.Errorf("create log directory: %w", err)
	}
	w := &RotatingWriter{
		dir:      dir,
		path:     filepath.Join(dir, logFileName),
		maxBytes: maxBytes,
		maxFiles: maxFiles,
	}
	if err := w.openLocked(); err != nil {
		return nil, err
	}
	w.cleanupLocked()
	return w, nil
}

// Write implements io.Writer.
func (w *RotatingWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return 0, os.ErrClosed
	}
	if w.file == nil {
		if err := w.openLocked(); err != nil {
			return 0, err
		}
	}
	if w.size > 0 && w.size+int64(len(p)) > w.maxBytes {
		if err := w.rotateLocked(); err != nil {
			return 0, err
		}
	}
	n, err := w.file.Write(p)
	w.size += int64(n)
	return n, err
}

// Close flushes and closes the active file.
func (w *RotatingWriter) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return nil
	}
	w.closed = true
	if w.file == nil {
		return nil
	}
	err := w.file.Close()
	w.file = nil
	return err
}

func (w *RotatingWriter) openLocked() error {
	f, err := os.OpenFile(w.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o640)
	if err != nil {
		return fmt.Errorf("open log file: %w", err)
	}
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return fmt.Errorf("stat log file: %w", err)
	}
	w.file = f
	w.size = info.Size()
	return nil
}

func (w *RotatingWriter) rotateLocked() error {
	if w.file != nil {
		_ = w.file.Close()
		w.file = nil
	}
	stamp := time.Now().Format("20060102-150405.000")
	rotated := filepath.Join(w.dir, fmt.Sprintf("hbdh-%s.log", stamp))
	if err := os.Rename(w.path, rotated); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("rotate log file: %w", err)
	}
	w.size = 0
	if err := w.openLocked(); err != nil {
		return err
	}
	w.cleanupLocked()
	return nil
}

func (w *RotatingWriter) cleanupLocked() {
	entries, err := os.ReadDir(w.dir)
	if err != nil {
		return
	}
	var rotated []string
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasPrefix(name, "hbdh-") || !strings.HasSuffix(name, ".log") {
			continue
		}
		rotated = append(rotated, filepath.Join(w.dir, name))
	}
	sort.Strings(rotated)
	keep := w.maxFiles - 1
	if keep < 0 {
		keep = 0
	}
	for len(rotated) > keep {
		_ = os.Remove(rotated[0])
		rotated = rotated[1:]
	}
}

// New builds the application logger. console also mirrors output to stdout so
// systemd/journald or a terminal sees the same lines as the log file.
func New(dir, level string, console bool) (*slog.Logger, *RotatingWriter, error) {
	writer, err := NewRotatingWriter(dir, maxLogBytes, maxLogFiles)
	if err != nil {
		return nil, nil, err
	}
	var out io.Writer = writer
	if console {
		out = io.MultiWriter(writer, os.Stdout)
	}
	handler := slog.NewTextHandler(out, &slog.HandlerOptions{
		Level:     parseLevel(level),
		AddSource: true,
		ReplaceAttr: func(_ []string, attr slog.Attr) slog.Attr {
			switch attr.Key {
			case slog.TimeKey:
				return slog.String(slog.TimeKey, attr.Value.Time().Format("2006-01-02T15:04:05.000Z07:00"))
			case slog.SourceKey:
				if source, ok := attr.Value.Any().(*slog.Source); ok {
					return slog.String(slog.SourceKey, filepath.Base(source.File)+":"+itoa(source.Line))
				}
			}
			return attr
		},
	})
	return slog.New(handler), writer, nil
}

func parseLevel(level string) slog.Level {
	switch strings.ToLower(strings.TrimSpace(level)) {
	case "debug":
		return slog.LevelDebug
	case "warn", "warning":
		return slog.LevelWarn
	case "error":
		return slog.LevelError
	default:
		return slog.LevelInfo
	}
}

func itoa(value int) string {
	if value == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for value > 0 {
		i--
		buf[i] = byte('0' + value%10)
		value /= 10
	}
	return string(buf[i:])
}
