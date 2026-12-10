package state

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/zoneBen/hbdh/internal/gateway"
)

func sampleSnapshot(savedAt time.Time, marker uint16) gateway.RegisterSnapshot {
	registers := make([]uint16, gateway.RegisterCount)
	registers[0] = 1
	registers[100] = marker
	return gateway.RegisterSnapshot{
		Version: gateway.RegisterSnapshotVersion,
		SavedAt: savedAt,
		Devices: []gateway.DeviceSnapshot{{
			ID: 1, OneKey: "dev", Slots: 2, HasHum: true, Hum: 45,
		}},
		Ports: []gateway.PortSnapshot{{
			ID: 1, OneKey: "dev", Num: 1,
			Registers: registers, CreatedAt: savedAt, CabLast: savedAt, CabEver: true,
		}},
	}
}

func TestRegisterStoreRoundTripAndBackupRecovery(t *testing.T) {
	dir := t.TempDir()
	store, snapshot, warnings, err := OpenRegisters(dir)
	if err != nil {
		t.Fatalf("OpenRegisters: %v", err)
	}
	if snapshot != nil || len(warnings) != 0 {
		t.Fatalf("fresh store returned snapshot=%v warnings=%v", snapshot, warnings)
	}

	first := sampleSnapshot(time.Now().Add(-time.Minute), 0x1111)
	if err := store.Save(first); err != nil {
		t.Fatalf("Save first: %v", err)
	}
	second := sampleSnapshot(time.Now(), 0x2222)
	if err := store.Save(second); err != nil {
		t.Fatalf("Save second: %v", err)
	}

	reopened, loaded, warnings, err := OpenRegisters(dir)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	if loaded == nil || loaded.Ports[0].Registers[100] != 0x2222 {
		t.Fatalf("unexpected loaded snapshot: %+v", loaded)
	}
	if !reopened.LastSaved().Equal(second.SavedAt) {
		t.Fatalf("LastSaved=%v want %v", reopened.LastSaved(), second.SavedAt)
	}
	if len(warnings) != 0 {
		t.Fatalf("unexpected warnings: %v", warnings)
	}

	if err := os.WriteFile(filepath.Join(dir, registerFileName), []byte("broken"), 0o600); err != nil {
		t.Fatalf("corrupt main: %v", err)
	}
	_, recovered, warnings, err := OpenRegisters(dir)
	if err != nil {
		t.Fatalf("recover: %v", err)
	}
	if recovered == nil || recovered.Ports[0].Registers[100] != 0x1111 {
		t.Fatalf("backup not used: %+v", recovered)
	}
	if len(warnings) == 0 {
		t.Fatalf("expected a recovery warning")
	}
}

func TestRegisterStoreRejectsUnsupportedVersion(t *testing.T) {
	dir := t.TempDir()
	store, _, _, err := OpenRegisters(dir)
	if err != nil {
		t.Fatalf("OpenRegisters: %v", err)
	}
	snapshot := sampleSnapshot(time.Now(), 1)
	snapshot.Version = 42
	if err := store.Save(snapshot); err != nil {
		t.Fatalf("Save: %v", err)
	}
	_, loaded, warnings, err := OpenRegisters(dir)
	if err != nil {
		t.Fatalf("OpenRegisters: %v", err)
	}
	if loaded != nil {
		t.Fatalf("unsupported version loaded: %+v", loaded)
	}
	if len(warnings) == 0 {
		t.Fatalf("expected a warning")
	}
}
