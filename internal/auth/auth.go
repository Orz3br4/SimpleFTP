// Package auth implements PIN pairing: the host shows a PIN, a client that
// enters it gets a session token. Repeated wrong PINs lock the client's IP out
// for an increasing amount of time.
package auth

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"math/big"
	"sync"
	"time"
)

const (
	// MaxFailures wrong PINs in a row lock the IP out.
	MaxFailures = 5
	// BaseLockout is the first lockout; each further one doubles, up to MaxLockout.
	BaseLockout = time.Minute
	MaxLockout  = 15 * time.Minute
	// SessionTTL is how long a session stays valid after login.
	SessionTTL = 24 * time.Hour
)

var (
	ErrWrongPIN = errors.New("wrong PIN")
	ErrLocked   = errors.New("too many attempts")
)

type failState struct {
	count       int       // wrong PINs since the last lockout
	lockouts    int       // lockouts so far, for escalation
	lockedUntil time.Time //
	last        time.Time // last attempt, for pruning
}

// Manager holds the PIN and the active sessions. It is safe for concurrent use.
type Manager struct {
	pin string

	mu       sync.Mutex
	sessions map[string]time.Time // token -> expiry
	failures map[string]*failState

	now func() time.Time // replaced in tests
}

// New returns a Manager that accepts pin.
func New(pin string) *Manager {
	return &Manager{
		pin:      pin,
		sessions: map[string]time.Time{},
		failures: map[string]*failState{},
		now:      time.Now,
	}
}

// PIN returns the PIN clients must enter.
func (m *Manager) PIN() string { return m.pin }

// GeneratePIN returns a random 6-digit PIN.
func GeneratePIN() string {
	n, err := rand.Int(rand.Reader, big.NewInt(1_000_000))
	if err != nil {
		panic(err) // crypto/rand never fails on supported platforms
	}
	return fmt.Sprintf("%06d", n.Int64())
}

// ValidPIN reports whether p is acceptable as a fixed PIN (4–12 digits).
func ValidPIN(p string) bool {
	if len(p) < 4 || len(p) > 12 {
		return false
	}
	for _, c := range p {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

// Login checks pin for a client at ip. On success it returns a new session
// token. On failure it returns ErrWrongPIN (with the attempts left) or
// ErrLocked (with how long until the client may try again).
func (m *Manager) Login(ip, pin string) (token string, attemptsLeft int, retryAfter time.Duration, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.now()
	m.prune(now)

	f := m.failures[ip]
	if f != nil && now.Before(f.lockedUntil) {
		return "", 0, f.lockedUntil.Sub(now), ErrLocked
	}

	if subtle.ConstantTimeCompare([]byte(pin), []byte(m.pin)) == 1 {
		delete(m.failures, ip)
		token = randomToken()
		m.sessions[token] = now.Add(SessionTTL)
		return token, 0, 0, nil
	}

	if f == nil {
		f = &failState{}
		m.failures[ip] = f
	}
	f.last = now
	f.count++
	if f.count >= MaxFailures {
		f.count = 0
		f.lockouts++
		d := BaseLockout << (f.lockouts - 1)
		if d > MaxLockout || d <= 0 {
			d = MaxLockout
		}
		f.lockedUntil = now.Add(d)
		return "", 0, d, ErrLocked
	}
	return "", MaxFailures - f.count, 0, ErrWrongPIN
}

// Valid reports whether token belongs to a live session.
func (m *Manager) Valid(token string) bool {
	if token == "" {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	exp, ok := m.sessions[token]
	if !ok {
		return false
	}
	if !m.now().Before(exp) {
		delete(m.sessions, token)
		return false
	}
	return true
}

// Logout ends a session.
func (m *Manager) Logout(token string) {
	m.mu.Lock()
	delete(m.sessions, token)
	m.mu.Unlock()
}

// prune drops expired sessions and failure records idle for over an hour,
// so the maps cannot grow without bound. Called with m.mu held.
func (m *Manager) prune(now time.Time) {
	for t, exp := range m.sessions {
		if !now.Before(exp) {
			delete(m.sessions, t)
		}
	}
	for ip, f := range m.failures {
		if now.Sub(f.last) > time.Hour && now.After(f.lockedUntil) {
			delete(m.failures, ip)
		}
	}
}

func randomToken() string {
	b := make([]byte, 32)
	rand.Read(b)
	return hex.EncodeToString(b)
}
