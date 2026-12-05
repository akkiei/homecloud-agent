// Package auth checks access tokens issued by the web app and signs the
// short-lived URLs that browsers use for downloads and images.
package auth

import (
	"crypto/ed25519"
	"encoding/base64"
	"errors"
	"fmt"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

const (
	// Audience is the "aud" claim the web app puts in agent tokens.
	Audience = "homecloud-agent"
	// MaxTokenLifetime bounds how far in the future "exp" may be, so a
	// token minted with a long lifetime is refused.
	MaxTokenLifetime = 15 * time.Minute
	clockSkew        = 30 * time.Second
)

var ErrInvalidToken = errors.New("auth: invalid access token")

// Claims are the access-token claims the agent relies on.
type Claims struct {
	jwt.RegisteredClaims
}

// TokenVerifier checks EdDSA access tokens against the web app's public key.
type TokenVerifier struct {
	publicKey ed25519.PublicKey
	issuer    string
	now       func() time.Time
}

// ParsePublicKey decodes a raw Ed25519 public key in base64url, the "x"
// member of the web app's JWK.
func ParsePublicKey(encoded string) (ed25519.PublicKey, error) {
	raw, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		return nil, fmt.Errorf("auth: decode public key: %w", err)
	}
	if len(raw) != ed25519.PublicKeySize {
		return nil, fmt.Errorf("auth: public key must be %d bytes, got %d", ed25519.PublicKeySize, len(raw))
	}
	return ed25519.PublicKey(raw), nil
}

func NewTokenVerifier(publicKey ed25519.PublicKey, issuer string) *TokenVerifier {
	return &TokenVerifier{publicKey: publicKey, issuer: issuer, now: time.Now}
}

// Verify parses and validates a token: EdDSA signature, audience, issuer,
// expiry (with clock skew) and a lifetime no longer than MaxTokenLifetime.
func (v *TokenVerifier) Verify(raw string) (*Claims, error) {
	parser := jwt.NewParser(
		jwt.WithValidMethods([]string{jwt.SigningMethodEdDSA.Alg()}),
		jwt.WithAudience(Audience),
		jwt.WithIssuer(v.issuer),
		jwt.WithExpirationRequired(),
		jwt.WithIssuedAt(),
		jwt.WithLeeway(clockSkew),
		jwt.WithTimeFunc(v.now),
	)
	claims := &Claims{}
	if _, err := parser.ParseWithClaims(raw, claims, func(*jwt.Token) (any, error) {
		return v.publicKey, nil
	}); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidToken, err)
	}
	if claims.ExpiresAt.Sub(v.now()) > MaxTokenLifetime+clockSkew {
		return nil, fmt.Errorf("%w: lifetime exceeds %s", ErrInvalidToken, MaxTokenLifetime)
	}
	return claims, nil
}
