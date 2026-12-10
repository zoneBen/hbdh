package app

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/zoneBen/hbdh/internal/config"
	"github.com/zoneBen/hbdh/internal/gateway"
	"github.com/zoneBen/hbdh/internal/simulator"
)

func TestRegisterPersistenceAcrossRestart(t *testing.T) {
	home := t.TempDir()
	paths, err := config.ResolvePaths(home)
	if err != nil {
		t.Fatalf("ResolvePaths: %v", err)
	}
	if err := paths.Ensure(); err != nil {
		t.Fatalf("Ensure: %v", err)
	}
	manager, _, err := config.NewManager(paths.ConfigDir)
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	port := freePort(t)
	offset := pickOffset(t, 2)
	cfg := manager.Get()
	cfg.ListenPort = port
	cfg.PortOffset = offset
	cfg.Mappings = []config.Mapping{{ID: 1, OneKey: "dev"}}
	if err := manager.Set(cfg); err != nil {
		t.Fatalf("Set: %v", err)
	}

	cancel, done := startGateway(t, home, port)
	if err := simulator.RunOnce(context.Background(), simulator.Config{
		BaseURL: fmt.Sprintf("http://127.0.0.1:%d", port),
		OneKey:  "dev", Cabinets: 2,
		BaseTemp: 23, BaseHum: 40, Jitter: 0, OutTemp: 127,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}); err != nil {
		cancel()
		<-done
		t.Fatalf("simulator: %v", err)
	}

	status := readRegisters(t, config.PortFor(offset, 1, 1), 0, 4)
	if status[0] != 1 || status[1] != 1 || status[3] != 1 {
		cancel()
		<-done
		t.Fatalf("status before restart=%v", status)
	}
	before := readRegisters(t, config.PortFor(offset, 1, 1), 100, 10)
	if got := float32FromRegs(before, 0); got != 23 {
		cancel()
		<-done
		t.Fatalf("temp before restart=%v", got)
	}
	stopGateway(t, cancel, done)

	registerFile := filepath.Join(paths.DataDir, "registers.json")
	if _, err := os.Stat(registerFile); err != nil {
		t.Fatalf("register state was not written: %v", err)
	}

	cancel, done = startGateway(t, home, port)
	after := readRegisters(t, config.PortFor(offset, 1, 1), 100, 10)
	for i := range before {
		if before[i] != after[i] {
			cancel()
			<-done
			t.Fatalf("register %d not restored: before=%04x after=%04x", i, before[i], after[i])
		}
	}
	status = readRegisters(t, config.PortFor(offset, 1, 1), 0, 4)
	if status[0] != 1 || status[1] != 1 {
		cancel()
		<-done
		t.Fatalf("freshness not restored: %v", status)
	}
	stopGateway(t, cancel, done)

	// Age every persisted timestamp and restart: the gateway must restore the
	// values but mark both data streams as timed out.
	raw, err := os.ReadFile(registerFile)
	if err != nil {
		t.Fatalf("read register state: %v", err)
	}
	var snapshot gateway.RegisterSnapshot
	if err := json.Unmarshal(raw, &snapshot); err != nil {
		t.Fatalf("parse register state: %v", err)
	}
	old := time.Now().Add(-10 * time.Minute)
	snapshot.SavedAt = old
	for i := range snapshot.Ports {
		snapshot.Ports[i].CreatedAt = old
		snapshot.Ports[i].CabLast = old
		snapshot.Ports[i].SmokeLast = old
	}
	raw, err = json.Marshal(snapshot)
	if err != nil {
		t.Fatalf("marshal register state: %v", err)
	}
	if err := os.WriteFile(registerFile, raw, 0o600); err != nil {
		t.Fatalf("age register state: %v", err)
	}

	cancel, done = startGateway(t, home, port)
	defer stopGateway(t, cancel, done)
	status = readRegisters(t, config.PortFor(offset, 1, 1), 0, 4)
	if status[0] != 2 || status[1] != 2 {
		t.Fatalf("stale status after restart=%v", status)
	}
	if status[3] != 1 {
		t.Fatalf("smoke state should be preserved, got %d", status[3])
	}
	aged := readRegisters(t, config.PortFor(offset, 1, 1), 100, 10)
	if float32FromRegs(aged, 0) != 23 {
		t.Fatalf("stale restore lost temperature")
	}
}

func startGateway(t *testing.T, home string, port int) (context.CancelFunc, chan error) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- Run(ctx, Options{Home: home, LogLevel: "error", Console: false})
	}()
	deadline := time.Now().Add(5 * time.Second)
	for {
		resp, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d/healthz", port))
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return cancel, done
			}
		}
		select {
		case err := <-done:
			cancel()
			t.Fatalf("gateway exited early: %v", err)
		default:
		}
		if time.Now().After(deadline) {
			cancel()
			t.Fatalf("gateway never became healthy")
		}
		time.Sleep(30 * time.Millisecond)
	}
}

func stopGateway(t *testing.T, cancel context.CancelFunc, done chan error) {
	t.Helper()
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("gateway stopped with error: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("gateway did not stop")
	}
}

func readRegisters(t *testing.T, port, start, quantity int) []uint16 {
	t.Helper()
	conn, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), 2*time.Second)
	if err != nil {
		t.Fatalf("dial modbus %d: %v", port, err)
	}
	defer conn.Close()
	request := make([]byte, 12)
	binary.BigEndian.PutUint16(request[0:], 1)
	binary.BigEndian.PutUint16(request[4:], 6)
	request[6] = 1
	request[7] = 3
	binary.BigEndian.PutUint16(request[8:], uint16(start))
	binary.BigEndian.PutUint16(request[10:], uint16(quantity))
	if _, err := conn.Write(request); err != nil {
		t.Fatalf("write modbus: %v", err)
	}
	response := make([]byte, 9+2*quantity)
	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, err := io.ReadFull(conn, response); err != nil {
		t.Fatalf("read modbus: %v", err)
	}
	if response[7]&0x80 != 0 {
		t.Fatalf("modbus exception %d", response[8])
	}
	if int(response[8]) != 2*quantity {
		t.Fatalf("unexpected byte count %d", response[8])
	}
	registers := make([]uint16, quantity)
	for i := 0; i < quantity; i++ {
		registers[i] = binary.BigEndian.Uint16(response[9+2*i:])
	}
	return registers
}

func float32FromRegs(registers []uint16, pair int) float32 {
	bits := uint32(registers[pair*2])<<16 | uint32(registers[pair*2+1])
	return math.Float32frombits(bits)
}

func pickOffset(t *testing.T, cabinets int) int {
	t.Helper()
	for offset := 20000; offset < 40000; offset += 100 {
		free := true
		for num := 1; num <= cabinets; num++ {
			listener, err := net.Listen("tcp", fmt.Sprintf(":%d", config.PortFor(offset, 1, num)))
			if err != nil {
				free = false
				break
			}
			_ = listener.Close()
		}
		if free {
			return offset
		}
	}
	t.Fatalf("no free Modbus port block found")
	return 0
}
