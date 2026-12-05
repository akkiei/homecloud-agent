package pathguard

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func newRoot(t *testing.T) string {
	t.Helper()
	root := filepath.Join(t.TempDir(), "share")
	if err := os.MkdirAll(filepath.Join(root, "Photos", "2026"), 0o755); err != nil {
		t.Fatal(err)
	}
	return root
}

func TestResolveAcceptsPathsInsideRoot(t *testing.T) {
	root := newRoot(t)
	tests := []struct {
		name, in, want string
	}{
		{"empty is root", "", root},
		{"slash is root", "/", root},
		{"existing folder", "/Photos", filepath.Join(root, "Photos")},
		{"no leading slash", "Photos/2026", filepath.Join(root, "Photos", "2026")},
		{"missing file under existing folder", "/Photos/2026/IMG 001.jpg", filepath.Join(root, "Photos", "2026", "IMG 001.jpg")},
		{"missing nested folders", "/new/deep/folder", filepath.Join(root, "new", "deep", "folder")},
		{"double slashes collapse", "//Photos//2026/", filepath.Join(root, "Photos", "2026")},
		{"dots inside a name", "/Photos/my..file.tar.gz", filepath.Join(root, "Photos", "my..file.tar.gz")},
		{"leading dot name", "/.hidden", filepath.Join(root, ".hidden")},
		{"percent-encoded dots stay literal", "/%2e%2e/x", filepath.Join(root, "%2e%2e", "x")},
		{"reserved word as part of name", "/console.txt", filepath.Join(root, "console.txt")},
		{"COM without digit", "/COM.txt", filepath.Join(root, "COM.txt")},
		{"unicode name", "/Fotos/früh 写真.png", filepath.Join(root, "Fotos", "früh 写真.png")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := Resolve(root, tt.in)
			if err != nil {
				t.Fatalf("Resolve(%q) error = %v", tt.in, err)
			}
			if got != tt.want {
				t.Fatalf("Resolve(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

func TestResolveRejectsInvalidPaths(t *testing.T) {
	root := newRoot(t)
	tests := []struct {
		name, in string
	}{
		{"parent traversal", "../x"},
		{"traversal after folder", "Photos/../../x"},
		{"traversal back into root", "Photos/../Photos"},
		{"trailing parent", "Photos/.."},
		{"current dir segment", "./Photos"},
		{"backslash separator", `Photos\2026`},
		{"backslash traversal", `..\x`},
		{"drive letter", "C:/Windows"},
		{"absolute windows path", `C:\Windows`},
		{"alternate data stream", "a.txt:secret"},
		{"nul byte", "a\x00b"},
		{"control character", "a\x01b"},
		{"CON", "CON"},
		{"lowercase con with extension", "con.txt"},
		{"reserved in middle segment", "a/LPT1/b"},
		{"COM9 with extension", "COM9.log"},
		{"superscript COM", "COM¹"},
		{"reserved with trailing space before dot", "NUL .txt"},
		{"trailing dot", "name."},
		{"trailing space", "name "},
		{"less-than", "a<b"},
		{"pipe", "a|b"},
		{"question mark", "a?b"},
		{"asterisk", "a*b"},
		{"double quote", `a"b`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Resolve(root, tt.in)
			if !errors.Is(err, ErrInvalidPath) {
				t.Fatalf("Resolve(%q) error = %v, want ErrInvalidPath", tt.in, err)
			}
		})
	}
}

func TestResolveBlocksSymlinkEscape(t *testing.T) {
	root := newRoot(t)
	outside := filepath.Join(filepath.Dir(root), "outside")
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	symlinkOrSkip(t, outside, filepath.Join(root, "escape"))

	for _, in := range []string{"/escape", "/escape/secret.txt", "/escape/new/folder"} {
		if _, err := Resolve(root, in); !errors.Is(err, ErrOutsideRoot) {
			t.Errorf("Resolve(%q) error = %v, want ErrOutsideRoot", in, err)
		}
	}
}

func TestResolveAllowsSymlinkThatStaysInside(t *testing.T) {
	root := newRoot(t)
	symlinkOrSkip(t, filepath.Join(root, "Photos"), filepath.Join(root, "pics"))

	want := filepath.Join(root, "pics", "2026")
	got, err := Resolve(root, "/pics/2026")
	if err != nil {
		t.Fatalf("Resolve error = %v", err)
	}
	if got != want {
		t.Fatalf("Resolve = %q, want %q", got, want)
	}
}

func TestResolveRejectsDanglingSymlink(t *testing.T) {
	root := newRoot(t)
	symlinkOrSkip(t, filepath.Join(root, "gone"), filepath.Join(root, "dangling"))

	if _, err := Resolve(root, "/dangling/file.txt"); !errors.Is(err, ErrOutsideRoot) {
		t.Fatalf("Resolve error = %v, want ErrOutsideRoot", err)
	}
}

func TestResolveWorksWhenRootIsASymlink(t *testing.T) {
	root := newRoot(t)
	link := filepath.Join(filepath.Dir(root), "root-link")
	symlinkOrSkip(t, root, link)

	if _, err := Resolve(link, "/Photos/2026"); err != nil {
		t.Fatalf("Resolve error = %v", err)
	}
}

func TestResolveReportsMissingRoot(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "unplugged-drive")
	if _, err := Resolve(missing, "/a"); !errors.Is(err, ErrRootUnavailable) {
		t.Fatalf("Resolve error = %v, want ErrRootUnavailable", err)
	}
}

func TestWithin(t *testing.T) {
	base := filepath.Join(t.TempDir(), "root")
	tests := []struct {
		name   string
		child  string
		within bool
	}{
		{"same path", base, true},
		{"direct child", filepath.Join(base, "a"), true},
		{"deep child", filepath.Join(base, "a", "b"), true},
		{"name starting with dots", filepath.Join(base, "..a"), true},
		{"parent", filepath.Dir(base), false},
		{"sibling with shared prefix", base + "-other", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := Within(base, tt.child); got != tt.within {
				t.Fatalf("Within(%q, %q) = %v, want %v", base, tt.child, got, tt.within)
			}
		})
	}
}

func symlinkOrSkip(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		// Creating symlinks on Windows needs Developer Mode or admin rights;
		// the junction test covers the Windows escape path instead.
		t.Skipf("cannot create symlink: %v", err)
	}
}
