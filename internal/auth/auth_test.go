package auth

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

const issuer = "https://home.vercel.app"

var now = time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)

func newKeys(t *testing.T) (ed25519.PublicKey, ed25519.PrivateKey) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return pub, priv
}

func mint(t *testing.T, priv ed25519.PrivateKey, method jwt.SigningMethod, edit func(*jwt.RegisteredClaims)) string {
	t.Helper()
	c := jwt.RegisteredClaims{
		Subject:   "owner",
		Audience:  jwt.ClaimStrings{Audience},
		Issuer:    issuer,
		ID:        "jti-1",
		IssuedAt:  jwt.NewNumericDate(now),
		ExpiresAt: jwt.NewNumericDate(now.Add(15 * time.Minute)),
	}
	if edit != nil {
		edit(&c)
	}
	var key any = priv
	if method == jwt.SigningMethodHS256 {
		key = []byte("shared-secret")
	}
	s, err := jwt.NewWithClaims(method, c).SignedString(key)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func newVerifier(pub ed25519.PublicKey) *TokenVerifier {
	v := NewTokenVerifier(pub, issuer)
	v.now = func() time.Time { return now }
	return v
}

func TestVerifyAcceptsValidToken(t *testing.T) {
	pub, priv := newKeys(t)
	claims, err := newVerifier(pub).Verify(mint(t, priv, jwt.SigningMethodEdDSA, nil))
	if err != nil {
		t.Fatal(err)
	}
	if claims.Subject != "owner" || claims.ID != "jti-1" {
		t.Fatalf("claims = %+v", claims)
	}
}

func TestVerifyRejectsBadTokens(t *testing.T) {
	pub, priv := newKeys(t)
	_, otherPriv := newKeys(t)
	tests := []struct {
		name  string
		token string
	}{
		{"expired", mint(t, priv, jwt.SigningMethodEdDSA, func(c *jwt.RegisteredClaims) {
			c.ExpiresAt = jwt.NewNumericDate(now.Add(-time.Minute))
		})},
		{"wrong audience", mint(t, priv, jwt.SigningMethodEdDSA, func(c *jwt.RegisteredClaims) {
			c.Audience = jwt.ClaimStrings{"something-else"}
		})},
		{"wrong issuer", mint(t, priv, jwt.SigningMethodEdDSA, func(c *jwt.RegisteredClaims) { c.Issuer = "https://evil.example" })},
		{"no expiry", mint(t, priv, jwt.SigningMethodEdDSA, func(c *jwt.RegisteredClaims) { c.ExpiresAt = nil })},
		{"lifetime too long", mint(t, priv, jwt.SigningMethodEdDSA, func(c *jwt.RegisteredClaims) {
			c.ExpiresAt = jwt.NewNumericDate(now.Add(24 * time.Hour))
		})},
		{"issued in the future", mint(t, priv, jwt.SigningMethodEdDSA, func(c *jwt.RegisteredClaims) {
			c.IssuedAt = jwt.NewNumericDate(now.Add(10 * time.Minute))
		})},
		{"signed by another key", mint(t, otherPriv, jwt.SigningMethodEdDSA, nil)},
		{"HMAC algorithm", mint(t, priv, jwt.SigningMethodHS256, nil)},
		{"tampered payload", tamper(mint(t, priv, jwt.SigningMethodEdDSA, nil))},
		{"alg none", "eyJhbGciOiJub25lIiwidHlwIjoiSldUIn0.eyJzdWIiOiJvd25lciJ9."},
		{"garbage", "not-a-jwt"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := newVerifier(pub).Verify(tt.token); !errors.Is(err, ErrInvalidToken) {
				t.Fatalf("Verify error = %v, want ErrInvalidToken", err)
			}
		})
	}
}

func TestVerifyAllowsClockSkew(t *testing.T) {
	pub, priv := newKeys(t)
	token := mint(t, priv, jwt.SigningMethodEdDSA, func(c *jwt.RegisteredClaims) {
		c.IssuedAt = jwt.NewNumericDate(now.Add(20 * time.Second))
		c.ExpiresAt = jwt.NewNumericDate(now.Add(-20 * time.Second))
	})
	if _, err := newVerifier(pub).Verify(token); err != nil {
		t.Fatalf("token within 30 s skew refused: %v", err)
	}
}

// tamper swaps the payload for one with a different subject, keeping the
// original signature.
func tamper(token string) string {
	parts := splitDots(token)
	payload := base64.RawURLEncoding.EncodeToString([]byte(`{"sub":"admin","aud":"homecloud-agent","iss":"` + issuer + `","exp":` + strconv.FormatInt(now.Add(time.Minute).Unix(), 10) + `}`))
	return parts[0] + "." + payload + "." + parts[2]
}

func splitDots(s string) []string {
	var out []string
	start := 0
	for i := 0; i < len(s); i++ {
		if s[i] == '.' {
			out = append(out, s[start:i])
			start = i + 1
		}
	}
	return append(out, s[start:])
}

