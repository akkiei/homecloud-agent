package main

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/akkiei/homecloud-agent/internal/audit"
	"github.com/akkiei/homecloud-agent/internal/auth"
	"github.com/akkiei/homecloud-agent/internal/config"
	"github.com/akkiei/homecloud-agent/internal/files"
	"github.com/akkiei/homecloud-agent/internal/secrets"
	"github.com/akkiei/homecloud-agent/internal/server"
	"github.com/akkiei/homecloud-agent/internal/shares"
	"github.com/akkiei/homecloud-agent/internal/thumbs"
	"github.com/akkiei/homecloud-agent/internal/tunnel"
	"github.com/akkiei/homecloud-agent/internal/upload"
	"github.com/akkiei/homecloud-agent/internal/webapi"
)

const (
	shutdownGrace      = 5 * time.Second
	trashPurgeInterval = 6 * time.Hour
	thumbCacheBytes    = 2 << 30
)

// agentEnv is what stays the same across agent restarts.
type agentEnv struct {
	store       *config.Store
	secretsPath string
	dataDir     string
	flags       flags
	logger      *slog.Logger
	setup       http.Handler
	transfers   func(http.Handler) http.Handler
	audit       *audit.Log
	paused      bool
}

// agent holds the running parts of HomeCloud. It is rebuilt after pairing.
type agent struct {
	cfg       config.Config
	env       agentEnv
	logger    *slog.Logger
	startedAt time.Time
	addr      string
	paired    bool

	registry *shares.Registry
	files    *files.Service
	uploads  *upload.Manager
	thumbs   *thumbs.Service
	hosts    *server.HostList
	authn    server.Authenticator
	tunnel   *tunnel.Manager     // nil when not paired, no binary, -dev-no-auth or -local-only
	beat     *webapi.Heartbeater // nil when the agent is not advertised
	// localURL is advertised instead of a tunnel URL with -local-only.
	localURL string
}

func newAgent(env agentEnv) (*agent, error) {
	cfg, f, logger, dataDir := env.store.Get(), env.flags, env.logger, env.dataDir
	sec, err := loadSecrets(env.secretsPath, logger)
	if err != nil {
		return nil, fmt.Errorf("load secrets: %w", err)
	}

	a := &agent{
		cfg:       cfg,
		env:       env,
		logger:    logger,
		startedAt: time.Now(),
		addr:      net.JoinHostPort("127.0.0.1", strconv.Itoa(cfg.Port)),
	}
	a.hosts = server.NewHostList(a.addr, net.JoinHostPort("localhost", strconv.Itoa(cfg.Port)))
	a.registry = newRegistry(env.store, dataDir, logger)
	a.files = files.New(a.registry, logger, files.Options{
		TrashRetention: time.Duration(cfg.TrashRetentionDays) * 24 * time.Hour,
	})
	ffmpeg, err := findTool(f.ffmpeg, "ffmpeg")
	if err != nil {
		logger.Warn("main: ffmpeg not found; HEIC photos will show an icon", "error", err)
		ffmpeg = ""
	}
	if a.thumbs, err = thumbs.New(thumbs.Options{
		CacheDir: filepath.Join(dataDir, "thumbs"),
		MaxBytes: thumbCacheBytes,
		FFmpeg:   ffmpeg,
		Logger:   logger,
	}); err != nil {
		return nil, err
	}
	a.uploads = upload.New(a.files, files.UploadLimits{
		MaxBytes:     int64(cfg.MaxUploadGB) << 30,
		MinFreeBytes: uint64(cfg.MinFreeSpaceGB) << 30,
	}, logger, env.audit)
	if a.authn, err = newAuthenticator(cfg, sec, f.devNoAuth, logger); err != nil {
		return nil, fmt.Errorf("set up authentication: %w", err)
	}

	paired := sec.AgentKey != "" && sec.WebPublicKey != "" && cfg.WebBaseURL != ""
	a.paired = paired
	switch {
	case f.devNoAuth:
		// Never expose an agent without token checks to the internet.
		logger.Warn("main: tunnel not started because -dev-no-auth is set")
	case !paired:
		logger.Info("main: not paired; tunnel not started")
	case f.localOnly:
		logger.Warn("main: -local-only: no tunnel; advertising the loopback address to the site")
		a.beat = webapi.NewHeartbeater(webapi.NewClient(cfg.WebBaseURL), sec.AgentKey, a.heartbeatInfo, logger)
		a.localURL = "http://" + a.addr
	default:
		bin, err := findTool(f.cloudflared, "cloudflared")
		if err != nil {
			logger.Error("main: cloudflared not found; the agent is reachable only on this computer", "error", err)
			break
		}
		a.beat = webapi.NewHeartbeater(webapi.NewClient(cfg.WebBaseURL), sec.AgentKey, a.heartbeatInfo, logger)
		a.tunnel = tunnel.New(tunnel.Options{
			Binary:   bin,
			LocalURL: "http://" + a.addr,
			Token:    tunnelToken(cfg, sec),
			Hostname: cfg.Tunnel.Hostname,
			Logger:   logger,
			OnURL:    a.onTunnelURL,
		})
	}
	if a.beat != nil && env.paused {
		a.beat.SetPaused(true)
	}
	return a, nil
}

