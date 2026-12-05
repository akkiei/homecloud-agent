package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/akkiei/homecloud-agent/internal/audit"
	"github.com/akkiei/homecloud-agent/internal/config"
	"github.com/akkiei/homecloud-agent/internal/desktop"
	"github.com/akkiei/homecloud-agent/internal/power"
	"github.com/akkiei/homecloud-agent/internal/setup"
	"github.com/akkiei/homecloud-agent/internal/shares"
	"github.com/akkiei/homecloud-agent/internal/tray"
	"github.com/akkiei/homecloud-agent/internal/webapi"
)

const (
	restartDelay       = 5 * time.Second
	publicCheckEvery   = 15 * time.Second
	publicCheckTimeout = 8 * time.Second
)

// app outlives agent restarts: it owns the tray, the setup page and the
// keep-awake tracker, and rebuilds the agent after pairing.
type app struct {
	store       *config.Store
	secretsPath string
	dataDir     string
	flags       flags
	logger      *slog.Logger
	port        string

	setup   *setup.Handler
	tracker *power.Tracker
	audit   *audit.Log
	quit    context.CancelFunc
	restart chan struct{}
	ready   chan struct{} // closed once the first agent is serving
	paused  atomic.Bool
	asleep  atomic.Bool

	mu  sync.Mutex
	cur *agent

	healthMu  sync.Mutex
	healthURL string
	healthAt  time.Time
	healthy   *bool
}

func newApp(store *config.Store, secretsPath, dataDir string, f flags, logger *slog.Logger, auditLog *audit.Log, quit context.CancelFunc) *app {
	cfg := store.Get()
	a := &app{
		store:       store,
		secretsPath: secretsPath,
		dataDir:     dataDir,
		flags:       f,
		logger:      logger,
		port:        strconv.Itoa(cfg.Port),
		tracker:     power.NewTracker(power.Mode(cfg.KeepAwake)),
		audit:       auditLog,
		quit:        quit,
		restart:     make(chan struct{}, 1),
		ready:       make(chan struct{}),
	}
	a.setup = setup.New(a, a.port, logger)
	return a
}

func (a *app) current() *agent {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.cur
}

// loop runs the agent, rebuilding it when pairing asks for a restart, until
// ctx ends.
func (a *app) loop(ctx context.Context) {
	go a.tracker.Run(ctx)
	stopWatch, err := power.WatchSuspend(a.onSuspend)
	if err != nil {
		a.logger.Warn("main: sleep/resume events unavailable", "error", err)
	}
	defer stopWatch()

	readyOnce := sync.OnceFunc(func() { close(a.ready) })
	for ctx.Err() == nil {
		ag, err := newAgent(agentEnv{
			store:       a.store,
			secretsPath: a.secretsPath,
			dataDir:     a.dataDir,
			flags:       a.flags,
			logger:      a.logger,
			setup:       a.setup,
			transfers:   a.tracker.Middleware,
			audit:       a.audit,
			paused:      a.paused.Load() || a.asleep.Load(),
		})
		if err != nil {
			a.logger.Error("main: start agent", "error", err)
			sleepCtx(ctx, restartDelay)
			continue
		}
		a.mu.Lock()
		a.cur = ag
		a.mu.Unlock()

		runCtx, stop := context.WithCancel(ctx)
		go func() {
			select {
			case <-a.restart:
				a.logger.Info("main: restarting agent with new settings")
				stop()
			case <-runCtx.Done():
			}
		}()
		err = ag.run(runCtx, readyOnce)
		stop()
		if err != nil {
			a.logger.Error("main: agent stopped with error", "error", err)
			sleepCtx(ctx, restartDelay)
		}
	}
}

func sleepCtx(ctx context.Context, d time.Duration) {
	select {
	case <-ctx.Done():
	case <-time.After(d):
	}
}

// onSuspend reports offline before the laptop sleeps and online after it
// wakes. cloudflared reconnects on its own, or the tunnel manager restarts it.
func (a *app) onSuspend(suspend bool) {
	a.asleep.Store(suspend)
	a.logger.Info("main: power event", "suspend", suspend)
	if ag := a.current(); ag != nil && ag.beat != nil {
		ag.beat.SetPaused(suspend || a.paused.Load())
	}
}

func (a *app) requestRestart() {
	select {
	case a.restart <- struct{}{}:
	default:
	}
}

// --- setup.Backend ---

