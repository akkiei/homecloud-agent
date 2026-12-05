// Package tunnel runs cloudflared and reports the agent's public URL.
package tunnel

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"sync"
	"time"
)

var quickURLPattern = regexp.MustCompile(`https://[a-z0-9-]+\.trycloudflare\.com`)

// namedReadyPattern matches cloudflared's log line once a named tunnel has
// a live connection to Cloudflare's edge.
var namedReadyPattern = regexp.MustCompile(`(?i)registered tunnel connection`)

const (
	minBackoff = time.Second
	maxBackoff = 60 * time.Second
	// stableRun resets the backoff: a process that stayed up this long was
	// healthy, so the next failure starts over at minBackoff.
	stableRun = time.Minute
)

type Options struct {
	Binary   string // path to cloudflared
	LocalURL string // http://127.0.0.1:<port>
	// Token switches to named-tunnel mode; Hostname is then its fixed
	// public host, such as files.example.com.
	Token    string
	Hostname string
	Logger   *slog.Logger
	// OnURL is called with the public URL when the tunnel comes up and with
	// "" when it goes down.
	OnURL func(url string)
}

type Manager struct {
	opts    Options
	newCmd  func(ctx context.Context, name string, args ...string) *exec.Cmd
	environ func() []string

	mu  sync.Mutex
	url string
}

func New(opts Options) *Manager {
	return &Manager{opts: opts, newCmd: exec.CommandContext, environ: os.Environ}
}

// URL returns the current public URL, or "" while the tunnel is down.
func (m *Manager) URL() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.url
}

func (m *Manager) setURL(u string) {
	m.mu.Lock()
	changed := m.url != u
	m.url = u
	m.mu.Unlock()
	if changed && m.opts.OnURL != nil {
		m.opts.OnURL(u)
	}
}

// Run keeps cloudflared running until ctx ends, restarting it with
// exponential backoff (1 s up to 60 s) whenever it exits.
func (m *Manager) Run(ctx context.Context) {
	backoff := minBackoff
	for {
		started := time.Now()
		err := m.runOnce(ctx)
		m.setURL("")
		if ctx.Err() != nil {
			return
		}
		if time.Since(started) >= stableRun {
			backoff = minBackoff
		}
		m.opts.Logger.Warn("tunnel: cloudflared exited; restarting", "error", err, "in", backoff)
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, maxBackoff)
	}
}

func (m *Manager) args() []string {
	if m.opts.Token != "" {
		return []string{"tunnel", "--no-autoupdate", "run"}
	}
	return []string{"tunnel", "--no-autoupdate", "--url", m.opts.LocalURL}
}

func (m *Manager) runOnce(ctx context.Context) error {
	cmd := m.newCmd(ctx, m.opts.Binary, m.args()...)
	cmd.Env = m.environ()
	if m.opts.Token != "" {
		// Passed through the environment so the token does not show up in
		// the process list.
		cmd.Env = append(cmd.Env, "TUNNEL_TOKEN="+m.opts.Token)
	}
	configureCmd(cmd)
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return fmt.Errorf("tunnel: stderr pipe: %w", err)
	}
	cmd.Stdout = io.Discard
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("tunnel: start cloudflared: %w", err)
	}
	if err := bindToAgent(cmd); err != nil {
		m.opts.Logger.Warn("tunnel: cloudflared may outlive the agent", "error", err)
	}

	m.watch(stderr)
	err = cmd.Wait()
	if errors.Is(ctx.Err(), context.Canceled) {
		return nil
	}
	return err
}

// watch reads cloudflared's log until it closes and publishes the URL.
func (m *Manager) watch(r io.Reader) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64*1024), 1024*1024)
	for sc.Scan() {
		line := sc.Text()
		switch {
		case m.opts.Token == "":
			if u := quickURLPattern.FindString(line); u != "" {
				m.opts.Logger.Info("tunnel: quick tunnel ready", "url", u)
				m.setURL(u)
			}
		case namedReadyPattern.MatchString(line):
			u := "https://" + strings.TrimSuffix(m.opts.Hostname, "/")
			if m.URL() != u {
				m.opts.Logger.Info("tunnel: named tunnel ready", "url", u)
			}
			m.setURL(u)
		}
	}
	if err := sc.Err(); err != nil {
		m.opts.Logger.Warn("tunnel: read cloudflared log", "error", err)
	}
}
