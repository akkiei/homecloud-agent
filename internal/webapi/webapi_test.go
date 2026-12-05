package webapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

type fakeWeb struct {
	mu       sync.Mutex
	calls    []string
	beats    []Heartbeat
	failNext int
	srv      *httptest.Server
}

func newFakeWeb(t *testing.T) *fakeWeb {
	f := &fakeWeb{}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if r.URL.Path == "/api/agent/pair" {
			var body map[string]string
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body["code"] != "ABCD2345" {
				http.Error(w, `{"error":"invalid_code"}`, http.StatusNotFound)
				return
			}
			_ = json.NewEncoder(w).Encode(PairResult{AgentKey: "k", PublicKey: "p", WebBaseURL: "https://x"})
			return
		}
		if r.Header.Get("Authorization") != "Bearer good-key" {
			http.Error(w, "", http.StatusUnauthorized)
			return
		}
		if f.failNext > 0 {
			f.failNext--
			http.Error(w, "boom", http.StatusInternalServerError)
			return
		}
		f.calls = append(f.calls, r.URL.Path)
		if r.URL.Path == "/api/agent/heartbeat" {
			var hb Heartbeat
			_ = json.NewDecoder(r.Body).Decode(&hb)
			f.beats = append(f.beats, hb)
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeWeb) snapshot() ([]string, []Heartbeat) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...), append([]Heartbeat(nil), f.beats...)
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("condition not met in time")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func discard() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func TestClientRejectsWrongKey(t *testing.T) {
	f := newFakeWeb(t)
	err := NewClient(f.srv.URL).Heartbeat(context.Background(), "bad-key", Heartbeat{})
	if !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("err = %v, want ErrUnauthorized", err)
	}
}

func TestPair(t *testing.T) {
	f := newFakeWeb(t)
	c := NewClient(f.srv.URL + "/")
	got, err := c.Pair(context.Background(), "ABCD2345")
	if err != nil || got.AgentKey != "k" || got.PublicKey != "p" {
		t.Fatalf("Pair = %+v, %v", got, err)
	}
	if _, err := c.Pair(context.Background(), "WRONG123"); !errors.Is(err, ErrBadPairCode) {
		t.Fatalf("bad code err = %v", err)
	}
}

func TestHeartbeaterLifecycle(t *testing.T) {
	f := newFakeWeb(t)
	h := NewHeartbeater(NewClient(f.srv.URL), "good-key", func() Heartbeat {
		return Heartbeat{Version: "1.0", FreeBytes: 10, TotalBytes: 20}
	}, discard())
	h.interval = time.Hour // only URL changes trigger beats in this test

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { h.Run(ctx); close(done) }()

	h.SetURL("https://a.trycloudflare.com")
	waitFor(t, func() bool { _, b := f.snapshot(); return len(b) == 1 })
	_, beats := f.snapshot()
	if beats[0].URL != "https://a.trycloudflare.com" || beats[0].Version != "1.0" || beats[0].TotalBytes != 20 {
		t.Fatalf("beat = %+v", beats[0])
	}

	// Tunnel down: the agent reports offline at once.
	h.SetURL("")
	waitFor(t, func() bool { c, _ := f.snapshot(); return len(c) == 2 && c[1] == "/api/agent/offline" })

	// New tunnel URL: a fresh heartbeat with it.
	h.SetURL("https://b.trycloudflare.com")
	waitFor(t, func() bool { _, b := f.snapshot(); return len(b) == 2 && b[1].URL == "https://b.trycloudflare.com" })

	// Shutdown: offline again.
	cancel()
	<-done
	calls, _ := f.snapshot()
	if calls[len(calls)-1] != "/api/agent/offline" {
		t.Fatalf("last call = %q, want offline", calls[len(calls)-1])
	}
}

func TestHeartbeaterCountsFailures(t *testing.T) {
	f := newFakeWeb(t)
	f.failNext = FailureThreshold
	h := NewHeartbeater(NewClient(f.srv.URL), "good-key", func() Heartbeat { return Heartbeat{} }, discard())
	h.interval = 20 * time.Millisecond

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go h.Run(ctx)
	h.SetURL("https://a.trycloudflare.com")

	waitFor(t, func() bool { return h.Status().Unreachable })
	waitFor(t, func() bool { s := h.Status(); return s.Failures == 0 && !s.LastOK.IsZero() })
}

func TestPauseSendsOffline(t *testing.T) {
	f := newFakeWeb(t)
	h := NewHeartbeater(NewClient(f.srv.URL), "good-key", func() Heartbeat { return Heartbeat{} }, discard())
	h.interval = time.Hour
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go h.Run(ctx)

	h.SetURL("https://a.trycloudflare.com")
	waitFor(t, func() bool { c, _ := f.snapshot(); return len(c) == 1 })
	h.SetPaused(true)
	waitFor(t, func() bool { c, _ := f.snapshot(); return len(c) == 2 && c[1] == "/api/agent/offline" })
	if !h.Status().Paused {
		t.Fatal("status not paused")
	}
}
