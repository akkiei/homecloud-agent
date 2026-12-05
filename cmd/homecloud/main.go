// Command homecloud is the HomeCloud agent: it serves the user's shared
// folders on 127.0.0.1 for the Cloudflare tunnel to reach.
package main

import (
	"context"
	"encoding/base64"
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
	"strings"
	"syscall"
	"time"

	"github.com/akkiei/homecloud-agent/internal/auth"
	"github.com/akkiei/homecloud-agent/internal/config"
	"github.com/akkiei/homecloud-agent/internal/files"
	"github.com/akkiei/homecloud-agent/internal/logging"
	"github.com/akkiei/homecloud-agent/internal/secrets"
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
	devNoAuth := flag.Bool("dev-no-auth", false, "skip access-token checks on the file API (localhost development only)")
	importKey := flag.String("import-web-public-key", "", "save the web app's Ed25519 public key (base64url) and exit; replaced by pairing in M4")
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

	secretsPath := secrets.DefaultPath(path)
	if *importKey != "" {
		if err := importWebPublicKey(secretsPath, *importKey); err != nil {
			logger.Error("main: import web public key", "error", err)
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		logger.Info("main: web public key saved", "path", secretsPath)
		fmt.Println("Web public key saved to", secretsPath)
		return 0
	}

	sec, err := loadSecrets(secretsPath, logger)
	if err != nil {
		logger.Error("main: load secrets", "path", secretsPath, "error", err)
		return 1
	}

	registry := newRegistry(cfg, path, dataDir, logger)
	svc := files.New(registry, logger, files.Options{
		TrashRetention: time.Duration(cfg.TrashRetentionDays) * 24 * time.Hour,
	})

	authn, err := newAuthenticator(cfg, sec, *devNoAuth, logger)
	if err != nil {
		logger.Error("main: set up authentication", "error", err)
		return 1
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	go purgeTrash(ctx, svc, logger)

	if err := serve(ctx, cfg, svc, authn, logger); err != nil {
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

// loadSecrets reads the secrets file and makes sure it holds a URL signing
// key, creating the file on first run.
func loadSecrets(path string, logger *slog.Logger) (secrets.Secrets, error) {
	sec, err := secrets.Load(path)
	if err != nil && !errors.Is(err, secrets.ErrNotFound) {
		return secrets.Secrets{}, err
	}
	if !secrets.Encrypted {
		logger.Warn("main: secrets are not encrypted on this OS (development only)", "path", path)
	}
	if sec.URLSigningKey != "" {
		return sec, nil
	}
	key, err := auth.NewSigningKey()
	if err != nil {
		return secrets.Secrets{}, err
	}
	sec.URLSigningKey = base64.RawURLEncoding.EncodeToString(key)
	if err := secrets.Save(path, sec); err != nil {
		return secrets.Secrets{}, err
	}
	logger.Info("main: created URL signing key", "path", path)
	return sec, nil
}

func importWebPublicKey(path, encoded string) error {
	if _, err := auth.ParsePublicKey(encoded); err != nil {
		return err
	}
	sec, err := secrets.Load(path)
	if err != nil && !errors.Is(err, secrets.ErrNotFound) {
		return err
	}
	sec.WebPublicKey = encoded
	return secrets.Save(path, sec)
}

// newAuthenticator returns nil, which leaves the file API unmounted, until
// the agent knows the web app's public key and origin.
func newAuthenticator(cfg config.Config, sec secrets.Secrets, devNoAuth bool, logger *slog.Logger) (server.Authenticator, error) {
	key, err := sec.SigningKey()
	if err != nil {
		return nil, err
	}
	signer, err := auth.NewURLSigner(key)
	if err != nil {
		return nil, err
	}
	if devNoAuth {
		logger.Warn("main: access-token checks are OFF (-dev-no-auth); use only on localhost")
		return auth.NewWithoutTokens(signer, logger), nil
	}
	if sec.WebPublicKey == "" || cfg.WebBaseURL == "" {
		logger.Info("main: file API disabled until the agent is paired with the web app")
		return nil, nil
	}
	pub, err := auth.ParsePublicKey(sec.WebPublicKey)
	if err != nil {
		return nil, err
	}
	verifier := auth.NewTokenVerifier(pub, strings.TrimSuffix(cfg.WebBaseURL, "/"))
	return auth.New(verifier, signer, logger), nil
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
