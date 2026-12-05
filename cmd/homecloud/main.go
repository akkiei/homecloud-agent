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

	"github.com/akkiei/homecloud-agent/internal/config"
	"github.com/akkiei/homecloud-agent/internal/logging"
	"github.com/akkiei/homecloud-agent/internal/secrets"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

type flags struct {
	configPath  string
	console     bool
	devNoAuth   bool
	localOnly   bool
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

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if f.pairURL != "" || f.pairCode != "" {
		if err := pairAgent(ctx, cfgPath, secretsPath, f.pairURL, f.pairCode); err != nil {
			logger.Error("main: pairing failed", "error", err)
			fmt.Fprintln(os.Stderr, "Pairing failed:", err)
			return 1
		}
		logger.Info("main: paired", "site", f.pairURL)
		fmt.Println("Paired with", f.pairURL)
		return 0
	}

	cfg, err := config.Load(cfgPath)
	if errors.Is(err, config.ErrNotFound) {
		// The first-run setup wizard (M8) will handle this case.
		logger.Error("main: no config found; pair first with -pair-url and -pair-code", "path", cfgPath)
		return 2
	}
	if err != nil {
		logger.Error("main: load config", "path", cfgPath, "error", err)
		return 1
	}

	a, err := newAgent(cfg, cfgPath, secretsPath, dataDir, f, logger)
	if err != nil {
		logger.Error("main: start agent", "error", err)
		return 1
	}
	if err := a.run(ctx); err != nil {
		logger.Error("main: agent stopped with error", "error", err)
		return 1
	}
	return 0
}
