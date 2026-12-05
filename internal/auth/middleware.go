package auth

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"strings"

	"github.com/akkiei/homecloud-agent/internal/audit"
)

type ctxKey struct{}

// ClaimsFrom returns the verified token claims stored by Bearer, if any.
func ClaimsFrom(ctx context.Context) (*Claims, bool) {
	c, ok := ctx.Value(ctxKey{}).(*Claims)
	return c, ok
}

// Authenticator guards the agent's file routes.
type Authenticator struct {
	tokens *TokenVerifier // nil only in development mode
	urls   *URLSigner
	logger *slog.Logger
}

func New(tokens *TokenVerifier, urls *URLSigner, logger *slog.Logger) *Authenticator {
	return &Authenticator{tokens: tokens, urls: urls, logger: logger}
}

// NewWithoutTokens skips the bearer-token check but still verifies signed
// URLs. It is for trying the API on localhost before pairing and is selected
// only by the agent's -dev-no-auth flag.
func NewWithoutTokens(urls *URLSigner, logger *slog.Logger) *Authenticator {
	return &Authenticator{urls: urls, logger: logger}
}

// Bearer requires a valid "Authorization: Bearer <token>" header.
func (a *Authenticator) Bearer(next http.Handler) http.Handler {
	if a.tokens == nil {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			actor := audit.Actor{TokenID: "dev-no-auth", IP: audit.ClientIP(r)}
			next.ServeHTTP(w, r.WithContext(audit.WithActor(r.Context(), actor)))
		})
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok || raw == "" {
			unauthorized(w)
			return
		}
		claims, err := a.tokens.Verify(raw)
		if err != nil {
			a.logger.Info("auth: token refused", "path", r.URL.Path, "error", err)
			unauthorized(w)
			return
		}
		ctx := context.WithValue(r.Context(), ctxKey{}, claims)
		ctx = audit.WithActor(ctx, audit.Actor{TokenID: claims.ID, IP: audit.ClientIP(r)})
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// SignedURL requires p, exp and sig query parameters signed for op.
func (a *Authenticator) SignedURL(op string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			q := r.URL.Query()
			if err := a.urls.Verify(op, q.Get("p"), q.Get("exp"), q.Get("sig")); err != nil {
				writeAuthError(w, http.StatusForbidden, "invalid_signature")
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// SignURL returns the signed query string for op on path.
func (a *Authenticator) SignURL(op, path string) string {
	return a.urls.Sign(op, path)
}

func unauthorized(w http.ResponseWriter) {
	w.Header().Set("WWW-Authenticate", `Bearer realm="homecloud"`)
	writeAuthError(w, http.StatusUnauthorized, "unauthorized")
}

func writeAuthError(w http.ResponseWriter, status int, code string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	// The status line is already sent; an encode failure means the client
	// went away.
	_ = json.NewEncoder(w).Encode(map[string]string{"error": code})
}
