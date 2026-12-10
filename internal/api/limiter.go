package api

import (
	"sync"
	"time"
)

// repeatLimiter suppresses repeated warning logs from the same key.
type repeatLimiter struct {
	mu       sync.Mutex
	last     map[string]time.Time
	interval time.Duration
}

func newRepeatLimiter(interval time.Duration) *repeatLimiter {
	return &repeatLimiter{last: make(map[string]time.Time), interval: interval}
}

func (l *repeatLimiter) allow(key string) bool {
	now := time.Now()
	l.mu.Lock()
	defer l.mu.Unlock()
	if last, ok := l.last[key]; ok && now.Sub(last) < l.interval {
		return false
	}
	if len(l.last) >= 4096 {
		// Hard cap so a flood of distinct onekeys/IPs cannot grow this map
		// without bound. Resetting only costs an extra log line per key.
		l.last = make(map[string]time.Time)
	}
	l.last[key] = now
	return true
}
