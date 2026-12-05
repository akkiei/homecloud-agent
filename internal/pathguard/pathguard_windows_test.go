//go:build windows

package pathguard

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func mklinkJunction(t *testing.T, link, target string) {
	t.Helper()
	// Junctions need no special privileges, unlike symlinks.
	out, err := exec.Command("cmd", "/c", "mklink", "/J", link, target).CombinedOutput()
	if err != nil {
		t.Fatalf("mklink /J failed: %v: %s", err, out)
	}
}

func TestResolveBlocksJunctionEscape(t *testing.T) {
	root := newRoot(t)
	outside := filepath.Join(filepath.Dir(root), "outside")
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	mklinkJunction(t, filepath.Join(root, "escape"), outside)

	for _, in := range []string{"/escape", "/escape/secret.txt", "/escape/new/folder"} {
		if _, err := Resolve(root, in); !errors.Is(err, ErrOutsideRoot) {
			t.Errorf("Resolve(%q) error = %v, want ErrOutsideRoot", in, err)
		}
	}
}

func TestResolveBlocksJunctionToSystemFolder(t *testing.T) {
	windir := os.Getenv("SystemRoot")
	if windir == "" {
		t.Skip("SystemRoot not set")
	}
	root := newRoot(t)
	mklinkJunction(t, filepath.Join(root, "win"), windir)

	if _, err := Resolve(root, "/win/System32/drivers/etc/hosts"); !errors.Is(err, ErrOutsideRoot) {
		t.Fatalf("Resolve error = %v, want ErrOutsideRoot", err)
	}
}

func TestResolveIsCaseInsensitive(t *testing.T) {
	root := newRoot(t)
	if _, err := Resolve(strings.ToUpper(root), "/photos/2026"); err != nil {
		t.Fatalf("Resolve error = %v", err)
	}
}

func TestResolveSupportsLongPaths(t *testing.T) {
	root := newRoot(t)
	segment := strings.Repeat("a", 100)
	long := "/" + strings.Join([]string{segment, segment, segment}, "/")
	got, err := Resolve(root, long)
	if err != nil {
		t.Fatalf("Resolve error = %v", err)
	}
	if err := os.MkdirAll(got, 0o755); err != nil {
		t.Fatalf("MkdirAll on %d-char path: %v", len(got), err)
	}
	if _, err := Resolve(root, long+"/file.txt"); err != nil {
		t.Fatalf("Resolve under long path error = %v", err)
	}
}
