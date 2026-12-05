// Package server builds the agent's HTTP API.
package server

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/rs/cors"

	"github.com/akkiei/homecloud-agent/internal/audit"
	"github.com/akkiei/homecloud-agent/internal/files"
	"github.com/akkiei/homecloud-agent/internal/thumbs"
)

// Authenticator protects the file routes. Bearer guards API calls; SignedURL
// guards links that browsers fetch without headers (downloads, thumbnails);
// SignURL creates those links.
type Authenticator interface {
	Bearer(next http.Handler) http.Handler
	SignedURL(op string) func(next http.Handler) http.Handler
	SignURL(op, path string) string
}

type Options struct {
	Version   string
	StartedAt time.Time
	Logger    *slog.Logger

	// Hosts lists the Host header values the agent answers: the loopback
	// address plus the current tunnel host. A nil list refuses every request.
	Hosts *HostList
	// AllowedOrigin is the web app origin (webBaseUrl). Requests carrying
	// any other Origin header are refused.
	AllowedOrigin string

	// Files and Auth enable the file API. Without an authenticator the file
	// routes are not mounted at all.
	Files *files.Service
	Auth  Authenticator
	// Uploads serves tus uploads under /api/v1/uploads/; it is mounted
	// behind the bearer check together with the file API.
	Uploads http.Handler
	// Thumbs makes image thumbnails; nil leaves them out.
	Thumbs *thumbs.Service
	// Setup serves the local setup page at /setup; it checks its own host,
	// origin and token.
	Setup http.Handler
	// Transfers wraps downloads, zips and uploads, for keep-awake and the
	// tray's transfer count. Nil leaves them unwrapped.
	Transfers func(http.Handler) http.Handler
	// Audit records changes; nil records nothing.
	Audit *audit.Log
}

func NewRouter(opts Options) http.Handler {
	r := chi.NewRouter()
	r.Use(recoverer(opts.Logger))
	r.Use(hostGuard(opts.Hosts))
	transfers := opts.Transfers
	if transfers == nil {
		transfers = func(h http.Handler) http.Handler { return h }
	}

	r.Route("/api/v1", func(r chi.Router) {
		r.Use(originGuard(opts.AllowedOrigin))
		if opts.AllowedOrigin != "" {
			r.Use(corsFor(opts.AllowedOrigin))
		}
		r.Get("/health", health(opts))
		if opts.Files != nil && opts.Auth != nil {
			mountFiles(r, opts.Files, opts.Auth, opts.Thumbs, transfers, opts.Audit, opts.Logger)
			if opts.Uploads != nil {
				r.With(opts.Auth.Bearer, transfers).Handle("/uploads/*", opts.Uploads)
			}
		}
	})
	if opts.Setup != nil {
		r.Handle("/setup", opts.Setup)
		r.Handle("/setup/*", opts.Setup)
	}
	r.NotFound(func(w http.ResponseWriter, _ *http.Request) {
		writeError(w, http.StatusNotFound, "not_found")
	})
	r.MethodNotAllowed(func(w http.ResponseWriter, _ *http.Request) {
		writeError(w, http.StatusMethodNotAllowed, "method_not_allowed")
	})
	return r
}

// HostList holds fixed hosts plus one that changes at runtime (the tunnel
// host, which is new on every quick-tunnel start).
type HostList struct {
	mu      sync.RWMutex
	fixed   map[string]bool
	dynamic string
}

func NewHostList(fixed ...string) *HostList {
	l := &HostList{fixed: make(map[string]bool, len(fixed))}
	for _, h := range fixed {
		l.fixed[strings.ToLower(h)] = true
	}
	return l
}

// SetDynamic replaces the runtime host; "" removes it.
func (l *HostList) SetDynamic(host string) {
	l.mu.Lock()
	l.dynamic = strings.ToLower(host)
	l.mu.Unlock()
}

func (l *HostList) Allowed(host string) bool {
	if l == nil {
		return false
	}
	host = strings.ToLower(host)
	l.mu.RLock()
	defer l.mu.RUnlock()
	return l.fixed[host] || (l.dynamic != "" && host == l.dynamic)
}

// hostGuard refuses requests whose Host header is not expected. This blocks
// DNS rebinding: a web page that points its own hostname at 127.0.0.1 still
// sends that hostname, not the agent's.
func hostGuard(hosts *HostList) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !hosts.Allowed(r.Host) {
				writeError(w, http.StatusForbidden, "host_not_allowed")
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// corsFor lets the web app call the agent from the browser. The tus upload
// headers are listed now so M6 needs no CORS change.
func corsFor(origin string) func(http.Handler) http.Handler {
	return cors.New(cors.Options{
		AllowedOrigins: []string{strings.TrimSuffix(origin, "/")},
		AllowedMethods: []string{http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPatch, http.MethodDelete},
		AllowedHeaders: []string{
			"Authorization", "Content-Type",
			"Tus-Resumable", "Upload-Length", "Upload-Metadata", "Upload-Offset", "Upload-Defer-Length", "Upload-Concat",
		},
		ExposedHeaders: []string{
			"Location", "Tus-Resumable", "Upload-Offset", "Upload-Length", "Upload-Final-Path",
			"Content-Disposition", "Content-Range", "Content-Length", "Accept-Ranges",
		},
		MaxAge: 600,
	}).Handler
}

// originGuard refuses requests sent by pages from other origins. Browsers
// add Origin to cross-origin fetches and to every POST, so a foreign site
// cannot drive the API through the user's browser.
func originGuard(allowed string) func(http.Handler) http.Handler {
	allowed = strings.TrimSuffix(allowed, "/")
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if origin := r.Header.Get("Origin"); origin != "" && (allowed == "" || !strings.EqualFold(origin, allowed)) {
				writeError(w, http.StatusForbidden, "origin_not_allowed")
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

type healthResponse struct {
	OK        bool      `json:"ok"`
	Version   string    `json:"version"`
	StartedAt time.Time `json:"startedAt"`
}

func health(opts Options) http.HandlerFunc {
	resp := healthResponse{OK: true, Version: opts.Version, StartedAt: opts.StartedAt.UTC()}
	return func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, resp)
	}
}

// recoverer turns a handler panic into a logged error and a generic 500, so
// one bad request cannot take the agent down or leak a stack trace.
func recoverer(logger *slog.Logger) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			defer func() {
				rec := recover()
				if rec == nil {
					return
				}
				if rec == http.ErrAbortHandler {
					panic(rec)
				}
				logger.Error("server: handler panic", "method", r.Method, "path", r.URL.Path, "panic", rec)
				writeError(w, http.StatusInternalServerError, "internal_error")
			}()
			next.ServeHTTP(w, r)
		})
	}
}

type errorResponse struct {
	Error string `json:"error"`
}

func writeError(w http.ResponseWriter, status int, code string) {
	writeJSON(w, status, errorResponse{Error: code})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	// The status line is already sent; an encode failure here means the
	// client went away, which needs no further handling.
	_ = json.NewEncoder(w).Encode(v)
}
