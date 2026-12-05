package config

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/akkiei/homecloud-agent/internal/shares"
)

func writeFile(t *testing.T, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestLoadMissingFile(t *testing.T) {
	_, err := Load(filepath.Join(t.TempDir(), "nope.json"))
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("Load error = %v, want ErrNotFound", err)
	}
}

func TestLoadFillsDefaults(t *testing.T) {
	cfg, err := Load(writeFile(t, `{"webBaseUrl": "https://homecloud.vercel.app"}`))
	if err != nil {
		t.Fatalf("Load error = %v", err)
	}
	want := Default()
	want.WebBaseURL = "https://homecloud.vercel.app"
	if cfg.Port != want.Port || cfg.Tunnel != want.Tunnel || cfg.MaxUploadGB != want.MaxUploadGB ||
		cfg.WebBaseURL != want.WebBaseURL || cfg.Shares == nil {
		t.Fatalf("Load = %+v, want defaults with webBaseUrl", cfg)
	}
}

func TestLoadRejectsInvalidFiles(t *testing.T) {
	tests := map[string]string{
		"malformed json":     `{`,
		"unknown field":      `{"rootFolder": "D:\\HomeCloud"}`,
		"port too low":       `{"port": 80}`,
		"http remote origin": `{"webBaseUrl": "http://example.com"}`,
		"url with path":      `{"webBaseUrl": "https://example.com/app"}`,
		"bad tunnel mode":    `{"tunnel": {"mode": "ngrok"}}`,
		"bad keepAwake":      `{"keepAwake": "sometimes"}`,
		"zero upload cap":    `{"maxUploadGB": 0}`,
		"bad share id":       `{"shares": [{"id": "Bad Id", "name": "X", "path": "/x"}]}`,
	}
	for name, content := range tests {
		t.Run(name, func(t *testing.T) {
			if _, err := Load(writeFile(t, content)); !errors.Is(err, ErrInvalid) {
				t.Fatalf("Load error = %v, want ErrInvalid", err)
			}
		})
	}
}

func TestLoadAllowsLocalhostHTTP(t *testing.T) {
	if _, err := Load(writeFile(t, `{"webBaseUrl": "http://localhost:3000"}`)); err != nil {
		t.Fatalf("Load error = %v", err)
	}
}

func TestSaveRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nested", "config.json")
	cfg := Default()
	cfg.WebBaseURL = "https://homecloud.vercel.app"
	cfg.Shares = []shares.Share{{ID: "photos", Name: "Photos", Path: filepath.Join(t.TempDir(), "p"), ReadOnly: true}}

	if err := Save(path, cfg); err != nil {
		t.Fatalf("Save error = %v", err)
	}
	got, err := Load(path)
	if err != nil {
		t.Fatalf("Load error = %v", err)
	}
	if len(got.Shares) != 1 || got.Shares[0] != cfg.Shares[0] || got.WebBaseURL != cfg.WebBaseURL {
		t.Fatalf("round trip = %+v", got)
	}

	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Fatalf("leftover temp files: %v", entries)
	}
}

func TestSaveRefusesInvalidConfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	cfg := Default()
	cfg.Port = 1
	if err := Save(path, cfg); !errors.Is(err, ErrInvalid) {
		t.Fatalf("Save error = %v, want ErrInvalid", err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("invalid config was written: %v", err)
	}
}

func TestStoreKeepsConcurrentChanges(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	s := NewStore(path, Default())
	share := shares.Share{ID: "photos", Name: "Photos", Path: filepath.Join(t.TempDir(), "p")}

	if err := s.Update(func(c *Config) { c.KeepAwake = KeepAwakeWhileOnline }); err != nil {
		t.Fatal(err)
	}
	if err := s.Update(func(c *Config) { c.Shares = append(c.Shares, share) }); err != nil {
		t.Fatal(err)
	}
	got, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if got.KeepAwake != KeepAwakeWhileOnline || len(got.Shares) != 1 {
		t.Fatalf("saved config lost a change: %+v", got)
	}
	if err := s.Update(func(c *Config) { c.Port = 1 }); err == nil {
		t.Fatal("invalid update saved")
	}
	if s.Get().Port != 8787 {
		t.Fatal("invalid update kept in memory")
	}
}