func (a *app) State(ctx context.Context) setup.State {
	cfg := a.store.Get()
	ag := a.current()
	st := setup.State{
		Version:       version,
		SiteURL:       cfg.WebBaseURL,
		Paused:        a.paused.Load(),
		Shares:        []setup.ShareState{},
		Options:       setup.Options{StartWithWindows: desktop.AutostartEnabled(), KeepAwake: string(cfg.KeepAwake)},
		DefaultFolder: defaultFolder(),
		IsWindows:     runtime.GOOS == "windows",
	}
	if ag == nil {
		return st
	}
	st.Paired = ag.paired
	st.TunnelURL = ag.publicURL()
	if ag.beat != nil {
		hs := ag.beat.Status()
		st.HeartbeatOK = hs.URL != "" && hs.Failures == 0 && !hs.LastOK.IsZero()
	}
	st.PublicHealthy = a.publicHealth(ctx, st.TunnelURL)

	rejected := ag.registry.Rejected()
	for _, sh := range ag.registry.All() {
		s := setup.ShareState{ID: sh.ID, Name: sh.Name, Path: sh.Path, ReadOnly: sh.ReadOnly}
		if reason := rejected[sh.ID]; reason != nil {
			s.Rejected = describeShareError(reason)
		} else if info, err := os.Stat(sh.Path); err == nil && info.IsDir() {
			s.Available = true
		}
		st.Shares = append(st.Shares, s)
	}
	return st
}

// publicHealth calls the agent's own health route through its public URL,
// which proves the tunnel works from the internet. Results are cached.
func (a *app) publicHealth(ctx context.Context, publicURL string) *bool {
	if publicURL == "" {
		return nil
	}
	a.healthMu.Lock()
	defer a.healthMu.Unlock()
	if a.healthURL == publicURL && time.Since(a.healthAt) < publicCheckEvery {
		return a.healthy
	}
	ctx, cancel := context.WithTimeout(ctx, publicCheckTimeout)
	defer cancel()
	ok := false
	if req, err := http.NewRequestWithContext(ctx, http.MethodGet, publicURL+"/api/v1/health", nil); err == nil {
		if res, err := http.DefaultClient.Do(req); err == nil {
			ok = res.StatusCode == http.StatusOK
			res.Body.Close()
		}
	}
	a.healthURL, a.healthAt, a.healthy = publicURL, time.Now(), &ok
	return a.healthy
}

func describeShareError(err error) string {
	switch {
	case errors.Is(err, shares.ErrBlocked):
		return "it is a system or app folder, or contains one"
	case errors.Is(err, shares.ErrDriveRoot):
		return "a whole drive can't be shared"
	case errors.Is(err, shares.ErrNetworkPath):
		return "network folders can't be shared"
	case errors.Is(err, shares.ErrOverlap):
		return "it overlaps another shared folder"
	}
	return "the folder is not allowed"
}

func (a *app) registry() (*shares.Registry, error) {
	ag := a.current()
	if ag == nil {
		return nil, errors.New("agent is starting")
	}
	return ag.registry, nil
}

func (a *app) AddShare(name, path string, readOnly bool) (shares.Share, error) {
	reg, err := a.registry()
	if err != nil {
		return shares.Share{}, err
	}
	// The suggested default folder may not exist yet; create it on request.
	if path == defaultFolder() {
		if err := os.MkdirAll(path, 0o755); err != nil {
			return shares.Share{}, fmt.Errorf("create default folder: %w", err)
		}
	}
	sh, err := reg.Add(name, path, readOnly)
	if err == nil {
		a.audit.Record(localActor(), "share_add", "id", sh.ID, "path", sh.Path, "readOnly", sh.ReadOnly)
	}
	return sh, err
}

// localActor marks changes made on the laptop itself, from the setup page.
func localActor() context.Context {
	return audit.WithActor(context.Background(), audit.Actor{TokenID: "setup-page", IP: "127.0.0.1"})
}

func (a *app) UpdateShare(id, name string, readOnly bool) (shares.Share, error) {
	reg, err := a.registry()
	if err != nil {
		return shares.Share{}, err
	}
	sh, err := reg.Update(id, name, readOnly)
	if err == nil {
		a.audit.Record(localActor(), "share_update", "id", id, "name", sh.Name, "readOnly", sh.ReadOnly)
	}
	return sh, err
}

func (a *app) RemoveShare(id string) error {
	reg, err := a.registry()
	if err != nil {
		return err
	}
	if err := reg.Remove(id); err != nil {
		return err
	}
	a.audit.Record(localActor(), "share_remove", "id", id)
	return nil
}

func (a *app) Pair(ctx context.Context, siteURL, code string) error {
	err := pairAgent(ctx, a.store, a.secretsPath, siteURL, code)
	switch {
	case errors.Is(err, webapi.ErrBadPairCode):
		return setup.ErrPairCode
	case errors.Is(err, errSiteURL):
		return setup.ErrSiteURL
	case err != nil:
		return err
	}
	a.logger.Info("main: paired from the setup page", "site", siteURL)
	a.audit.Record(localActor(), "paired", "site", siteURL)
	a.requestRestart()
	return nil
}

