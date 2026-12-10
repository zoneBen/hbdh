package logging

import (
	"os"
	"strings"
	"testing"
)

func TestRotatingWriter(t *testing.T) {
	dir := t.TempDir()
	writer, err := NewRotatingWriter(dir, 64, 3)
	if err != nil {
		t.Fatalf("NewRotatingWriter: %v", err)
	}
	for i := 0; i < 10; i++ {
		if _, err := writer.Write([]byte(strings.Repeat("x", 40) + "\n")); err != nil {
			t.Fatalf("write %d: %v", i, err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read dir: %v", err)
	}
	rotated := 0
	active := false
	for _, entry := range entries {
		if entry.Name() == logFileName {
			active = true
		}
		if strings.HasPrefix(entry.Name(), "hbdh-") && strings.HasSuffix(entry.Name(), ".log") {
			rotated++
		}
	}
	if !active {
		t.Fatalf("active log file missing")
	}
	if rotated == 0 {
		t.Fatalf("no rotation happened")
	}
	if rotated > 2 {
		t.Fatalf("retention not applied: %d rotated files", rotated)
	}
}

func TestParseLevel(t *testing.T) {
	if parseLevel("debug") != -4 || parseLevel("WARN") != 4 || parseLevel("unknown") != 0 {
		t.Fatalf("unexpected level mapping")
	}
}
