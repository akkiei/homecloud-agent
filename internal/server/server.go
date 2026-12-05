// Package server builds the agent's HTTP API.
package server

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
)

type Options struct {
	Version   string
	StartedAt time.Time
	Logger    *slog.Logger
}

func NewRouter(opts Options) http.Handler {
	r := chi.NewRouter()
	r.Use(recoverer(opts.Logger))

	r.Route("/api/v1", func(r chi.Router) {
		r.Get("/health", health(opts))
	})
	r.NotFound(func(w http.ResponseWriter, _ *http.Request) {
		writeError(w, http.StatusNotFound, "not_found")
	})
	return r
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
