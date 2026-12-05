// Command homecloud is the HomeCloud agent: it serves the user's shared
// folders on 127.0.0.1 and reaches the internet only through the
// Cloudflare tunnel it starts itself.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/akkiei/homecloud-agent/internal/audit"
	"github.com/akkiei/homecloud-agent/internal/config"
	"github.com/akkiei/homecloud-agent/internal/desktop"
	"github.com/akkiei/homecloud-agent/internal/logging"
	"github.com/akkiei/homecloud-agent/internal/secrets"
	"github.com/akkiei/homecloud-agent/internal/tray"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

// shutdownWait bounds how long Quit waits for the offline call and
// in-flight requests.
const shutdownWait = 10 * time.Second

type flags struct {
	configPath  string
	console     bool
	devNoAuth   bool
	localOnly   bool
	noBrowser   bool
	printSetup  bool
	cloudflared string
	ffmpeg      string
	pairURL     string
	pairCode    string
}

func parseFlags() flags {
	var f flags
	flag.StringVar(&f.configPath, "config", "", "path to config.json (default: per-user config folder)")
	flag.BoolVar(&f.console, "console", false, "also write logs to stderr (development)")
	flag.BoolVar(&f.devNoAuth, "dev-no-auth", false, "skip access-token checks; the tunnel is not started (localhost development only)")
	flag.BoolVar(&f.localOnly, "local-only", false, "skip cloudflared and report http://127.0.0.1:<port> to the site (local development with a local site)")
	flag.BoolVar(&f.noBrowser, "no-browser", false, "do not open the setup page on first run")
	flag.BoolVar(&f.printSetup, "print-setup-url", false, "print the setup page address (with its one-time token) to stdout instead of opening a browser (development)")
	flag.StringVar(&f.cloudflared, "cloudflared", "", "path to cloudflared (default: bin\\cloudflared.exe next to the agent, then PATH)")
	flag.StringVar(&f.ffmpeg, "ffmpeg", "", "path to ffmpeg for HEIC thumbnails (default: bin\\ffmpeg.exe next to the agent, then PATH)")
	flag.StringVar(&f.pairURL, "pair-url", "", "pair with this HomeCloud site (use with -pair-code) and exit")
	flag.StringVar(&f.pairCode, "pair-code", "", "8-character code from Settings → Pair laptop on the site")
	flag.Parse()
	return f
}

func main() {
	os.Exit(run())
}

func run() int {
	f := parseFlags()

	dataDir, err := config.DataDir()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	logger, logCloser, err := logging.Setup(filepath.Join(dataDir, "logs"), f.console)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer func() {
		if err := logCloser.Close(); err != nil {
			fmt.Fprintln(os.Stderr, "main: close log:", err)
		}
	}()

	cfgPath := f.configPath
	if cfgPath == "" {
		if cfgPath, err = config.DefaultPath(); err != nil {
			logger.Error("main: locate config", "error", err)
			return 1
		}
	}
	secretsPath := secrets.DefaultPath(cfgPath)

	cfg, err := config.Load(cfgPath)
	if errors.Is(err, config.ErrNotFound) {
		cfg = config.Default()
		if err := config.Save(cfgPath, cfg); err != nil {
			logger.Error("main: create config", "path", cfgPath, "error", err)
			return 1
		}
		logger.Info("main: first run; created config", "path", cfgPath)
	} else if err != nil {
		logger.Error("main: load config", "path", cfgPath, "error", err)
		return 1
	}
	store := config.NewStore(cfgPath, cfg)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if f.pairURL != "" || f.pairCode != "" {
		if err := pairAgent(ctx, store, secretsPath, f.pairURL, f.pairCode); err != nil {
			logger.Error("main: pairing failed", "error", err)
			fmt.Fprintln(os.Stderr, "Pairing failed:", err)
			return 1
		}
		logger.Info("main: paired", "site", f.pairURL)
		fmt.Println("Paired with", f.pairURL)
		return 0
	}

	release, running, err := desktop.SingleInstance()
	if err != nil {
		logger.Warn("main: single-instance check failed", "error", err)
	}
	defer release()
	if running {
		// A second launch (desktop icon while already running) opens the
		// site, or the setup page if not paired yet.
		logger.Info("main: already running")
		target := cfg.WebBaseURL
		if target == "" {
			target = fmt.Sprintf("http://127.0.0.1:%d/setup/", cfg.Port)
		}
		if err := desktop.OpenURL(target); err != nil {
			logger.Warn("main: open browser", "error", err)
		}
		return 0
	}

	auditLog, err := audit.Open(filepath.Join(dataDir, "logs"))
	if err != nil {
		logger.Error("main: open audit log", "error", err)
		return 1
	}
	defer func() {
		if err := auditLog.Close(); err != nil {
			logger.Warn("main: close audit log", "error", err)
		}
	}()

	appCtx, quit := context.WithCancel(ctx)
	defer quit()
	a := newApp(store, secretsPath, dataDir, f, logger, auditLog, quit)
	done := make(chan struct{})
	go func() {
		defer close(done)
		a.loop(appCtx)
	}()

	if f.printSetup || (needsSetup(cfg) && !f.noBrowser) {
		go func() {
			select {
			case <-a.ready:
				if f.printSetup {
					fmt.Println(a.setup.PageURL(a.port))
					return
				}
				a.ManageShares()
			case <-appCtx.Done():
			}
		}()
	}

	// The tray needs the main goroutine on Windows; elsewhere it just waits.
	tray.Run(appCtx, a)
	quit()

	select {
	case <-done:
	case <-time.After(shutdownWait):
		logger.Warn("main: shutdown took too long; exiting")
	}
	return 0
}
