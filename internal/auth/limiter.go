package auth

import (
	"sync"
	"time"
)

// LoginLimiter throttles password guessing per client address.
type LoginLimiter struct {
	mu       sync.Mutex
	entries  map[string]*attempt
	maxFails int
	window   time.Duration
	block    time.Duration
	now      func() time.Time
}

type attempt struct {
	fails        int
	windowStart  time.Time
	blockedUntil time.Time
}

// NewLoginLimiter allows maxFails attempts per window and then blocks the
// address for block duration.
func NewLoginLimiter(maxFails int, window, block time.Duration) *LoginLimiter {
	return &LoginLimiter{
		entries:  make(map[string]*attempt),
		maxFails: maxFails,
		window:   window,
		block:    block,
		now:      time.Now,
	}
}

// Allowed reports whether an attempt may proceed and, if not, how long the
// caller must wait.
func (l *LoginLimiter) Allowed(ip string) (bool, time.Duration) {
	now := l.now()
	l.mu.Lock()
	defer l.mu.Unlock()
	entry, ok := l.entries[ip]
	if !ok {
		return true, 0
	}
	if now.Before(entry.blockedUntil) {
		return false, entry.blockedUntil.Sub(now)
	}
	if now.Sub(entry.windowStart) > l.window {
		delete(l.entries, ip)
		return true, 0
	}
	return true, 0
}

// Fail records a failed attempt and blocks the address when the limit is hit.
func (l *LoginLimiter) Fail(ip string) {
	now := l.now()
	l.mu.Lock()
	defer l.mu.Unlock()
	entry, ok := l.entries[ip]
	if !ok || now.Sub(entry.windowStart) > l.window {
		l.entries[ip] = &attempt{fails: 1, windowStart: now}
		l.cleanupLocked(now)
		return
	}
	entry.fails++
	if entry.fails >= l.maxFails {
		entry.blockedUntil = now.Add(l.block)
		entry.fails = 0
		entry.windowStart = now
	}
}

// Reset clears failures after a successful login.
func (l *LoginLimiter) Reset(ip string) {
	l.mu.Lock()
	delete(l.entries, ip)
	l.mu.Unlock()
}

func (l *LoginLimiter) cleanupLocked(now time.Time) {
	if len(l.entries) < 1024 {
		return
	}
	for ip, entry := range l.entries {
		if now.After(entry.blockedUntil) && now.Sub(entry.windowStart) > l.window {
			delete(l.entries, ip)
		}
	}
	if len(l.entries) >= 8192 {
		// Bound memory if many distinct source addresses are seen.
		l.entries = make(map[string]*attempt)
	}
}
