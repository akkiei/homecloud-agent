package server

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestHealth(t *testing.T) {
	started := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	h := NewRouter(Options{Version: "1.2.3", StartedAt: started, Logger: discard(), Hosts: NewHostList(testHost)})

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/health", nil))

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	var got healthResponse
	if err := json.NewDecoder(rec.Body).Decode(&got); err != nil {
		t.Fatal(err)
	}
	if !got.OK || got.Version != "1.2.3" || !got.StartedAt.Equal(started) {
		t.Fatalf("body = %+v", got)
	}
}

func TestUnknownRouteReturnsJSON404(t *testing.T) {
	h := NewRouter(Options{Logger: discard(), Hosts: NewHostList(testHost)})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/setup", nil))

	if rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), `"not_found"`) {
		t.Fatalf("got %d %s", rec.Code, rec.Body.String())
	}
}

func TestRecovererHidesPanicDetails(t *testing.T) {
	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, nil))
	h := recoverer(logger)(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		panic("secret internal detail")
	}))

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/x", nil))

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d", rec.Code)
	}
	if strings.Contains(rec.Body.String(), "secret") {
		t.Fatalf("panic detail leaked to client: %s", rec.Body.String())
	}
	if !strings.Contains(logs.String(), "secret internal detail") {
		t.Fatalf("panic not logged: %s", logs.String())
	}
}

// testHost is the Host header httptest.NewRequest sets.
const testHost = "example.com"

func discard() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func TestHostGuard(t *testing.T) {
	h := NewRouter(Options{Logger: discard(), Hosts: NewHostList("127.0.0.1:8787")})
	tests := []struct {
		host string
		want int
	}{
		{"127.0.0.1:8787", http.StatusOK},
		{"attacker.example:8787", http.StatusForbidden},
		{"127.0.0.1", http.StatusForbidden},
	}
	for _, tt := range tests {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/health", nil)
		req.Host = tt.host
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != tt.want {
			t.Errorf("Host %q: status = %d, want %d", tt.host, rec.Code, tt.want)
		}
	}

	h2 := NewHostList("127.0.0.1:8787")
	h2.SetDynamic("Bright-Fox.trycloudflare.com")
	tunnel := NewRouter(Options{Logger: discard(), Hosts: h2})
	req := httptest.NewRequest(http.MethodGet, "/api/v1/health", nil)
	req.Host = "bright-fox.trycloudflare.com"
	rec0 := httptest.NewRecorder()
	tunnel.ServeHTTP(rec0, req)
	if rec0.Code != http.StatusOK {
		t.Fatalf("tunnel host: status = %d", rec0.Code)
	}
	h2.SetDynamic("")
	rec0 = httptest.NewRecorder()
	tunnel.ServeHTTP(rec0, req)
	if rec0.Code != http.StatusForbidden {
		t.Fatalf("old tunnel host after reset: status = %d", rec0.Code)
	}

	none := NewRouter(Options{Logger: discard()})
	rec := httptest.NewRecorder()
	none.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/health", nil))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("empty allow list: status = %d, want 403", rec.Code)
	}
}

func TestOriginGuard(t *testing.T) {
	h := NewRouter(Options{Logger: discard(), Hosts: NewHostList(testHost), AllowedOrigin: "https://home.vercel.app/"})
	tests := []struct {
		origin string
		want   int
	}{
		{"", http.StatusOK},
		{"https://home.vercel.app", http.StatusOK},
		{"https://evil.example", http.StatusForbidden},
		{"null", http.StatusForbidden},
	}
	for _, tt := range tests {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/health", nil)
		if tt.origin != "" {
			req.Header.Set("Origin", tt.origin)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != tt.want {
			t.Errorf("Origin %q: status = %d, want %d", tt.origin, rec.Code, tt.want)
		}
	}
}
