package modbus

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"log/slog"
	"net"
	"runtime/debug"
	"sync"
	"sync/atomic"
	"time"

	"github.com/zoneBen/hbdh/internal/platform"
)

// Getter returns a copy of the holding registers for a port.
type Getter func(port int) ([]uint16, bool)

const (
	maxPDULength     = 253
	maxReadRegisters = 125
	idleTimeout      = 120 * time.Second
	writeTimeout     = 10 * time.Second
	maxConnections   = 128
)

// PortStatus describes the health of one Modbus listener.
type PortStatus struct {
	Port        int    `json:"port"`
	Listening   bool   `json:"listening"`
	LastError   string `json:"last_error,omitempty"`
	Connections int64  `json:"connections"`
}

type runner struct {
	port   int
	get    Getter
	log    *slog.Logger
	ctx    context.Context
	cancel context.CancelFunc

	mu        sync.Mutex
	listening bool
	lastErr   string
	conns     atomic.Int64
}

func (r *runner) run() {
	backoff := time.Second
	warned := false
	for {
		if r.ctx.Err() != nil {
			return
		}
		ln, err := platform.ListenTCP(r.ctx, r.port)
		if err != nil {
			r.setStatus(false, err.Error())
			if !warned {
				r.log.Warn("modbus port unavailable; retrying", "port", r.port, "error", err)
				warned = true
			}
			if !sleepContext(r.ctx, backoff) {
				return
			}
			if backoff < 30*time.Second {
				backoff *= 2
				if backoff > 30*time.Second {
					backoff = 30 * time.Second
				}
			}
			continue
		}
		backoff = time.Second
		warned = false
		r.setStatus(true, "")
		r.log.Info("modbus listener started", "port", r.port)

		err = r.serve(ln)
		r.setStatus(false, "")
		if r.ctx.Err() != nil {
			return
		}
		r.log.Warn("modbus listener stopped; restarting", "port", r.port, "error", err)
		if !sleepContext(r.ctx, time.Second) {
			return
		}
	}
}

func (r *runner) serve(ln net.Listener) error {
	var (
		activeMu sync.Mutex
		active   = make(map[net.Conn]struct{})
		wg       sync.WaitGroup
		sem      = make(chan struct{}, maxConnections)
		done     = make(chan struct{})
	)
	closeAll := func() {
		activeMu.Lock()
		for conn := range active {
			_ = conn.Close()
		}
		activeMu.Unlock()
	}
	go func() {
		select {
		case <-r.ctx.Done():
			_ = ln.Close()
			closeAll()
		case <-done:
		}
	}()
	defer func() {
		close(done)
		_ = ln.Close()
		closeAll()
		wg.Wait()
	}()

	for {
		conn, err := ln.Accept()
		if err != nil {
			if r.ctx.Err() != nil {
				return nil
			}
			var netErr net.Error
			if errors.As(err, &netErr) && netErr.Timeout() {
				continue
			}
			return err
		}
		select {
		case sem <- struct{}{}:
		default:
			r.log.Warn("modbus connection limit reached", "port", r.port)
			_ = conn.Close()
			continue
		}
		activeMu.Lock()
		active[conn] = struct{}{}
		activeMu.Unlock()
		r.conns.Add(1)
		wg.Add(1)
		go func(c net.Conn) {
			defer wg.Done()
			defer func() {
				activeMu.Lock()
				delete(active, c)
				activeMu.Unlock()
				<-sem
				r.conns.Add(-1)
				_ = c.Close()
			}()
			defer func() {
				if rec := recover(); rec != nil {
					r.log.Error("panic serving modbus connection",
						"port", r.port, "panic", rec, "stack", string(debug.Stack()))
				}
			}()
			r.handleConn(c)
		}(conn)
	}
}

func (r *runner) handleConn(conn net.Conn) {
	get := func() ([]uint16, bool) { return r.get(r.port) }
	header := make([]byte, 7)
	for {
		_ = conn.SetReadDeadline(time.Now().Add(idleTimeout))
		if _, err := io.ReadFull(conn, header); err != nil {
			return
		}
		protocol := binary.BigEndian.Uint16(header[2:4])
		length := int(binary.BigEndian.Uint16(header[4:6]))
		if protocol != 0 || length < 2 || length > 1+maxPDULength {
			r.log.Warn("invalid modbus mbap header",
				"port", r.port, "protocol", protocol, "length", length)
			return
		}
		pdu := make([]byte, length-1)
		if _, err := io.ReadFull(conn, pdu); err != nil {
			return
		}
		resp := handlePDU(pdu, get)
		if resp == nil {
			return
		}
		out := make([]byte, 7+len(resp))
		copy(out[0:2], header[0:2])
		binary.BigEndian.PutUint16(out[4:6], uint16(len(resp)+1))
		out[6] = header[6]
		copy(out[7:], resp)
		_ = conn.SetWriteDeadline(time.Now().Add(writeTimeout))
		if _, err := conn.Write(out); err != nil {
			return
		}
	}
}

// handlePDU answers function code 3 (and the read-only alias 4). It returns nil
// when the frame is unusable and the connection should be closed.
func handlePDU(pdu []byte, get func() ([]uint16, bool)) []byte {
	if len(pdu) < 1 {
		return nil
	}
	fc := pdu[0]
	if fc != 3 && fc != 4 {
		return exception(fc, 0x01) // illegal function
	}
	if len(pdu) != 5 {
		return exception(fc, 0x03) // illegal data value
	}
	start := int(binary.BigEndian.Uint16(pdu[1:3]))
	quantity := int(binary.BigEndian.Uint16(pdu[3:5]))
	if quantity < 1 || quantity > maxReadRegisters {
		return exception(fc, 0x03)
	}
	registers, ok := get()
	if !ok || start < 0 || start >= len(registers) || start+quantity > len(registers) {
		return exception(fc, 0x02) // illegal data address
	}
	resp := make([]byte, 2+2*quantity)
	resp[0] = fc
	resp[1] = byte(2 * quantity)
	for i := 0; i < quantity; i++ {
		binary.BigEndian.PutUint16(resp[2+2*i:], registers[start+i])
	}
	return resp
}

func exception(fc, code byte) []byte {
	return []byte{fc | 0x80, code}
}

func (r *runner) setStatus(listening bool, lastErr string) {
	r.mu.Lock()
	r.listening = listening
	r.lastErr = lastErr
	r.mu.Unlock()
}

func (r *runner) status() PortStatus {
	r.mu.Lock()
	defer r.mu.Unlock()
	return PortStatus{
		Port:        r.port,
		Listening:   r.listening,
		LastError:   r.lastErr,
		Connections: r.conns.Load(),
	}
}

func sleepContext(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}
