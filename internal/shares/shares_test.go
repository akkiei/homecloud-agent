package shares

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/akkiei/homecloud-agent/internal/pathguard"
)

type fixture struct {
	base     string
	blocked  string
	profile  string
	registry *Registry
	saved    [][]Share
	saveErr  error
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	base := t.TempDir()
	f := &fixture{
		base:    base,
		blocked: filepath.Join(base, "Windows"),
		profile: filepath.Join(base, "Users", "akash"),
	}
	for _, d := range []string{
		f.blocked,
		filepath.Join(f.profile, "Documents"),
		filepath.Join(f.profile, "AppData"),
		filepath.Join(base, "D", "Pictures", "2026"),
		filepath.Join(base, "D", "Movies"),
	} {
		mkdir(t, d)
	}
	policy := Policy{
		BlockedTrees: []string{f.blocked, filepath.Join(f.profile, "AppData")},
		BlockedExact: []string{f.profile},
	}
	f.registry = NewRegistry(policy, nil, func(list []Share) error {
		if f.saveErr != nil {
			return f.saveErr
		}
		f.saved = append(f.saved, list)
		return nil
	})
	return f
}

func (f *fixture) path(parts ...string) string {
	return filepath.Join(append([]string{f.base}, parts...)...)
}

func mkdir(t *testing.T, p string) {
	t.Helper()
	if err := os.MkdirAll(p, 0o755); err != nil {
		t.Fatal(err)
	}
}

func TestAddAcceptsValidFolder(t *testing.T) {
	f := newFixture(t)
	s, err := f.registry.Add("  Photos  ", f.path("D", "Pictures"), true)
	if err != nil {
		t.Fatalf("Add error = %v", err)
	}
	want, _ := pathguard.RealPath(f.path("D", "Pictures"))
	if s.ID != "photos" || s.Name != "Photos" || s.Path != want || !s.ReadOnly {
		t.Fatalf("Add = %+v", s)
	}
	if len(f.saved) != 1 || len(f.saved[0]) != 1 {
		t.Fatalf("persist calls = %v", f.saved)
	}
}

func TestAddAllowsSubfolderOfProfile(t *testing.T) {
	f := newFixture(t)
	if _, err := f.registry.Add("Documents", filepath.Join(f.profile, "Documents"), false); err != nil {
		t.Fatalf("Add error = %v", err)
	}
}

func TestAddRejectsUnsafeFolders(t *testing.T) {
	f := newFixture(t)
	file := f.path("D", "note.txt")
	if err := os.WriteFile(file, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name string
		path string
		want error
	}{
		{"relative path", "Pictures", ErrInvalidPath},
		{"missing folder", f.path("D", "nope"), ErrNotFolder},
		{"file not folder", file, ErrNotFolder},
		{"UNC path", `\\nas\photos`, ErrNetworkPath},
		{"forward-slash UNC", "//nas/photos", ErrNetworkPath},
		{"filesystem root", filepath.VolumeName(f.base) + string(filepath.Separator), ErrDriveRoot},
		{"blocked tree itself", f.blocked, ErrBlocked},
		{"inside blocked tree", filepath.Join(f.profile, "AppData"), ErrBlocked},
		{"profile root", f.profile, ErrBlocked},
		{"contains profile", f.path("Users"), ErrBlocked},
		{"contains blocked tree", f.base, ErrBlocked},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := f.registry.Add("X", tt.path, false)
			if !errors.Is(err, tt.want) {
				t.Fatalf("Add(%q) error = %v, want %v", tt.path, err, tt.want)
			}
		})
	}
	if len(f.saved) != 0 {
		t.Fatalf("persist called %d times for rejected adds", len(f.saved))
	}
}

func TestAddRejectsSymlinkIntoBlockedFolder(t *testing.T) {
	f := newFixture(t)
	link := f.path("D", "sneaky")
	if err := os.Symlink(f.blocked, link); err != nil {
		t.Skipf("cannot create symlink: %v", err)
	}
	if _, err := f.registry.Add("Sneaky", link, false); !errors.Is(err, ErrBlocked) {
		t.Fatalf("Add error = %v, want ErrBlocked", err)
	}
}

