// Package audit records who changed what: uploads, moves, deletes,
// restores and share changes, with the access token's id and the client IP.
// It is a separate file from agent.log so routine logs never push it out.
package audit

import (
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"

	"gopkg.in/natefinch/lumberjack.v2"
)

type Log struct {
	logger *slog.Logger
	closer io.Closer
}

// Open writes JSON lines to dir/audit.log, rotating at 10 MB and keeping 10
// files.
func Open(dir string) (*Log, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	f := &lumberjack.Logger{Filename: filepath.Join(dir, "audit.log"), MaxSize: 10, MaxBackups: 10}
	return &Log{logger: slog.New(slog.NewJSONHandler(f, nil)), closer: f}, nil
}

// Discard returns a log that records nothing, for tests.
func Discard() *Log {
	return &Log{logger: slog.New(slog.NewJSONHandler(io.Discard, nil)), closer: io.NopCloser(nil)}
}

func (l *Log) Close() error { return l.closer.Close() }

// Actor identifies who made a change.
type Actor struct {
	TokenID string
	IP      string
}

type ctxKey struct{}

// WithActor stores the actor on a request context; the auth middleware
// calls it once the token is verified.
func WithActor(ctx context.Context, a Actor) context.Context {
	return context.WithValue(ctx, ctxKey{}, a)
}

func ActorFrom(ctx context.Context) Actor {
	a, _ := ctx.Value(ctxKey{}).(Actor)
	return a
}

// ClientIP prefers Cloudflare's CF-Connecting-IP, which the tunnel sets to
// the real client address; every request through the tunnel arrives from
// loopback otherwise.
func ClientIP(r *http.Request) string {
	if ip := r.Header.Get("CF-Connecting-IP"); ip != "" {
		return ip
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// Record writes one event. attrs are extra key/value pairs such as paths.
func (l *Log) Record(ctx context.Context, action string, attrs ...any) {
	if l == nil {
		return
	}
	a := ActorFrom(ctx)
	l.logger.Info(action, append([]any{"token", a.TokenID, "ip", a.IP}, attrs...)...)
}
