package secrets

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestSaveLoadRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nested", "secrets.dat")
	want := Secrets{AgentKey: "agent-key", WebPublicKey: "pub", URLSigningKey: "AAAA"}
	if err := Save(path, want); err != nil {
		t.Fatal(err)
	}
	got, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("Load = %+v, want %+v", got, want)
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if Encrypted == bytes.Contains(raw, []byte("agent-key")) {
		t.Fatalf("Encrypted=%v but plaintext present=%v", Encrypted, !Encrypted)
	}
}

func TestLoadMissing(t *testing.T) {
	if _, err := Load(filepath.Join(t.TempDir(), "none")); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Load error = %v, want ErrNotFound", err)
	}
}

func TestLoadCorrupt(t *testing.T) {
	path := filepath.Join(t.TempDir(), "secrets.dat")
	if err := os.WriteFile(path, []byte("not valid"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); err == nil || errors.Is(err, ErrNotFound) {
		t.Fatalf("Load corrupt error = %v", err)
	}
}

func TestSigningKey(t *testing.T) {
	key, err := Secrets{URLSigningKey: "AQID"}.SigningKey()
	if err != nil || !bytes.Equal(key, []byte{1, 2, 3}) {
		t.Fatalf("SigningKey = %v, %v", key, err)
	}
	if _, err := (Secrets{URLSigningKey: "***"}).SigningKey(); err == nil {
		t.Fatal("bad key decoded")
	}
}