func TestAddRejectsOverlappingShares(t *testing.T) {
	f := newFixture(t)
	if _, err := f.registry.Add("Pictures", f.path("D", "Pictures"), false); err != nil {
		t.Fatal(err)
	}
	for name, p := range map[string]string{
		"same folder":    f.path("D", "Pictures"),
		"nested inside":  f.path("D", "Pictures", "2026"),
		"contains share": f.path("D"),
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := f.registry.Add("Other", p, false); !errors.Is(err, ErrOverlap) {
				t.Fatalf("Add(%q) error = %v, want ErrOverlap", p, err)
			}
		})
	}
}

func TestAddRejectsBadOrDuplicateNames(t *testing.T) {
	f := newFixture(t)
	if _, err := f.registry.Add("Photos", f.path("D", "Pictures"), false); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name, in string
		want     error
	}{
		{"empty", "   ", ErrInvalidName},
		{"too long", strings.Repeat("a", maxNameLen+1), ErrInvalidName},
		{"control char", "a\nb", ErrInvalidName},
		{"duplicate ignoring case", "PHOTOS", ErrDuplicateName},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := f.registry.Add(tt.in, f.path("D", "Movies"), false); !errors.Is(err, tt.want) {
				t.Fatalf("Add(%q) error = %v, want %v", tt.in, err, tt.want)
			}
		})
	}
}

func TestUniqueIDs(t *testing.T) {
	existing := []Share{{ID: "photos"}, {ID: "photos-2"}}
	tests := []struct{ name, want string }{
		{"Photos", "photos-3"},
		{"My Movies!", "my-movies"},
		{"写真", "share"},
		{"  --Docs--  ", "docs"},
		{strings.Repeat("a", 40), strings.Repeat("a", maxIDLen)},
	}
	for _, tt := range tests {
		if got := uniqueID(tt.name, existing); got != tt.want {
			t.Errorf("uniqueID(%q) = %q, want %q", tt.name, got, tt.want)
		}
	}
}

func TestUpdateKeepsIDAndPath(t *testing.T) {
	f := newFixture(t)
	s, err := f.registry.Add("Photos", f.path("D", "Pictures"), false)
	if err != nil {
		t.Fatal(err)
	}
	got, err := f.registry.Update(s.ID, "Family photos", true)
	if err != nil {
		t.Fatalf("Update error = %v", err)
	}
	if got.ID != s.ID || got.Path != s.Path || got.Name != "Family photos" || !got.ReadOnly {
		t.Fatalf("Update = %+v", got)
	}
	if _, err := f.registry.Update("missing", "x", false); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Update(missing) error = %v, want ErrNotFound", err)
	}
}

func TestRemoveStopsSharingWithoutDeletingFiles(t *testing.T) {
	f := newFixture(t)
	s, err := f.registry.Add("Photos", f.path("D", "Pictures"), false)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.registry.Remove(s.ID); err != nil {
		t.Fatalf("Remove error = %v", err)
	}
	if len(f.registry.List()) != 0 {
		t.Fatal("share still listed after Remove")
	}
	if _, err := os.Stat(f.path("D", "Pictures", "2026")); err != nil {
		t.Fatalf("files touched by Remove: %v", err)
	}
	if err := f.registry.Remove(s.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second Remove error = %v, want ErrNotFound", err)
	}
}

func TestFailedSaveKeepsPreviousList(t *testing.T) {
	f := newFixture(t)
	s, err := f.registry.Add("Photos", f.path("D", "Pictures"), false)
	if err != nil {
		t.Fatal(err)
	}
	f.saveErr = errors.New("disk full")

	if _, err := f.registry.Add("Movies", f.path("D", "Movies"), false); err == nil {
		t.Fatal("Add succeeded despite save error")
	}
	if _, err := f.registry.Update(s.ID, "Renamed", true); err == nil {
		t.Fatal("Update succeeded despite save error")
	}
	if err := f.registry.Remove(s.ID); err == nil {
		t.Fatal("Remove succeeded despite save error")
	}
	list := f.registry.List()
	if len(list) != 1 || list[0] != s {
		t.Fatalf("List after failed saves = %+v, want [%+v]", list, s)
	}
}

