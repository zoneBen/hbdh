package gateway

import (
	"io"
	"log/slog"
	"math"
	"slices"
	"testing"
	"time"

	"github.com/zoneBen/hbdh/internal/config"
)

type fakeClock struct {
	now time.Time
}

func (f *fakeClock) Now() time.Time { return f.now }

func (f *fakeClock) Advance(d time.Duration) { f.now = f.now.Add(d) }

func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func newTestEngine(t *testing.T, onSlot func(string, int)) (*Engine, *fakeClock) {
	t.Helper()
	cfg := config.Config{
		PortOffset: 0,
		Mappings:   []config.Mapping{{ID: 1, OneKey: "dev"}},
	}
	clock := &fakeClock{now: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	engine := New(cfg, nil, 5*time.Minute, discardLogger(), onSlot)
	engine.now = clock.Now
	return engine, clock
}

func ptr(v float64) *float64 { return &v }

func approx(t *testing.T, got, want float32) {
	t.Helper()
	if math.Abs(float64(got-want)) > 0.001 {
		t.Fatalf("got %v want %v", got, want)
	}
}

func mapping() config.Mapping { return config.Mapping{ID: 1, OneKey: "dev"} }

func TestApplyCabCreatesPortsAndRegisters(t *testing.T) {
	engine, _ := newTestEngine(t, nil)
	engine.ApplyCab(mapping(), CabData{
		Num: 2, Temp1: ptr(21.1), Temp2: ptr(21.2), Hum: ptr(18),
	})
	regs, ok := engine.Registers(10102)
	if !ok {
		t.Fatalf("port 10102 not registered")
	}
	if regs[RegHumStatus] != 1 {
		t.Fatalf("hum status=%d want 1", regs[RegHumStatus])
	}
	approx(t, readFloat32(sliceAsArray(regs), RegTemp1), 21.1)
	approx(t, readFloat32(sliceAsArray(regs), RegTemp2), 21.2)
	approx(t, readFloat32(sliceAsArray(regs), RegHum), 18)

	ports := engine.PortNumbers()
	if len(ports) != 2 || ports[0] != 10101 || ports[1] != 10102 {
		t.Fatalf("unexpected ports %v", ports)
	}
}

func TestProfileFallbackAndCabHumidityPrecedence(t *testing.T) {
	engine, _ := newTestEngine(t, nil)
	engine.ApplyCounts(mapping(), Counts{Cab: 2, Smoke: 2})
	engine.ApplyProfile(mapping(), ProfileData{
		IP: "192.168.12.2", Version: "M5.54", Temp: ptr(22), Hum: ptr(45), OutTemp: ptr(30),
	})

	for _, port := range []int{10101, 10102} {
		regs, ok := engine.Registers(port)
		if !ok {
			t.Fatalf("port %d missing", port)
		}
		if regs[RegHumStatus] != 1 {
			t.Fatalf("port %d hum status=%d", port, regs[RegHumStatus])
		}
		approx(t, readFloat32(sliceAsArray(regs), RegAvgTemp), 22)
		approx(t, readFloat32(sliceAsArray(regs), RegOutTemp), 30)
		approx(t, readFloat32(sliceAsArray(regs), RegHum), 45)
	}

	engine.ApplyCab(mapping(), CabData{Num: 1, Hum: ptr(18)})
	regs1, _ := engine.Registers(10101)
	approx(t, readFloat32(sliceAsArray(regs1), RegHum), 18)

	engine.ApplyProfile(mapping(), ProfileData{Hum: ptr(50), OutTemp: ptr(127)})
	regs1, _ = engine.Registers(10101)
	regs2, _ := engine.Registers(10102)
	approx(t, readFloat32(sliceAsArray(regs1), RegHum), 18) // cabinet value wins
	approx(t, readFloat32(sliceAsArray(regs2), RegHum), 50) // profile fallback
	approx(t, readFloat32(sliceAsArray(regs2), RegOutTemp), 127)
}

func TestInvalidValuesAreIgnored(t *testing.T) {
	engine, _ := newTestEngine(t, nil)
	engine.ApplyCab(mapping(), CabData{Num: 1, Temp1: ptr(21), Hum: ptr(18)})
	engine.ApplyCab(mapping(), CabData{Num: 1, Temp1: ptr(999), Hum: ptr(-5)})
	regs, _ := engine.Registers(10101)
	approx(t, readFloat32(sliceAsArray(regs), RegTemp1), 21)
	approx(t, readFloat32(sliceAsArray(regs), RegHum), 18)
}

func TestSmokeStateAndTimeout(t *testing.T) {
	engine, clock := newTestEngine(t, nil)
	engine.ApplyFswe(mapping(), FsweData{Type: 2, Num: 1, State: 0})
	regs, ok := engine.Registers(10101)
	if !ok {
		t.Fatalf("smoke packet did not create port")
	}
	if regs[RegSmokeStatus] != 1 || regs[RegSmokeState] != 1 {
		t.Fatalf("status=%d state=%d", regs[RegSmokeStatus], regs[RegSmokeState])
	}

	engine.ApplyFswe(mapping(), FsweData{Type: 2, Num: 1, State: 1})
	regs, _ = engine.Registers(10101)
	if regs[RegSmokeState] != 2 {
		t.Fatalf("state=%d want 2", regs[RegSmokeState])
	}

	clock.Advance(5*time.Minute + time.Second)
	engine.Sweep(clock.Now())
	regs, _ = engine.Registers(10101)
	if regs[RegSmokeStatus] != 2 {
		t.Fatalf("smoke status=%d want 2 after timeout", regs[RegSmokeStatus])
	}
	if regs[RegSmokeState] != 2 {
		t.Fatalf("smoke state changed on timeout: %d", regs[RegSmokeState])
	}

	engine.ApplyFswe(mapping(), FsweData{Type: 2, Num: 1, State: 0})
	regs, _ = engine.Registers(10101)
	if regs[RegSmokeStatus] != 1 || regs[RegSmokeState] != 1 {
		t.Fatalf("data did not reset status: status=%d state=%d", regs[RegSmokeStatus], regs[RegSmokeState])
	}
}

func TestHumidityTimeout(t *testing.T) {
	engine, clock := newTestEngine(t, nil)
	engine.ApplyCab(mapping(), CabData{Num: 1, Temp1: ptr(21)})
	clock.Advance(5*time.Minute + time.Second)
	engine.Sweep(clock.Now())
	regs, _ := engine.Registers(10101)
	if regs[RegHumStatus] != 2 {
		t.Fatalf("hum status=%d want 2", regs[RegHumStatus])
	}
	engine.ApplyCab(mapping(), CabData{Num: 1, Temp1: ptr(21)})
	regs, _ = engine.Registers(10101)
	if regs[RegHumStatus] != 1 {
		t.Fatalf("hum status=%d want 1 after data", regs[RegHumStatus])
	}
}

func TestUnknownSmokeTypeIgnored(t *testing.T) {
	engine, _ := newTestEngine(t, nil)
	engine.ApplyFswe(mapping(), FsweData{Type: 3, Num: 1, State: 1})
	if ports := engine.PortNumbers(); len(ports) != 0 {
		t.Fatalf("non-smoke sensor created ports: %v", ports)
	}
}

func TestCountsAndLazySlotExtension(t *testing.T) {
	var savedKey string
	var savedSlot int
	engine, _ := newTestEngine(t, func(key string, slot int) {
		savedKey, savedSlot = key, slot
	})
	engine.ApplyCounts(mapping(), Counts{Cab: 5, Smoke: 3, THC: 4})
	ports := engine.PortNumbers()
	if len(ports) != 5 {
		t.Fatalf("expected 5 ports, got %v", ports)
	}
	if savedKey != "dev" || savedSlot != 5 {
		t.Fatalf("slot callback=%q/%d", savedKey, savedSlot)
	}

	engine.ApplyCab(mapping(), CabData{Num: 7})
	ports = engine.PortNumbers()
	if len(ports) != 7 || ports[6] != 10107 {
		t.Fatalf("lazy extension failed: %v", ports)
	}
	if savedSlot != 7 {
		t.Fatalf("slot callback=%d want 7", savedSlot)
	}
	snapshot := engine.Snapshot()
	if snapshot[0].Slots != 7 {
		t.Fatalf("snapshot slots=%d", snapshot[0].Slots)
	}
}

func TestSetConfigMovesPortsAndResetsChangedMapping(t *testing.T) {
	engine, _ := newTestEngine(t, nil)
	engine.ApplyCab(mapping(), CabData{Num: 2, Temp1: ptr(25)})

	engine.SetConfig(100, []config.Mapping{{ID: 1, OneKey: "dev"}})
	regs, ok := engine.Registers(10202)
	if !ok {
		t.Fatalf("port was not repriced")
	}
	approx(t, readFloat32(sliceAsArray(regs), RegTemp1), 25)
	if _, ok := engine.Registers(10102); ok {
		t.Fatalf("old port still present")
	}

	engine.SetConfig(0, []config.Mapping{{ID: 1, OneKey: "replacement"}})
	if ports := engine.PortNumbers(); len(ports) != 0 {
		t.Fatalf("changed mapping kept stale ports: %v", ports)
	}
	if _, ok := engine.Lookup("dev"); ok {
		t.Fatalf("old onekey still resolves")
	}
	if m, ok := engine.Lookup("replacement"); !ok || m.ID != 1 {
		t.Fatalf("new mapping not found")
	}
}

func TestSnapshotContainsValues(t *testing.T) {
	engine, _ := newTestEngine(t, nil)
	engine.ApplyCab(mapping(), CabData{Num: 1, Temp1: ptr(21.5), Temp2: ptr(20), Hum: ptr(33)})
	engine.ApplyFswe(mapping(), FsweData{Type: 2, Num: 1, State: 1})
	snapshot := engine.Snapshot()
	if len(snapshot) != 1 || len(snapshot[0].Ports) != 1 {
		t.Fatalf("unexpected snapshot %+v", snapshot)
	}
	port := snapshot[0].Ports[0]
	if port.Port != 10101 || port.SmokeState != 2 || port.CabStatus != 1 {
		t.Fatalf("unexpected port view %+v", port)
	}
	approx(t, port.Temp1, 21.5)
	approx(t, port.Hum, 33)
	if port.LastCabSeconds == nil || port.LastSmokeSeconds == nil {
		t.Fatalf("timestamps missing: %+v", port)
	}
}

func TestFloat32ABOrderAndDefaultOutTemp(t *testing.T) {
	var regs [RegisterCount]uint16
	putFloat32(&regs, RegTemp1, 25)
	if regs[RegTemp1] != 0x41C8 || regs[RegTemp1+1] != 0x0000 {
		t.Fatalf("AB order wrong: %04x %04x", regs[RegTemp1], regs[RegTemp1+1])
	}
	engine, _ := newTestEngine(t, nil)
	engine.ApplyCab(mapping(), CabData{Num: 1})
	port, _ := engine.Registers(10101)
	approx(t, readFloat32(sliceAsArray(port), RegOutTemp), 127)
}

func sliceAsArray(in []uint16) *[RegisterCount]uint16 {
	var out [RegisterCount]uint16
	copy(out[:], in)
	return &out
}

func TestExportAndRestoreRegisters(t *testing.T) {
	engine, clock := newTestEngine(t, nil)
	engine.ApplyCounts(mapping(), Counts{Cab: 2})
	engine.ApplyCab(mapping(), CabData{Num: 1, Temp1: ptr(21.1), Temp2: ptr(21.2), Hum: ptr(18)})
	engine.ApplyProfile(mapping(), ProfileData{
		IP: "192.168.12.2", Version: "M5.54", Temp: ptr(22), Hum: ptr(45), OutTemp: ptr(127),
	})
	engine.ApplyFswe(mapping(), FsweData{Type: 2, Num: 2, State: 1})
	clock.Advance(time.Minute)

	snapshot := engine.ExportRegisters()
	if snapshot.Version != RegisterSnapshotVersion || !snapshot.SavedAt.Equal(clock.Now()) {
		t.Fatalf("unexpected snapshot metadata: %+v", snapshot.SavedAt)
	}
	if len(snapshot.Ports) != 2 || len(snapshot.Devices) != 1 {
		t.Fatalf("unexpected snapshot size: ports=%d devices=%d", len(snapshot.Ports), len(snapshot.Devices))
	}

	restoredEngine := New(config.Config{
		PortOffset: 0,
		Mappings:   []config.Mapping{{ID: 1, OneKey: "dev"}},
	}, nil, 5*time.Minute, discardLogger(), nil)
	restoredEngine.now = clock.Now
	restored := restoredEngine.RestoreRegisters(snapshot)
	if restored != 2 {
		t.Fatalf("restored=%d want 2", restored)
	}
	for _, port := range []int{10101, 10102} {
		want, _ := engine.Registers(port)
		got, ok := restoredEngine.Registers(port)
		if !ok {
			t.Fatalf("restored port %d missing", port)
		}
		if !slices.Equal(want, got) {
			t.Fatalf("port %d registers differ\nwant %v\ngot  %v", port, want, got)
		}
	}
	view := restoredEngine.Snapshot()
	if view[0].DeviceIP != "192.168.12.2" || view[0].Slots != 2 || len(view[0].Ports) != 2 {
		t.Fatalf("restored view=%+v", view[0])
	}

	clock.Advance(6 * time.Minute)
	restoredEngine.Sweep(clock.Now())
	regs, _ := restoredEngine.Registers(10101)
	if regs[RegHumStatus] != 2 {
		t.Fatalf("restored stale status=%d want 2", regs[RegHumStatus])
	}
	regs2, _ := restoredEngine.Registers(10102)
	if regs2[RegSmokeStatus] != 2 || regs2[RegSmokeState] != 2 {
		t.Fatalf("restored smoke status=%d state=%d", regs2[RegSmokeStatus], regs2[RegSmokeState])
	}
}

func TestRestoreSkipsChangedMappingsAndBadVersions(t *testing.T) {
	engine, clock := newTestEngine(t, nil)
	engine.ApplyCab(mapping(), CabData{Num: 1, Temp1: ptr(20)})
	snapshot := engine.ExportRegisters()

	other := New(config.Config{
		PortOffset: 0,
		Mappings:   []config.Mapping{{ID: 1, OneKey: "other"}},
	}, nil, 5*time.Minute, discardLogger(), nil)
	other.now = clock.Now
	if got := other.RestoreRegisters(snapshot); got != 0 {
		t.Fatalf("restored %d ports for mismatched onekey", got)
	}
	if ports := other.PortNumbers(); len(ports) != 0 {
		t.Fatalf("mismatched onekey created ports: %v", ports)
	}

	snapshot.Version = 99
	if got := other.RestoreRegisters(snapshot); got != 0 {
		t.Fatalf("restored unsupported version: %d", got)
	}
}

func TestRestoreRepricesPorts(t *testing.T) {
	engine, clock := newTestEngine(t, nil)
	engine.ApplyCab(mapping(), CabData{Num: 2, Temp1: ptr(26)})
	snapshot := engine.ExportRegisters()

	moved := New(config.Config{
		PortOffset: 100,
		Mappings:   []config.Mapping{{ID: 1, OneKey: "dev"}},
	}, nil, 5*time.Minute, discardLogger(), nil)
	moved.now = clock.Now
	if got := moved.RestoreRegisters(snapshot); got != 2 {
		t.Fatalf("restored=%d want 2", got)
	}
	regs, ok := moved.Registers(10202)
	if !ok {
		t.Fatalf("repriced port 10202 missing")
	}
	approx(t, readFloat32(sliceAsArray(regs), RegTemp1), 26)
}
