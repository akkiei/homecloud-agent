package tunnel

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"
)

// TestMain lets the test binary act as a fake cloudflared: when
// FAKE_CLOUDFLARED is set it prints the given lines to stderr and exits.
func TestMain(m *testing.M) {
	if script := os.Getenv("FAKE_CLOUDFLARED"); script != "" {
		for _, line := range strings.Split(script, "|") {
			if d, ok := strings.CutPrefix(line, "sleep:"); ok {
				dur, _ := time.ParseDuration(d)
				time.Sleep(dur)
				continue
			}
			fmt.Fprintln(os.Stderr, line)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

type recorder struct {
	mu   sync.Mutex
	urls []string
	ch   chan string
}

func newRecorder() *recorder { return &recorder{ch: make(chan string, 32)} }

func (r *recorder) on(u string) {
	r.mu.Lock()
	r.urls = append(r.urls, u)
	r.mu.Unlock()
	r.ch <- u
}

func (r *recorder) next(t *testing.T) string {
	t.Helper()
	select {
	case u := <-r.ch:
		return u
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for URL callback")
		return ""
	}
}

func fakeManager(script string, opts Options) *Manager {
	opts.Binary = os.Args[0]
	if opts.Logger == nil {
		opts.Logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	m := New(opts)
	m.environ = func() []string { return append(os.Environ(), "FAKE_CLOUDFLARED="+script) }
	return m
}

func run(t *testing.T, m *Manager) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { m.Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
}

func TestQuickTunnelReportsURLThenDown(t *testing.T) {
	rec := newRecorder()
	m := fakeManager("INF Requesting new quick Tunnel|INF |  https://bright-fox-12.trycloudflare.com  ||sleep:200ms",
		Options{LocalURL: "http://127.0.0.1:8787", OnURL: rec.on})
	run(t, m)

	if got := rec.next(t); got != "https://bright-fox-12.trycloudflare.com" {
		t.Fatalf("first URL = %q", got)
	}
	if got := rec.next(t); got != "" {
		t.Fatalf("after exit URL = %q, want empty", got)
	}
}

func TestNamedTunnelKeepsTokenOffTheCommandLine(t *testing.T) {
	rec := newRecorder()
	m := fakeManager("INF Registered tunnel connection connIndex=0|sleep:200ms",
		Options{Token: "secret-token", Hostname: "files.example.com", OnURL: rec.on})
	var gotArgs []string
	m.newCmd = func(ctx context.Context, name string, args ...string) *exec.Cmd {
		gotArgs = args
		cmd := exec.CommandContext(ctx, name, args...)
		return cmd
	}
	run(t, m)

	if got := rec.next(t); got != "https://files.example.com" {
		t.Fatalf("URL = %q", got)
	}
	if joined := strings.Join(gotArgs, " "); strings.Contains(joined, "secret-token") || !strings.HasSuffix(joined, "run") {
		t.Fatalf("args = %q; token must not be on the command line", joined)
	}
}

func TestArgsForQuickMode(t *testing.T) {
	m := New(Options{LocalURL: "http://127.0.0.1:8787"})
	if got := strings.Join(m.args(), " "); got != "tunnel --no-autoupdate --url http://127.0.0.1:8787" {
		t.Fatalf("args = %q", got)
	}
}

func TestRestartsAfterExit(t *testing.T) {
	rec := newRecorder()
	run(t, fakeManager("https://one-two.trycloudflare.com", Options{OnURL: rec.on}))

	// up, down, (1 s backoff), up again
	for i, want := range []string{"https://one-two.trycloudflare.com", "", "https://one-two.trycloudflare.com"} {
		if got := rec.next(t); got != want {
			t.Fatalf("callback %d = %q, want %q", i, got, want)
		}
	}
}
