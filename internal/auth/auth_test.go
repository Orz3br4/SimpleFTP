package auth

import (
	"errors"
	"testing"
	"time"
)

type clock struct{ t time.Time }

func (c *clock) now() time.Time      { return c.t }
func (c *clock) add(d time.Duration) { c.t = c.t.Add(d) }
func newTest(pin string) (*Manager, *clock) {
	m := New(pin)
	c := &clock{t: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	m.now = c.now
	return m, c
}

func TestGeneratePIN(t *testing.T) {
	for i := 0; i < 200; i++ {
		p := GeneratePIN()
		if len(p) != 6 || !ValidPIN(p) {
			t.Fatalf("bad PIN %q", p)
		}
	}
}

func TestValidPIN(t *testing.T) {
	for p, want := range map[string]bool{"1234": true, "000000": true, "123": false, "12a456": false, "1234567890123": false, "": false} {
		if ValidPIN(p) != want {
			t.Errorf("ValidPIN(%q) != %v", p, want)
		}
	}
}

func TestLoginAndSession(t *testing.T) {
	m, c := newTest("123456")
	tok, _, _, err := m.Login("10.0.0.2", "123456")
	if err != nil || len(tok) != 64 {
		t.Fatalf("login: %q %v", tok, err)
	}
	if !m.Valid(tok) || m.Valid("nope") || m.Valid("") {
		t.Fatal("token validity wrong")
	}
	c.add(SessionTTL - time.Second)
	if !m.Valid(tok) {
		t.Fatal("session expired too early")
	}
	c.add(2 * time.Second)
	if m.Valid(tok) {
		t.Fatal("session should have expired")
	}

	tok2, _, _, _ := m.Login("10.0.0.2", "123456")
	m.Logout(tok2)
	if m.Valid(tok2) {
		t.Fatal("logout did not end session")
	}
}

func TestLockoutEscalates(t *testing.T) {
	m, c := newTest("123456")
	ip := "10.0.0.9"
	for i := 1; i < MaxFailures; i++ {
		_, left, _, err := m.Login(ip, "000000")
		if !errors.Is(err, ErrWrongPIN) || left != MaxFailures-i {
			t.Fatalf("attempt %d: left=%d err=%v", i, left, err)
		}
	}
	_, _, retry, err := m.Login(ip, "000000")
	if !errors.Is(err, ErrLocked) || retry != BaseLockout {
		t.Fatalf("5th wrong: retry=%v err=%v", retry, err)
	}
	// Even the right PIN is refused while locked.
	if _, _, _, err := m.Login(ip, "123456"); !errors.Is(err, ErrLocked) {
		t.Fatalf("locked login err=%v", err)
	}
	// Other IPs are unaffected.
	if _, _, _, err := m.Login("10.0.0.10", "123456"); err != nil {
		t.Fatalf("other IP: %v", err)
	}

	c.add(BaseLockout)
	for i := 0; i < MaxFailures-1; i++ {
		m.Login(ip, "000000")
	}
	_, _, retry, _ = m.Login(ip, "000000")
	if retry != 2*BaseLockout {
		t.Fatalf("second lockout = %v; want %v", retry, 2*BaseLockout)
	}

	// Escalation is capped.
	for i := 0; i < 10; i++ {
		c.add(MaxLockout)
		for j := 0; j < MaxFailures; j++ {
			_, _, retry, _ = m.Login(ip, "000000")
		}
	}
	if retry != MaxLockout {
		t.Fatalf("lockout not capped: %v", retry)
	}

	// A correct PIN after the lock clears the record.
	c.add(MaxLockout)
	if _, _, _, err := m.Login(ip, "123456"); err != nil {
		t.Fatalf("login after lockout: %v", err)
	}
	if _, left, _, _ := m.Login(ip, "000000"); left != MaxFailures-1 {
		t.Fatalf("failure count not reset: left=%d", left)
	}
}

func TestPrune(t *testing.T) {
	m, c := newTest("1234")
	m.Login("a", "0000")
	m.Login("b", "1234")
	c.add(SessionTTL + time.Hour)
	m.Login("c", "0000") // triggers prune
	if len(m.sessions) != 0 || len(m.failures) != 1 {
		t.Fatalf("sessions=%d failures=%d", len(m.sessions), len(m.failures))
	}
}
