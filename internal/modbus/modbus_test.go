package modbus

import (
	"context"
	"encoding/binary"
	"io"
	"log/slog"
	"net"
	"testing"
	"time"
)

func testGetter(regs []uint16) func() ([]uint16, bool) {
	return func() ([]uint16, bool) { return regs, true }
}

func TestHandleReadHoldingRegisters(t *testing.T) {
	regs := []uint16{0x1111, 0x2222, 0x3333}
	resp := handlePDU([]byte{3, 0, 0, 0, 3}, testGetter(regs))
	want := []byte{3, 6, 0x11, 0x11, 0x22, 0x22, 0x33, 0x33}
	if string(resp) != string(want) {
		t.Fatalf("resp=% x want % x", resp, want)
	}
}

func TestHandlePDUExceptions(t *testing.T) {
	regs := make([]uint16, 120)
	tests := []struct {
		name string
		pdu  []byte
		want []byte
	}{
		{"unsupported function", []byte{6, 0, 0, 0, 1}, []byte{0x86, 0x01}},
		{"short frame", []byte{3, 0, 0, 0}, []byte{0x83, 0x03}},
		{"zero quantity", []byte{3, 0, 0, 0, 0}, []byte{0x83, 0x03}},
		{"too many registers", []byte{3, 0, 0, 0, 126}, []byte{0x83, 0x03}},
		{"address out of range", []byte{3, 0, 119, 0, 2}, []byte{0x83, 0x02}},
		{"start out of range", []byte{3, 0, 200, 0, 1}, []byte{0x83, 0x02}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := handlePDU(tt.pdu, testGetter(regs))
			if string(got) != string(tt.want) {
				t.Fatalf("got % x want % x", got, tt.want)
			}
		})
	}
}

func TestHandleFunction4Alias(t *testing.T) {
	regs := []uint16{0xABCD}
	resp := handlePDU([]byte{4, 0, 0, 0, 1}, testGetter(regs))
	want := []byte{4, 2, 0xAB, 0xCD}
	if string(resp) != string(want) {
		t.Fatalf("resp=% x want % x", resp, want)
	}
}

func TestManagerEndToEnd(t *testing.T) {
	port := freePort(t)
	registers := make([]uint16, 120)
	registers[0] = 1
	registers[100] = 0x41C8
	registers[101] = 0x0000

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	manager := NewManager(ctx, func(p int) ([]uint16, bool) {
		if p != port {
			return nil, false
		}
		out := make([]uint16, len(registers))
		copy(out, registers)
		return out, true
	}, logger)
	manager.Reconcile([]int{port})
	defer manager.Stop()

	waitListening(t, manager, port)

	conn, err := net.DialTimeout("tcp", net.JoinHostPort("127.0.0.1", itoa(port)), 2*time.Second)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer conn.Close()

	cases := []struct {
		start uint16
		qty   uint16
		want  []byte
	}{
		{0, 1, []byte{0x00, 0x01}},
		{100, 2, []byte{0x41, 0xC8, 0x00, 0x00}},
	}
	for i, testCase := range cases {
		request := make([]byte, 12)
		binary.BigEndian.PutUint16(request[0:], uint16(i+1))
		binary.BigEndian.PutUint16(request[4:], 6) // unit + 5 byte PDU
		request[6] = 9                             // arbitrary unit id
		request[7] = 3
		binary.BigEndian.PutUint16(request[8:], testCase.start)
		binary.BigEndian.PutUint16(request[10:], testCase.qty)
		if _, err := conn.Write(request); err != nil {
			t.Fatalf("write: %v", err)
		}
		response := make([]byte, 9+len(testCase.want))
		_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
		if _, err := io.ReadFull(conn, response); err != nil {
			t.Fatalf("read: %v", err)
		}
		if binary.BigEndian.Uint16(response[0:]) != uint16(i+1) {
			t.Fatalf("transaction id mismatch: % x", response)
		}
		if response[6] != 9 || response[7] != 3 || int(response[8]) != len(testCase.want) {
			t.Fatalf("unexpected header: % x", response)
		}
		if string(response[9:]) != string(testCase.want) {
			t.Fatalf("registers start=%d got % x want % x", testCase.start, response[9:], testCase.want)
		}
	}
}

func TestManagerStopsListener(t *testing.T) {
	port := freePort(t)
	ctx, cancel := context.WithCancel(context.Background())
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	manager := NewManager(ctx, func(int) ([]uint16, bool) { return make([]uint16, 1), true }, logger)
	manager.Reconcile([]int{port})
	waitListening(t, manager, port)
	manager.Reconcile(nil)
	waitNotListening(t, manager, port)
	cancel()
	manager.Stop()
}

func freePort(t *testing.T) int {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("reserve port: %v", err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	_ = listener.Close()
	return port
}

func waitListening(t *testing.T, manager *Manager, port int) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if status, ok := manager.Status()[port]; ok && status.Listening {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("port %d never started listening", port)
}

func waitNotListening(t *testing.T, manager *Manager, port int) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if status, ok := manager.Status()[port]; !ok || !status.Listening {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("port %d still listening", port)
}

func itoa(value int) string {
	if value == 0 {
		return "0"
	}
	var buf [12]byte
	i := len(buf)
	for value > 0 {
		i--
		buf[i] = byte('0' + value%10)
		value /= 10
	}
	return string(buf[i:])
}
