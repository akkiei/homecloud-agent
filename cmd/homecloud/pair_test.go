package main

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/akkiei/homecloud-agent/internal/config"
	"github.com/akkiei/homecloud-agent/internal/secrets"
)

func fakeSite(t *testing.T, reportedURL func(self string) string) *httptest.Server {
	t.Helper()
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]string
		_ = json.NewDecoder(r.Body).Decode(&body)
		if r.URL.Path != "/api/agent/pair" || body["code"] != "ABCD2345" {
			http.Error(w, `{"error":"invalid_code"}`, http.StatusNotFound)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]string{
			"agentKey":   "agent-key-1",
			"publicKey":  base64.RawURLEncoding.EncodeToString(pub),
			"webBaseUrl": reportedURL(srv.URL),
		})
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestPairAgentSavesKeysAndConfig(t *testing.T) {
	site := fakeSite(t, func(self string) string { return self })
	dir := t.TempDir()
	cfgPath, secPath := filepath.Join(dir, "config.json"), filepath.Join(dir, "secrets.dat")

	// httptest serves plain http on 127.0.0.1, which config accepts.
	store := config.NewStore(cfgPath, config.Default())
	if err := pairAgent(context.Background(), store, secPath, site.URL, "abcd-2345"); err != nil {
		t.Fatalf("pairAgent: %v", err)
	}
	cfg, err := config.Load(cfgPath)
	if err != nil || cfg.WebBaseURL != site.URL {
		t.Fatalf("config = %+v, %v", cfg, err)
	}
	sec, err := secrets.Load(secPath)
	if err != nil || sec.AgentKey != "agent-key-1" || sec.WebPublicKey == "" || sec.URLSigningKey == "" {
		t.Fatalf("secrets = %+v, %v", sec, err)
	}
}

func TestPairAgentRefusals(t *testing.T) {
	good := fakeSite(t, func(self string) string { return self })
	liar := fakeSite(t, func(string) string { return "https://evil.example" })
	tests := []struct {
		name, url, code string
	}{
		{"wrong code", good.URL, "ZZZZ9999"},
		{"missing code", good.URL, ""},
		{"site reports another origin", liar.URL, "ABCD2345"},
		{"http remote site", "http://example.com", "ABCD2345"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			cfgPath := filepath.Join(dir, "config.json")
			store := config.NewStore(cfgPath, config.Default())
			if err := pairAgent(context.Background(), store, filepath.Join(dir, "s.dat"), tt.url, tt.code); err == nil {
				t.Fatal("pairAgent succeeded")
			}
			if _, err := config.Load(cfgPath); err != config.ErrNotFound {
				t.Fatalf("config written after failed pairing: %v", err)
			}
		})
	}
}
