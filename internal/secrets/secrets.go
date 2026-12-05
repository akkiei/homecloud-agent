// Package secrets stores the agent's keys in a separate file, encrypted with
// Windows DPAPI for the current user. A copy of the file is useless on
// another machine or user account.
package secrets

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

var ErrNotFound = errors.New("secrets: file not found")

type Secrets struct {
	// AgentKey authenticates the agent to the web app (heartbeat, offline).
	AgentKey string `json:"agentKey,omitempty"`
	// WebPublicKey is the web app's Ed25519 public key, raw base64url.
	WebPublicKey string `json:"webPublicKey,omitempty"`
	// URLSigningKey is the HMAC key for signed URLs, raw base64url. It is
	// created on the laptop and never sent anywhere.
	URLSigningKey string `json:"urlSigningKey,omitempty"`
	// TunnelToken is the Cloudflare named-tunnel token, if one is used.
	TunnelToken string `json:"tunnelToken,omitempty"`
}

// SigningKey decodes URLSigningKey.
func (s Secrets) SigningKey() ([]byte, error) {
	key, err := base64.RawURLEncoding.DecodeString(s.URLSigningKey)
	if err != nil {
		return nil, fmt.Errorf("secrets: decode URL signing key: %w", err)
	}
	return key, nil
}

// DefaultPath is next to config.json: %APPDATA%\HomeCloud\secrets.dat.
func DefaultPath(configPath string) string {
	return filepath.Join(filepath.Dir(configPath), "secrets.dat")
}

func Load(path string) (Secrets, error) {
	sealed, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return Secrets{}, ErrNotFound
		}
		return Secrets{}, fmt.Errorf("secrets: read: %w", err)
	}
	plain, err := unprotect(sealed)
	if err != nil {
		return Secrets{}, fmt.Errorf("secrets: decrypt: %w", err)
	}
	var s Secrets
	if err := json.Unmarshal(plain, &s); err != nil {
		return Secrets{}, fmt.Errorf("secrets: decode: %w", err)
	}
	return s, nil
}

// Save encrypts and writes the secrets atomically.
func Save(path string, s Secrets) error {
	plain, err := json.Marshal(s)
	if err != nil {
		return fmt.Errorf("secrets: encode: %w", err)
	}
	sealed, err := protect(plain)
	if err != nil {
		return fmt.Errorf("secrets: encrypt: %w", err)
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("secrets: create dir: %w", err)
	}
	tmp, err := os.CreateTemp(dir, ".secrets-*")
	if err != nil {
		return fmt.Errorf("secrets: create temp: %w", err)
	}
	tmpName := tmp.Name()
	_, err = tmp.Write(sealed)
	if err == nil {
		err = tmp.Sync()
	}
	err = errors.Join(err, tmp.Close())
	if err == nil {
		err = os.Rename(tmpName, path)
	}
	if err != nil {
		if rmErr := os.Remove(tmpName); rmErr != nil && !errors.Is(rmErr, fs.ErrNotExist) {
			err = errors.Join(err, rmErr)
		}
		return fmt.Errorf("secrets: write: %w", err)
	}
	return nil
}