func (a *app) SetOptions(o setup.Options) error {
	if runtime.GOOS == "windows" && o.StartWithWindows != desktop.AutostartEnabled() {
		if err := desktop.SetAutostart(o.StartWithWindows); err != nil {
			return err
		}
	}
	mode := config.KeepAwake(o.KeepAwake)
	if err := a.store.Update(func(c *config.Config) { c.KeepAwake = mode }); err != nil {
		return err
	}
	a.tracker.SetMode(power.Mode(mode))
	return nil
}

func (a *app) BrowseFolder(ctx context.Context) (string, error) {
	p, err := desktop.BrowseFolder(ctx)
	if errors.Is(err, desktop.ErrUnsupported) {
		return "", setup.ErrUnsupported
	}
	return p, err
}

func (a *app) OpenPowerSettings() error {
	err := desktop.OpenPowerSettings()
	if errors.Is(err, desktop.ErrUnsupported) {
		return setup.ErrUnsupported
	}
	return err
}

// --- tray.App ---

func (a *app) Status() tray.Status {
	ag := a.current()
	paused := a.paused.Load()
	switch {
	case ag == nil:
		return tray.Status{Text: "Starting…"}
	case !ag.paired:
		return tray.Status{Text: "Not paired · choose Manage shared folders"}
	case paused:
		return tray.Status{Text: "Paused", Paused: true}
	case ag.beat == nil:
		return tray.Status{Text: "Not reachable from outside (see logs)"}
	}
	hs := ag.beat.Status()
	switch {
	case hs.URL == "":
		return tray.Status{Text: "Reconnecting…"}
	case hs.Unreachable:
		return tray.Status{Text: "Can't reach HomeCloud web"}
	}
	if n := a.tracker.Active(); n > 0 {
		return tray.Status{Text: fmt.Sprintf("Online · %d transfer%s", n, plural(n)), Online: true}
	}
	return tray.Status{Text: "Online", Online: true}
}

func plural(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}

func (a *app) Shares() []tray.ShareLink {
	ag := a.current()
	if ag == nil {
		return nil
	}
	var out []tray.ShareLink
	for _, sh := range ag.registry.List() {
		out = append(out, tray.ShareLink{Name: sh.Name, Path: sh.Path})
	}
	return out
}

func (a *app) OpenSite() {
	site := a.store.Get().WebBaseURL
	if site == "" {
		a.ManageShares()
		return
	}
	a.open(desktop.OpenURL(site))
}

func (a *app) ManageShares() { a.open(desktop.OpenURL(a.setup.PageURL(a.port))) }

func (a *app) OpenFolder(path string) { a.open(desktop.OpenFolder(path)) }

func (a *app) OpenLogs() { a.open(desktop.OpenFolder(filepath.Join(a.dataDir, "logs"))) }

func (a *app) open(err error) {
	if err != nil {
		a.logger.Warn("main: open failed", "error", err)
	}
}

func (a *app) SetPaused(p bool) {
	a.paused.Store(p)
	if ag := a.current(); ag != nil && ag.beat != nil {
		ag.beat.SetPaused(p || a.asleep.Load())
	}
}

func (a *app) Autostart() bool { return desktop.AutostartEnabled() }

func (a *app) SetAutostart(on bool) {
	if err := desktop.SetAutostart(on); err != nil {
		a.logger.Warn("main: change start with Windows", "error", err)
	}
}

func (a *app) KeepAwakeAlways() bool {
	return a.store.Get().KeepAwake == config.KeepAwakeWhileOnline
}

func (a *app) SetKeepAwakeAlways(on bool) {
	mode := config.KeepAwakeDuringTransfers
	if on {
		mode = config.KeepAwakeWhileOnline
	}
	if err := a.store.Update(func(c *config.Config) { c.KeepAwake = mode }); err != nil {
		a.logger.Warn("main: save keep-awake setting", "error", err)
		return
	}
	a.tracker.SetMode(power.Mode(mode))
}

func (a *app) Quit() { a.quit() }

// defaultFolder is the plan's suggestion for a first shared folder:
// D:\HomeCloud when a D: drive exists, otherwise HomeCloud in the profile.
func defaultFolder() string {
	if runtime.GOOS == "windows" {
		if info, err := os.Stat(`D:\`); err == nil && info.IsDir() {
			return `D:\HomeCloud`
		}
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, "HomeCloud")
}

// needsSetup reports whether the setup page should open on start: the agent
// is not paired yet or shares nothing.
func needsSetup(cfg config.Config) bool {
	return cfg.WebBaseURL == "" || len(cfg.Shares) == 0
}
