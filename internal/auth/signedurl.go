package auth

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"time"
)

const (
	// URLLifetime is how long a signed URL stays valid.
	URLLifetime = 10 * time.Minute
	// SigningKeySize is the length of the HMAC key in bytes.
	SigningKeySize = 32
)

var ErrInvalidSignature = errors.New("auth: invalid or expired signed URL")

// URLSigner creates and checks signed URLs. Each signature binds one
// operation, one path and one expiry time. The key never leaves the laptop.
type URLSigner struct {
	key []byte
	now func() time.Time
}

func NewURLSigner(key []byte) (*URLSigner, error) {
	if len(key) < SigningKeySize {
		return nil, fmt.Errorf("auth: URL signing key must be at least %d bytes", SigningKeySize)
	}
	return &URLSigner{key: key, now: time.Now}, nil
}

// NewSigningKey returns a random key for NewURLSigner.
func NewSigningKey() ([]byte, error) {
	key := make([]byte, SigningKeySize)
	if _, err := rand.Read(key); err != nil {
		return nil, fmt.Errorf("auth: random signing key: %w", err)
	}
	return key, nil
}

// Sign returns the query string "p=...&exp=...&sig=..." for op on path.
func (s *URLSigner) Sign(op, path string) string {
	exp := strconv.FormatInt(s.now().Add(URLLifetime).Unix(), 10)
	q := url.Values{}
	q.Set("p", path)
	q.Set("exp", exp)
	q.Set("sig", base64.RawURLEncoding.EncodeToString(s.mac(op, path, exp)))
	return q.Encode()
}

// Verify checks a signature produced by Sign.
func (s *URLSigner) Verify(op, path, exp, sig string) error {
	expUnix, err := strconv.ParseInt(exp, 10, 64)
	if err != nil {
		return ErrInvalidSignature
	}
	now := s.now()
	expiry := time.Unix(expUnix, 0)
	// The agent signs its own URLs, so no clock skew applies. A far-future
	// expiry cannot come from Sign and is refused.
	if !now.Before(expiry) || expiry.Sub(now) > URLLifetime+time.Minute {
		return ErrInvalidSignature
	}
	got, err := base64.RawURLEncoding.DecodeString(sig)
	if err != nil || !hmac.Equal(got, s.mac(op, path, exp)) {
		return ErrInvalidSignature
	}
	return nil
}

// mac uses newline separators: ops are fixed words and the path guard
// rejects control characters, so the fields cannot be shifted into each
// other to forge a different message.
func (s *URLSigner) mac(op, path, exp string) []byte {
	m := hmac.New(sha256.New, s.key)
	m.Write([]byte(op + "\n" + path + "\n" + exp))
	return m.Sum(nil)
}
