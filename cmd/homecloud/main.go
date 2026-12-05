// Command homecloud is the HomeCloud agent: it serves the user's shared
// folders on 127.0.0.1 for the Cloudflare tunnel to reach.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	"github.com/akkiei/homecloud-agent/internal/config"
	"github.com/akkiei/homecloud-agent/internal/logging"
	"github.com/akkiei/homecloud-agent/internal/server"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

const shutdownGrace = 5 * time.Second

func main() {
	os.Exit(run())
}

func run() int {
	configPath := flag.String("config", "", "path to config.json (default: per-user config folder)")
	console := flag.Bool("console", false, "also write logs to stderr (development)")
	flag.Parse()

	dataDir, err := config.DataDir()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	logger, logCloser, err := logging.Setup(filepath.Join(dataDir, "logs"), *console)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer func() {
		if err := logCloser.Close(); err != nil {
			fmt.Fprintln(os.Stderr, "main: close log:", err)
		}
	}()

	path := *configPath
	if path == "" {
		if path, err = config.DefaultPath(); err != nil {
			logger.Error("main: locate config", "error", err)
			return 1
		}
	}
	cfg, err := config.Load(path)
	if errors.Is(err, config.ErrNotFound) {
		// The first-run setup wizard (M8) will handle this case.
		logger.Error("main: no config found; create one from config.example.json", "path", path)
		return 2
	}
	if err != nil {
		logger.Error("main: load config", "path", path, "error", err)
		return 1
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if err := serve(ctx, cfg, logger); err != nil {
		logger.Error("main: server stopped", "error", err)
		return 1
	}
	return 0
}

func serve(ctx context.Context, cfg config.Config, logger *slog.Logger) error {
	// Loopback only: the tunnel is the single way in from outside, and other
	// devices on the LAN cannot reach the agent.
	addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(cfg.Port))
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", addr, err)
	}

	srv := &http.Server{
		Handler: server.NewRouter(server.Options{
			Version:   version,
			StartedAt: time.Now(),
			Logger:    logger,
		}),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       2 * time.Minute,
		// No read or write timeout: uploads and downloads of large files can
		// legitimately take a long time.
	}

	errCh := make(chan error, 1)
	go func() { errCh <- srv.Serve(ln) }()
	logger.Info("main: agent started", "version", version, "addr", addr, "shares", len(cfg.Shares))

	select {
	case err := <-errCh:
		return err
	case <-ctx.Done():
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownGrace)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		return fmt.Errorf("shutdown: %w", err)
	}
	logger.Info("main: agent stopped")
	return nil
}
