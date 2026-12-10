package modbus

import (
	"context"
	"log/slog"
	"sync"
	"time"
)

// Manager keeps exactly one supervised listener per desired Modbus port.
type Manager struct {
	mu      sync.Mutex
	get     Getter
	log     *slog.Logger
	ctx     context.Context
	cancel  context.CancelFunc
	runners map[int]*runner
	wg      sync.WaitGroup
}

// NewManager creates a manager bound to the application lifecycle context.
func NewManager(parent context.Context, get Getter, log *slog.Logger) *Manager {
	if log == nil {
		log = slog.Default()
	}
	ctx, cancel := context.WithCancel(parent)
	return &Manager{
		get:     get,
		log:     log,
		ctx:     ctx,
		cancel:  cancel,
		runners: make(map[int]*runner),
	}
}

// Reconcile starts listeners for new ports and stops listeners for removed
// ports. It is safe to call repeatedly; unchanged ports keep their sockets.
func (m *Manager) Reconcile(ports []int) {
	want := make(map[int]struct{}, len(ports))
	for _, port := range ports {
		if port > 0 && port <= 65535 {
			want[port] = struct{}{}
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.ctx.Err() != nil {
		return
	}
	for port, r := range m.runners {
		if _, ok := want[port]; !ok {
			r.cancel()
			delete(m.runners, port)
			m.log.Info("modbus port retired", "port", port)
		}
	}
	for port := range want {
		if _, ok := m.runners[port]; ok {
			continue
		}
		ctx, cancel := context.WithCancel(m.ctx)
		r := &runner{port: port, get: m.get, log: m.log, ctx: ctx, cancel: cancel}
		m.runners[port] = r
		m.wg.Add(1)
		go func() {
			defer m.wg.Done()
			r.run()
		}()
		m.log.Info("modbus port scheduled", "port", port)
	}
}

// Status returns the state of every port currently managed.
func (m *Manager) Status() map[int]PortStatus {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make(map[int]PortStatus, len(m.runners))
	for port, r := range m.runners {
		out[port] = r.status()
	}
	return out
}

// Stop cancels every listener and waits briefly for connections to drain.
func (m *Manager) Stop() {
	m.cancel()
	m.mu.Lock()
	for _, r := range m.runners {
		r.cancel()
	}
	m.mu.Unlock()
	done := make(chan struct{})
	go func() {
		m.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		m.log.Warn("timed out waiting for modbus listeners to stop")
	}
}
