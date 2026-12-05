// Package power keeps the laptop awake during transfers and reports sleep
// and resume.
package power

import (
	"context"
	"net/http"
	"sync"
	"time"
)

// Linger keeps the laptop awake this long after the last transfer ends.
const Linger = 2 * time.Minute

type Mode string

const (
	DuringTransfers   Mode = "during-transfers"
	AlwaysWhileOnline Mode = "always-while-online"
	Never             Mode = "never"
)

// Tracker counts running transfers and holds the keep-awake request.
type Tracker struct {
	mu      sync.Mutex
	active  int
	lastEnd time.Time
	mode    Mode
	keeper  keeper
	now     func() time.Time
	wake    chan struct{}
}

type keeper interface{ Set(awake bool) }

func NewTracker(mode Mode) *Tracker {
	return &Tracker{mode: mode, keeper: newKeeper(), now: time.Now, wake: make(chan struct{}, 1)}
}

func (t *Tracker) SetMode(m Mode) {
	t.mu.Lock()
	t.mode = m
	t.mu.Unlock()
	t.poke()
}

// Active returns the number of running transfers.
func (t *Tracker) Active() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.active
}

func (t *Tracker) begin() {
	t.mu.Lock()
	t.active++
	t.mu.Unlock()
	t.poke()
}

func (t *Tracker) end() {
	t.mu.Lock()
	t.active--
	t.lastEnd = t.now()
	t.mu.Unlock()
	t.poke()
}

func (t *Tracker) poke() {
	select {
	case t.wake <- struct{}{}:
	default:
	}
}

func (t *Tracker) wantAwake() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	switch t.mode {
	case AlwaysWhileOnline:
		return true
	case Never:
		return false
	}
	return t.active > 0 || (!t.lastEnd.IsZero() && t.now().Sub(t.lastEnd) < Linger)
}

// Middleware counts each request it wraps as a transfer while it runs.
func (t *Tracker) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.begin()
		defer t.end()
		next.ServeHTTP(w, r)
	})
}

// Run applies the keep-awake request until ctx ends, then releases it.
func (t *Tracker) Run(ctx context.Context) {
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	defer t.keeper.Set(false)
	for {
		t.keeper.Set(t.wantAwake())
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		case <-t.wake:
		}
	}
}