func TestParsePublicKey(t *testing.T) {
	pub, _ := newKeys(t)
	got, err := ParsePublicKey(base64.RawURLEncoding.EncodeToString(pub))
	if err != nil || !got.Equal(pub) {
		t.Fatalf("ParsePublicKey = %v, %v", got, err)
	}
	for _, bad := range []string{"", "!!!", base64.RawURLEncoding.EncodeToString([]byte("short"))} {
		if _, err := ParsePublicKey(bad); err == nil {
			t.Errorf("ParsePublicKey(%q) succeeded", bad)
		}
	}
}

func newSigner(t *testing.T, at *time.Time) *URLSigner {
	t.Helper()
	key, err := NewSigningKey()
	if err != nil {
		t.Fatal(err)
	}
	s, err := NewURLSigner(key)
	if err != nil {
		t.Fatal(err)
	}
	s.now = func() time.Time { return *at }
	return s
}

func TestSignedURLRoundTrip(t *testing.T) {
	clock := now
	s := newSigner(t, &clock)
	q, err := url.ParseQuery(s.Sign("dl", "/photos/2026/a b.jpg"))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Verify("dl", q.Get("p"), q.Get("exp"), q.Get("sig")); err != nil {
		t.Fatalf("Verify fresh URL: %v", err)
	}
	if q.Get("p") != "/photos/2026/a b.jpg" {
		t.Fatalf("p = %q", q.Get("p"))
	}
}

func TestSignedURLRejections(t *testing.T) {
	clock := now
	s := newSigner(t, &clock)
	q, _ := url.ParseQuery(s.Sign("dl", "/photos/a.jpg"))
	p, exp, sig := q.Get("p"), q.Get("exp"), q.Get("sig")
	farFuture := strconv.FormatInt(now.Add(time.Hour).Unix(), 10)

	tests := []struct {
		name, op, p, exp, sig string
	}{
		{"other path", "dl", "/photos/b.jpg", exp, sig},
		{"other operation", "thumb", p, exp, sig},
		{"changed expiry", "dl", p, farFuture, sig},
		{"bad expiry", "dl", p, "soon", sig},
		{"bad signature encoding", "dl", p, exp, "***"},
		{"empty signature", "dl", p, exp, ""},
	}
	for _, tt := range tests {
		if err := s.Verify(tt.op, tt.p, tt.exp, tt.sig); !errors.Is(err, ErrInvalidSignature) {
			t.Errorf("%s: error = %v", tt.name, err)
		}
	}

	clock = now.Add(URLLifetime)
	if err := s.Verify("dl", p, exp, sig); !errors.Is(err, ErrInvalidSignature) {
		t.Fatalf("expired URL accepted: %v", err)
	}
}

func TestSignedURLKeyIsPerAgent(t *testing.T) {
	clock := now
	a, b := newSigner(t, &clock), newSigner(t, &clock)
	q, _ := url.ParseQuery(a.Sign("dl", "/photos/a.jpg"))
	if err := b.Verify("dl", q.Get("p"), q.Get("exp"), q.Get("sig")); err == nil {
		t.Fatal("URL signed by another key accepted")
	}
	if _, err := NewURLSigner([]byte("short")); err == nil {
		t.Fatal("short signing key accepted")
	}
}

func TestMiddleware(t *testing.T) {
	pub, priv := newKeys(t)
	clock := now
	signer := newSigner(t, &clock)
	a := New(newVerifier(pub), signer, slog.New(slog.NewTextHandler(io.Discard, nil)))

	var gotSubject string
	ok := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if c, found := ClaimsFrom(r.Context()); found {
			gotSubject = c.Subject
		}
		w.WriteHeader(http.StatusNoContent)
	})
	bearer := a.Bearer(ok)
	signed := a.SignedURL("dl")(ok)

	tests := []struct {
		name    string
		handler http.Handler
		target  string
		header  string
		want    int
	}{
		{"valid bearer", bearer, "/x", "Bearer " + mint(t, priv, jwt.SigningMethodEdDSA, nil), http.StatusNoContent},
		{"missing header", bearer, "/x", "", http.StatusUnauthorized},
		{"wrong scheme", bearer, "/x", "Basic abc", http.StatusUnauthorized},
		{"bad token", bearer, "/x", "Bearer nope", http.StatusUnauthorized},
		{"valid signature", signed, "/dl?" + a.SignURL("dl", "/photos/a.jpg"), "", http.StatusNoContent},
		{"missing signature", signed, "/dl?p=/photos/a.jpg", "", http.StatusForbidden},
		{"signature for another op", signed, "/dl?" + a.SignURL("thumb", "/photos/a.jpg"), "", http.StatusForbidden},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, tt.target, nil)
			if tt.header != "" {
				req.Header.Set("Authorization", tt.header)
			}
			rec := httptest.NewRecorder()
			tt.handler.ServeHTTP(rec, req)
			if rec.Code != tt.want {
				t.Fatalf("status = %d, want %d (%s)", rec.Code, tt.want, rec.Body.String())
			}
		})
	}
	if gotSubject != "owner" {
		t.Fatalf("claims not passed to handler, subject = %q", gotSubject)
	}

	devMode := NewWithoutTokens(signer, slog.New(slog.NewTextHandler(io.Discard, nil)))
	rec := httptest.NewRecorder()
	devMode.Bearer(ok).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/x", nil))
	if rec.Code != http.StatusNoContent {
		t.Fatalf("dev mode bearer status = %d", rec.Code)
	}
}
