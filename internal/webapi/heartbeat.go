package webapi

import (
	"context"
	"log/slog"
	"sync"
	"time"
)

const (
	HeartbeatInterval = 60 * time.Second
	// FailureThreshold consecutive failures mark the web app unreachable.
	FailureThreshold = 3
	offlineTimeout   = 5 * time.Second
)

// Heartbeater tells the web app the agent is online and where to find it.
// It beats every interval and immediately when the tunnel URL changes, and
// reports offline when the tunnel goes down or the agent stops.
type Heartbeater struct {
	client   *Client
	agentKey string
	interval time.Duration
	logger   *slog.Logger
	// info supplies everything except the URL (version, disk space).
	info func() Heartbeat

	trigger chan struct{}

	mu       sync.Mutex
	url      string
	paused   bool
	failures int
	lastOK   time.Time
}

func NewHeartbeater(client *Client, agentKey string, info func() Heartbeat, logger *slog.Logger) *Heartbeater {
	return &Heartbeater{
		client:   client,
		agentKey: agentKey,
		interval: HeartbeatInterval,
		logger:   logger,
		info:     info,
		trigger:  make(chan struct{}, 1),
	}
}

// SetURL records the tunnel URL ("" when down) and beats right away.
func (h *Heartbeater) SetURL(u string) {
	h.mu.Lock()
	h.url = u
	h.mu.Unlock()
	h.kick()
}

// SetPaused stops advertising the agent without stopping it ("Pause
// sharing" in the tray).
func (h *Heartbeater) SetPaused(p bool) {
	h.mu.Lock()
	h.paused = p
	h.mu.Unlock()
	h.kick()
}

func (h *Heartbeater) kick() {
	select {
	case h.trigger <- struct{}{}:
	default:
	}
}

type Status struct {
	URL         string
	Paused      bool
	Failures    int
	Unreachable bool
	LastOK      time.Time
}

func (h *Heartbeater) Status() Status {
	h.mu.Lock()
	defer h.mu.Unlock()
	return Status{
		URL: h.url, Paused: h.paused, Failures: h.failures,
		Unreachable: h.failures >= FailureThreshold, LastOK: h.lastOK,
	}
}

// Run beats until ctx ends, then reports offline.
func (h *Heartbeater) Run(ctx context.Context) {
	ticker := time.NewTicker(h.interval)
	defer ticker.Stop()
	wasOnline := false
	for {
		select {
		case <-ctx.Done():
			if wasOnline {
				h.sendOffline()
			}
			return
		case <-ticker.C:
		case <-h.trigger:
		}

		h.mu.Lock()
		url, paused := h.url, h.paused
		h.mu.Unlock()

		if url == "" || paused {
			if wasOnline {
				h.sendOffline()
				wasOnline = false
			}
			continue
		}
		hb := h.info()
		hb.URL = url
		err := h.client.Heartbeat(ctx, h.agentKey, hb)
		h.record(err)
		if err == nil {
			wasOnline = true
		}
	}
}

func (h *Heartbeater) record(err error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if err == nil {
		h.failures = 0
		h.lastOK = time.Now()
		return
	}
	h.failures++
	h.logger.Warn("webapi: heartbeat failed", "error", err, "consecutive", h.failures)
}

// sendOffline uses its own context so it still runs during shutdown.
func (h *Heartbeater) sendOffline() {
	ctx, cancel := context.WithTimeout(context.Background(), offlineTimeout)
	defer cancel()
	if err := h.client.Offline(ctx, h.agentKey); err != nil {
		h.logger.Warn("webapi: offline call failed", "error", err)
	}
}
