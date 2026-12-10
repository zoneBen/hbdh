package auth

import (
	"crypto/rand"
	"encoding/base64"
	"sync"
	"time"
)

// Session is an authenticated administrator session.
type Session struct {
	Username string
	Expires  time.Time
}

// SessionStore keeps sessions in memory. A restart invalidates every session,
// which is acceptable and avoids persisting bearer tokens on disk.
type SessionStore struct {
	mu       sync.Mutex
	sessions map[string]Session
	ttl      time.Duration
}

// NewSessionStore creates a store whose sessions live for ttl.
func NewSessionStore(ttl time.Duration) *SessionStore {
	return &SessionStore{sessions: make(map[string]Session), ttl: ttl}
}

// Create issues a new random session token.
func (s *SessionStore) Create(username string) (string, Session, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", Session{}, err
	}
	token := base64.RawURLEncoding.EncodeToString(raw)
	session := Session{Username: username, Expires: time.Now().Add(s.ttl)}
	s.mu.Lock()
	s.sessions[token] = session
	s.mu.Unlock()
	return token, session, nil
}

// Get returns a session when the token is valid and not expired.
func (s *SessionStore) Get(token string) (Session, bool) {
	if token == "" {
		return Session{}, false
	}
	now := time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	session, ok := s.sessions[token]
	if !ok {
		return Session{}, false
	}
	if now.After(session.Expires) {
		delete(s.sessions, token)
		return Session{}, false
	}
	return session, true
}

// Delete removes a single session.
func (s *SessionStore) Delete(token string) {
	s.mu.Lock()
	delete(s.sessions, token)
	s.mu.Unlock()
}

// DeleteAll invalidates every session, for example after a password change.
func (s *SessionStore) DeleteAll() {
	s.mu.Lock()
	s.sessions = make(map[string]Session)
	s.mu.Unlock()
}

// Cleanup drops expired sessions; call it periodically.
func (s *SessionStore) Cleanup() {
	now := time.Now()
	s.mu.Lock()
	for token, session := range s.sessions {
		if now.After(session.Expires) {
			delete(s.sessions, token)
		}
	}
	s.mu.Unlock()
}
