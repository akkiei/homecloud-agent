// Package config loads and saves the agent's config.json.
package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/akkiei/homecloud-agent/internal/shares"
)

const appDir = "HomeCloud"

var (
	ErrNotFound = errors.New("config: file not found")
	ErrInvalid  = errors.New("config: invalid")
)

type TunnelMode string

const (
	TunnelQuick TunnelMode = "quick"
	TunnelNamed TunnelMode = "named"
)

type KeepAwake string

const (
	KeepAwakeDuringTransfers KeepAwake = "during-transfers"
	KeepAwakeWhileOnline     KeepAwake = "always-while-online"
	KeepAwakeNever           KeepAwake = "never"
)

type Tunnel struct {
	Mode TunnelMode `json:"mode"`
	// Hostname is the fixed public host of a named tunnel, such as
	// files.example.com. Its token is stored in secrets.dat.
	Hostname string `json:"hostname,omitempty"`
}

type Config struct {
	Shares             []shares.Share `json:"shares"`
	Port               int            `json:"port"`
	WebBaseURL         string         `json:"webBaseUrl"`
	Tunnel             Tunnel         `json:"tunnel"`
	KeepAwake          KeepAwake      `json:"keepAwake"`
	MinFreeSpaceGB     int            `json:"minFreeSpaceGB"`
	MaxUploadGB        int            `json:"maxUploadGB"`
	TrashRetentionDays int            `json:"trashRetentionDays"`
}

func Default() Config {
	return Config{
		Shares:             []shares.Share{},
		Port:               8787,
		Tunnel:             Tunnel{Mode: TunnelQuick},
		KeepAwake:          KeepAwakeDuringTransfers,
		MinFreeSpaceGB:     5,
		MaxUploadGB:        50,
		TrashRetentionDays: 30,
	}
}

// DefaultPath is %APPDATA%\HomeCloud\config.json on Windows.
func DefaultPath() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", fmt.Errorf("config: locate config dir: %w", err)
	}
	return filepath.Join(dir, appDir, "config.json"), nil
}

// DataDir is %LOCALAPPDATA%\HomeCloud on Windows; it holds logs, thumbnails
// and other files that can be rebuilt.
func DataDir() (string, error) {
	dir, err := os.UserCacheDir()
	if err != nil {
		return "", fmt.Errorf("config: locate data dir: %w", err)
	}
	return filepath.Join(dir, appDir), nil
}

// Load reads path over the defaults, so missing fields keep default values.
func Load(path string) (Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return Config{}, ErrNotFound
		}
		return Config{}, fmt.Errorf("config: read: %w", err)
	}

	cfg := Default()
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&cfg); err != nil {
		return Config{}, fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	if cfg.Shares == nil {
		cfg.Shares = []shares.Share{}
	}
	if err := cfg.Validate(); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

func (c Config) Validate() error {
	if c.Port < 1024 || c.Port > 65535 {
		return fmt.Errorf("%w: port must be 1024-65535", ErrInvalid)
	}
	if err := validateWebBaseURL(c.WebBaseURL); err != nil {
		return err
	}
	switch c.Tunnel.Mode {
	case TunnelQuick:
	case TunnelNamed:
		if c.Tunnel.Hostname == "" || strings.ContainsAny(c.Tunnel.Hostname, "/:") {
			return fmt.Errorf("%w: tunnel.hostname must be a host name such as files.example.com in named mode", ErrInvalid)
		}
	default:
		return fmt.Errorf("%w: tunnel.mode must be %q or %q", ErrInvalid, TunnelQuick, TunnelNamed)
	}
	switch c.KeepAwake {
	case KeepAwakeDuringTransfers, KeepAwakeWhileOnline, KeepAwakeNever:
	default:
		return fmt.Errorf("%w: unknown keepAwake %q", ErrInvalid, c.KeepAwake)
	}
	if c.MinFreeSpaceGB < 0 || c.MaxUploadGB < 1 || c.TrashRetentionDays < 1 {
		return fmt.Errorf("%w: minFreeSpaceGB must be >= 0, maxUploadGB and trashRetentionDays >= 1", ErrInvalid)
	}
	if err := shares.CheckStored(c.Shares); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	return nil
}

// validateWebBaseURL allows an empty value (not paired yet), https, or plain
// http to localhost for development.
func validateWebBaseURL(raw string) error {
	if raw == "" {
		return nil
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
		return fmt.Errorf("%w: webBaseUrl must be an origin such as https://example.vercel.app", ErrInvalid)
	}
	isLocal := u.Hostname() == "localhost" || u.Hostname() == "127.0.0.1"
	if u.Scheme == "https" || (u.Scheme == "http" && isLocal) {
		return nil
	}
	return fmt.Errorf("%w: webBaseUrl must use https", ErrInvalid)
}

// Save writes the config atomically: a crash mid-write leaves the old file.
func Save(path string, c Config) error {
	if err := c.Validate(); err != nil {
		return err
	}
	data, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return fmt.Errorf("config: encode: %w", err)
	}
	data = append(data, '\n')

	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("config: create dir: %w", err)
	}
	tmp, err := os.CreateTemp(dir, ".config-*.json")
	if err != nil {
		return fmt.Errorf("config: create temp: %w", err)
	}
	tmpName := tmp.Name()
	if err := writeAndSync(tmp, data); err != nil {
		if rmErr := os.Remove(tmpName); rmErr != nil {
			err = errors.Join(err, rmErr)
		}
		return fmt.Errorf("config: write temp: %w", err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		if rmErr := os.Remove(tmpName); rmErr != nil {
			err = errors.Join(err, rmErr)
		}
		return fmt.Errorf("config: replace: %w", err)
	}
	return nil
}

func writeAndSync(f *os.File, data []byte) error {
	_, err := f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	return errors.Join(err, f.Close())
}

// Store serialises changes to config.json. Shares, options and pairing all
// write the file, so each change is applied to the latest saved copy rather
// than to a stale one held by its caller.
type Store struct {
	path string
	mu   sync.Mutex
	cfg  Config
}

func NewStore(path string, cfg Config) *Store {
	return &Store{path: path, cfg: cfg}
}

func (s *Store) Path() string { return s.path }

// Get returns a copy of the current config.
func (s *Store) Get() Config {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.cfg
	c.Shares = slices.Clone(c.Shares)
	return c
}

// Update applies fn to a copy, saves it, and keeps it only if saving works.
func (s *Store) Update(fn func(*Config)) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := s.cfg
	next.Shares = slices.Clone(s.cfg.Shares)
	fn(&next)
	if err := Save(s.path, next); err != nil {
		return err
	}
	s.cfg = next
	return nil
}
