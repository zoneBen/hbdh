package state

import (
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
)

func logger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func TestStorePersistsSlotsMonotonically(t *testing.T) {
	dir := t.TempDir()
	store, warnings, err := Open(dir, logger())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if len(warnings) != 0 {
		t.Fatalf("unexpected warnings: %v", warnings)
	}
	store.SetSlot("dev-a", 5)
	store.SetSlot("dev-a", 3) // never shrink
	store.SetSlot("dev-b", 2)
	store.SetSlot("", 9) // ignored
	if err := store.Save(); err != nil {
		t.Fatalf("Save: %v", err)
	}

	reopened, warnings, err := Open(dir, logger())
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	if len(warnings) != 0 {
		t.Fatalf("unexpected warnings: %v", warnings)
	}
	slots := reopened.Slots()
	if slots["dev-a"] != 5 || slots["dev-b"] != 2 {
		t.Fatalf("slots=%v", slots)
	}
	if _, ok := slots[""]; ok {
		t.Fatalf("empty onekey persisted")
	}
}

func TestStoreClampsAndToleratesCorruption(t *testing.T) {
	dir := t.TempDir()
	store, _, err := Open(dir, logger())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	store.SetSlot("high", 1000)
	if got := store.Slots()["high"]; got != 99 {
		t.Fatalf("slot not clamped: %d", got)
	}
	if err := store.Save(); err != nil {
		t.Fatalf("Save: %v", err)
	}

	path := filepath.Join(dir, fileName)
	if err := os.WriteFile(path, []byte("not json"), 0o600); err != nil {
		t.Fatalf("corrupt: %v", err)
	}
	reopened, warnings, err := Open(dir, logger())
	if err != nil {
		t.Fatalf("reopen corrupt: %v", err)
	}
	if len(warnings) == 0 {
		t.Fatalf("expected corruption warning")
	}
	if len(reopened.Slots()) != 0 {
		t.Fatalf("corrupt state produced slots: %v", reopened.Slots())
	}
}
