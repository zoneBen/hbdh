package auth

import (
	"strings"
	"testing"
	"time"
)

func TestHashAndVerify(t *testing.T) {
	hash, err := HashPassword("dtct+123")
	if err != nil {
		t.Fatalf("HashPassword: %v", err)
	}
	if !strings.HasPrefix(hash, "pbkdf2-sha256$") {
		t.Fatalf("unexpected hash format %q", hash)
	}
	if !VerifyPassword(hash, "dtct+123") {
		t.Fatalf("correct password rejected")
	}
	if VerifyPassword(hash, "wrong") {
		t.Fatalf("wrong password accepted")
	}
	if VerifyPassword("garbage", "dtct+123") {
		t.Fatalf("malformed hash accepted")
	}
}

func TestPasswordPolicy(t *testing.T) {
	if err := ValidatePassword("short"); err == nil {
		t.Fatalf("short password accepted")
	}
	if err := ValidatePassword("has\ncontrol"); err == nil {
		t.Fatalf("control characters accepted")
	}
}

type fakeClock struct{ now time.Time }

func (f *fakeClock) Now() time.Time { return f.now }

func TestLoginLimiter(t *testing.T) {
	clock := &fakeClock{now: time.Unix(1000, 0)}
	limiter := NewLoginLimiter(3, time.Minute, 5*time.Minute)
	limiter.now = clock.Now

	for i := 0; i < 3; i++ {
		if ok, _ := limiter.Allowed("1.2.3.4"); !ok {
			t.Fatalf("blocked early at attempt %d", i)
		}
		limiter.Fail("1.2.3.4")
	}
	if ok, wait := limiter.Allowed("1.2.3.4"); ok || wait <= 0 {
		t.Fatalf("expected block, ok=%v wait=%v", ok, wait)
	}
	clock.now = clock.now.Add(6 * time.Minute)
	if ok, _ := limiter.Allowed("1.2.3.4"); !ok {
		t.Fatalf("block did not expire")
	}
}

func TestSessions(t *testing.T) {
	store := NewSessionStore(20 * time.Millisecond)
	token, session, err := store.Create("admin")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if token == "" || session.Username != "admin" {
		t.Fatalf("bad session %+v", session)
	}
	if _, ok := store.Get(token); !ok {
		t.Fatalf("session not found")
	}
	time.Sleep(30 * time.Millisecond)
	if _, ok := store.Get(token); ok {
		t.Fatalf("expired session accepted")
	}
}
