package secret

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"sync"
)

// NewToken returns a random token of 256 bits that can stand in an address, for
// sessions, webhook secrets and setup links.
func NewToken() string {
	b := make([]byte, 32)
	_, _ = rand.Read(b) // never fails
	return base64.RawURLEncoding.EncodeToString(b)
}

// HashToken is the form in which a random token is stored, so that a stolen
// database gives no live session. It is not for passwords.
func HashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// Equal compares two secrets in time that does not depend on where they differ,
// nor on their lengths.
func Equal(a, b string) bool {
	x, y := sha256.Sum256([]byte(a)), sha256.Sum256([]byte(b))
	return subtle.ConstantTimeCompare(x[:], y[:]) == 1
}

// Setup is the one-time token of the first start: without it nobody can make
// the admin account. It is safe for concurrent use.
type Setup struct {
	mu    sync.Mutex
	token string
	used  bool
}

// NewSetup makes a fresh setup token. It lives only in memory.
func NewSetup() *Setup { return &Setup{token: NewToken()} }

// Token is the value to print in the setup link.
func (s *Setup) Token() string { return s.token }

// Check reports whether the token is the right one and still unused, without
// using it up: for showing the form.
func (s *Setup) Check(token string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.fits(token)
}

// Use is Check that also uses the token up: it says yes only once.
func (s *Setup) Use(token string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.fits(token) {
		return false
	}
	s.used = true
	return true
}

func (s *Setup) fits(token string) bool { return !s.used && s.token != "" && Equal(token, s.token) }
