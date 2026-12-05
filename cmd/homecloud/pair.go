package main

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/akkiei/homecloud-agent/internal/auth"
	"github.com/akkiei/homecloud-agent/internal/config"
	"github.com/akkiei/homecloud-agent/internal/secrets"
	"github.com/akkiei/homecloud-agent/internal/webapi"
)

// pairAgent swaps a one-time code from the website for the agent key and
// the site's public key, then saves them. Pairing again replaces both.
func pairAgent(ctx context.Context, cfgPath, secretsPath, siteURL, code string) error {
	code = normalizeCode(code)
	if siteURL == "" || code == "" {
		return errors.New("both -pair-url and -pair-code are required")
	}

	cfg, err := config.Load(cfgPath)
	if errors.Is(err, config.ErrNotFound) {
		cfg = config.Default()
	} else if err != nil {
		return err
	}
	cfg.WebBaseURL = strings.TrimSuffix(siteURL, "/")
	if err := cfg.Validate(); err != nil {
		return err
	}

	res, err := webapi.NewClient(cfg.WebBaseURL).Pair(ctx, code)
	if err != nil {
		return err
	}
	if res.WebBaseURL != "" && !sameOrigin(res.WebBaseURL, cfg.WebBaseURL) {
		return fmt.Errorf("site reports its address as %s, not %s", res.WebBaseURL, cfg.WebBaseURL)
	}
	if _, err := auth.ParsePublicKey(res.PublicKey); err != nil {
		return err
	}

	sec, err := secrets.Load(secretsPath)
	if err != nil && !errors.Is(err, secrets.ErrNotFound) {
		return err
	}
	sec.AgentKey = res.AgentKey
	sec.WebPublicKey = res.PublicKey
	if err := ensureSigningKey(&sec); err != nil {
		return err
	}
	if err := secrets.Save(secretsPath, sec); err != nil {
		return err
	}
	return config.Save(cfgPath, cfg)
}

// normalizeCode accepts the code as typed: any case, with spaces or dashes.
func normalizeCode(code string) string {
	return strings.ToUpper(strings.NewReplacer(" ", "", "-", "").Replace(strings.TrimSpace(code)))
}

func sameOrigin(a, b string) bool {
	ua, errA := url.Parse(a)
	ub, errB := url.Parse(b)
	return errA == nil && errB == nil && strings.EqualFold(ua.Scheme, ub.Scheme) && strings.EqualFold(ua.Host, ub.Host)
}