func TestResolve(t *testing.T) {
	f := newFixture(t)
	s, err := f.registry.Add("Photos", f.path("D", "Pictures"), true)
	if err != nil {
		t.Fatal(err)
	}

	got, abs, err := f.registry.Resolve("/photos/2026/a.jpg")
	if err != nil {
		t.Fatalf("Resolve error = %v", err)
	}
	if got.ID != s.ID || !got.ReadOnly || abs != filepath.Join(s.Path, "2026", "a.jpg") {
		t.Fatalf("Resolve = %+v, %q", got, abs)
	}

	if _, abs, err := f.registry.Resolve("/photos"); err != nil || abs != s.Path {
		t.Fatalf("Resolve share root = %q, %v", abs, err)
	}
	for _, in := range []string{"/", "", "/unknown/a.jpg"} {
		if _, _, err := f.registry.Resolve(in); !errors.Is(err, ErrNotFound) {
			t.Errorf("Resolve(%q) error = %v, want ErrNotFound", in, err)
		}
	}
	if _, _, err := f.registry.Resolve("/photos/../../etc"); !errors.Is(err, pathguard.ErrInvalidPath) {
		t.Errorf("Resolve traversal error = %v, want ErrInvalidPath", err)
	}
}

func TestCheckStored(t *testing.T) {
	abs := filepath.Join(t.TempDir(), "x")
	tests := []struct {
		name string
		list []Share
		ok   bool
	}{
		{"valid", []Share{{ID: "photos", Name: "Photos", Path: abs}, {ID: "docs-2", Name: "Docs", Path: abs + "2"}}, true},
		{"empty list", nil, true},
		{"bad id", []Share{{ID: "Photos!", Name: "Photos", Path: abs}}, false},
		{"duplicate id", []Share{{ID: "a", Name: "A", Path: abs}, {ID: "a", Name: "B", Path: abs}}, false},
		{"duplicate name", []Share{{ID: "a", Name: "Same", Path: abs}, {ID: "b", Name: "same", Path: abs}}, false},
		{"empty name", []Share{{ID: "a", Name: " ", Path: abs}}, false},
		{"relative path", []Share{{ID: "a", Name: "A", Path: "rel"}}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := CheckStored(tt.list)
			if (err == nil) != tt.ok {
				t.Fatalf("CheckStored error = %v, want ok=%v", err, tt.ok)
			}
			if err != nil && !errors.Is(err, ErrInvalidStored) {
				t.Fatalf("error %v does not wrap ErrInvalidStored", err)
			}
		})
	}
}

func TestStoredSharesThatBreakPolicyAreNotServed(t *testing.T) {
	f := newFixture(t)
	missing := f.path("E", "unplugged")
	stored := []Share{
		{ID: "ok", Name: "OK", Path: f.path("D", "Pictures")},
		{ID: "win", Name: "Win", Path: f.blocked},
		{ID: "usb", Name: "USB", Path: missing},
	}
	r := NewRegistry(f.registry.policy, stored, func([]Share) error { return nil })

	if _, ok := r.Get("win"); ok {
		t.Fatal("blocked stored share is served")
	}
	if !errors.Is(r.Rejected()["win"], ErrBlocked) {
		t.Fatalf("Rejected = %v", r.Rejected())
	}
	if _, ok := r.Get("usb"); !ok {
		t.Fatal("share on a missing drive should stay configured")
	}
	if got := len(r.List()); got != 2 {
		t.Fatalf("List has %d shares, want 2", got)
	}
	if _, _, err := r.Resolve("/win/System32"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Resolve into rejected share error = %v, want ErrNotFound", err)
	}
	if err := r.Remove("win"); err != nil {
		t.Fatalf("Remove rejected share error = %v", err)
	}
	if len(r.Rejected()) != 0 {
		t.Fatal("removed share still listed as rejected")
	}
}