// publicURL is where the site reaches this agent, or "" while unreachable.
func (a *agent) publicURL() string {
	switch {
	case a.tunnel != nil:
		return a.tunnel.URL()
	case a.beat != nil:
		return a.localURL
	}
	return ""
}

func tunnelToken(cfg config.Config, sec secrets.Secrets) string {
	if cfg.Tunnel.Mode == config.TunnelNamed {
		return sec.TunnelToken
	}
	return ""
}

func (a *agent) onTunnelURL(u string) {
	host := ""
	if parsed, err := url.Parse(u); err == nil {
		host = parsed.Host
	}
	a.hosts.SetDynamic(host)
	a.beat.SetURL(u)
}

func (a *agent) heartbeatInfo() webapi.Heartbeat {
	free, total := a.files.StorageTotals()
	return webapi.Heartbeat{Version: version, FreeBytes: free, TotalBytes: total, StartedAt: a.startedAt.UTC()}
}

// run serves until ctx ends, then reports offline and shuts down. ready is
// called once the listener is open.
func (a *agent) run(ctx context.Context, ready func()) error {
	ln, err := net.Listen("tcp", a.addr)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", a.addr, err)
	}
	ready()
	srv := &http.Server{
		Handler: server.NewRouter(server.Options{
			Version:       version,
			StartedAt:     a.startedAt,
			Logger:        a.logger,
			Hosts:         a.hosts,
			AllowedOrigin: a.cfg.WebBaseURL,
			Files:         a.files,
			Auth:          a.authn,
			Uploads:       a.uploads,
			Thumbs:        a.thumbs,
			Setup:         a.env.setup,
			Transfers:     a.env.transfers,
			Audit:         a.env.audit,
		}),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       2 * time.Minute,
		// No read or write timeout: uploads and downloads of large files can
		// legitimately take a long time.
	}

	errCh := make(chan error, 1)
	go func() { errCh <- srv.Serve(ln) }()
	a.logger.Info("main: agent started", "version", version, "addr", a.addr, "shares", len(a.cfg.Shares))

	var wg sync.WaitGroup
	bg, cancelBG := context.WithCancel(ctx)
	start := func(fn func(context.Context)) {
		wg.Add(1)
		go func() { defer wg.Done(); fn(bg) }()
	}
	start(func(c context.Context) { purgeTrash(c, a.files, a.logger) })
	start(func(c context.Context) { cleanUploads(c, a.uploads, a.logger) })
	start(func(c context.Context) { every(c, time.Hour, a.thumbs.Prune) })
	if a.beat != nil {
		start(a.beat.Run)
	}
	if a.tunnel != nil {
		start(a.tunnel.Run)
	} else if a.localURL != "" {
		a.beat.SetURL(a.localURL)
	}

	var serveErr error
	select {
	case serveErr = <-errCh:
	case <-ctx.Done():
	}

	// Stop advertising first (the heartbeater sends offline on exit), then
	// let in-flight requests finish.
	cancelBG()
	wg.Wait()
	shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownGrace)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		return errors.Join(serveErr, fmt.Errorf("shutdown: %w", err))
	}
	a.logger.Info("main: agent stopped")
	if errors.Is(serveErr, http.ErrServerClosed) {
		return nil
	}
	return serveErr
}

// findTool prefers an explicit path, then bin\<name>.exe next to the agent
// (where the installer puts it), then PATH.
func findTool(explicit, name string) (string, error) {
	if explicit != "" {
		return explicit, nil
	}
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	if exe, err := os.Executable(); err == nil {
		candidate := filepath.Join(filepath.Dir(exe), "bin", name)
		if _, err := os.Stat(candidate); err == nil {
			return candidate, nil
		}
	}
	return exec.LookPath(name)
}

// newRegistry builds the live share list. Share changes are saved back to
// the config file through the store.
func newRegistry(store *config.Store, dataDir string, logger *slog.Logger) *shares.Registry {
	cfg := store.Get()
	blocked := []string{filepath.Dir(store.Path()), dataDir}
	if exe, err := os.Executable(); err == nil {
		blocked = append(blocked, filepath.Dir(exe))
	} else {
		logger.Warn("main: locate executable", "error", err)
	}
	persist := func(list []shares.Share) error {
		return store.Update(func(c *config.Config) { c.Shares = list })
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
	if err := ensureSigningKey(&sec); err != nil {
		return secrets.Secrets{}, err
	}
	if err := secrets.Save(path, sec); err != nil {
		return secrets.Secrets{}, err
	}
	logger.Info("main: created URL signing key", "path", path)
	return sec, nil
}

func ensureSigningKey(sec *secrets.Secrets) error {
	if sec.URLSigningKey != "" {
		return nil
	}
	key, err := auth.NewSigningKey()
	if err != nil {
		return err
	}
	sec.URLSigningKey = base64.RawURLEncoding.EncodeToString(key)
	return nil
}

// newAuthenticator returns nil, which leaves the file API unmounted, until
// the agent is paired with the web app.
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

// every runs fn now and then at each interval until ctx ends.
func every(ctx context.Context, interval time.Duration, fn func()) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		fn()
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func cleanUploads(ctx context.Context, m *upload.Manager, logger *slog.Logger) {
	ticker := time.NewTicker(time.Hour)
	defer ticker.Stop()
	for {
		if n := m.CleanStale(upload.StaleAfter); n > 0 {
			logger.Info("main: removed unfinished uploads", "count", n)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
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
