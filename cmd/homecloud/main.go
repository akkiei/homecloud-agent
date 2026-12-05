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
	"github.com/akkiei/homecloud-agent/internal/files"
	"github.com/akkiei/homecloud-agent/internal/logging"
	"github.com/akkiei/homecloud-agent/internal/server"
	"github.com/akkiei/homecloud-agent/internal/shares"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

const (
	shutdownGrace      = 5 * time.Second
	trashPurgeInterval = 6 * time.Hour
)

func main() {
	os.Exit(run())
}

func run() int {
	configPath := flag.String("config", "", "path to config.json (default: per-user config folder)")
	console := flag.Bool("console", false, "also write logs to stderr (development)")
	devNoAuth := flag.Bool("dev-no-auth", false, "serve the file API without authentication (localhost development only, until M2)")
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

	registry := newRegistry(cfg, path, dataDir, logger)
	svc := files.New(registry, logger, files.Options{
		TrashRetention: time.Duration(cfg.TrashRetentionDays) * 24 * time.Hour,
	})

	var auth server.Authenticator
	if *devNoAuth {
		logger.Warn("main: file API running WITHOUT authentication (-dev-no-auth); use only on localhost")
		auth = server.InsecureNoAuth{}
	} else {
		logger.Info("main: file API disabled until authentication is configured (M2)")
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	go purgeTrash(ctx, svc, logger)

	if err := serve(ctx, cfg, svc, auth, logger); err != nil {
		logger.Error("main: server stopped", "error", err)
		return 1
	}
	return 0
}

// newRegistry builds the live share list. Share changes are saved back to
// the config file.
func newRegistry(cfg config.Config, path, dataDir string, logger *slog.Logger) *shares.Registry {
	blocked := []string{filepath.Dir(path), dataDir}
	if exe, err := os.Executable(); err == nil {
		blocked = append(blocked, filepath.Dir(exe))
	} else {
		logger.Warn("main: locate executable", "error", err)
	}
	persist := func(list []shares.Share) error {
		next := cfg
		next.Shares = list
		return config.Save(path, next)
	}
	reg := shares.NewRegistry(shares.DefaultPolicy(blocked...), cfg.Shares, persist)
	for id, reason := range reg.Rejected() {
		logger.Error("main: share not served because its folder is not allowed", "share", id, "reason", reason)
	}
	return reg
}

func purgeTrash(ctx context.Context, svc *files.Service, logger *slog.Logger) {
	ticker := time.NewTicker(trashPurgeInterval)
	defer ticker.Stop()
	for {
		if n := svc.PurgeExpired(); n > 0 {
			logger.Info("main: purged expired trash", "items", n)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func serve(ctx context.Context, cfg config.Config, svc *files.Service, auth server.Authenticator, logger *slog.Logger) error {
	// Loopback only: the tunnel is the single way in from outside, and other
	// devices on the LAN cannot reach the agent.
	addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(cfg.Port))
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", addr, err)
	}

	srv := &http.Server{
		Handler: server.NewRouter(server.Options{
			Version:       version,
			StartedAt:     time.Now(),
			Logger:        logger,
			AllowedHosts:  []string{addr, net.JoinHostPort("localhost", strconv.Itoa(cfg.Port))},
			AllowedOrigin: cfg.WebBaseURL,
			Files:         svc,
			Auth:          auth,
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
