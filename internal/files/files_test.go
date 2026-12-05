package files

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/akkiei/homecloud-agent/internal/pathguard"
	"github.com/akkiei/homecloud-agent/internal/shares"
)

type env struct {
	svc      *Service
	photos   string // root of the writable "photos" share
	docs     string // root of the read-only "docs" share
	clock    time.Time
	registry *shares.Registry
}

func newEnv(t *testing.T) *env {
	t.Helper()
	base := t.TempDir()
	e := &env{
		photos: filepath.Join(base, "Pictures"),
		docs:   filepath.Join(base, "Documents"),
		clock:  time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC),
	}
	mkdirAll(t, filepath.Join(e.photos, "2026", "Goa"))
	mkdirAll(t, e.docs)
	writeFile(t, filepath.Join(e.docs, "cv.pdf"), "pdf")

	e.registry = shares.NewRegistry(shares.Policy{}, []shares.Share{
		{ID: "photos", Name: "Photos", Path: realPath(t, e.photos)},
		{ID: "docs", Name: "Documents", Path: realPath(t, e.docs), ReadOnly: true},
	}, func([]shares.Share) error { return nil })
	e.svc = New(e.registry, slog.New(slog.NewTextHandler(io.Discard, nil)), Options{TrashRetention: 30 * 24 * time.Hour})
	e.svc.now = func() time.Time { return e.clock }
	return e
}

func realPath(t *testing.T, p string) string {
	t.Helper()
	r, err := pathguard.RealPath(p)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func mkdirAll(t *testing.T, p string) {
	t.Helper()
	if err := os.MkdirAll(p, 0o755); err != nil {
		t.Fatal(err)
	}
}

func writeFile(t *testing.T, p, content string) {
	t.Helper()
	mkdirAll(t, filepath.Dir(p))
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func exists(p string) bool {
	_, err := os.Lstat(p)
	return err == nil
}

func names(entries []Entry) []string {
	out := make([]string, len(entries))
	for i, e := range entries {
		out[i] = e.Name
	}
	return out
}

func equal(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestListTopLevelShowsShares(t *testing.T) {
	e := newEnv(t)
	got, err := e.svc.List("/", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	if got.Path != "/" || len(got.Entries) != 2 {
		t.Fatalf("List(/) = %+v", got)
	}
	if got.Entries[0].Kind != KindShare || got.Entries[0].Path != "/photos" || got.Entries[0].Name != "Photos" {
		t.Fatalf("first entry = %+v", got.Entries[0])
	}
}

func TestListSortsFoldersFirstAndHidesInternalFiles(t *testing.T) {
	e := newEnv(t)
	for _, name := range []string{"b.jpg", "A.jpg", "Thumbs.db", "desktop.ini", ".DS_Store"} {
		writeFile(t, filepath.Join(e.photos, name), "x")
	}
	mkdirAll(t, filepath.Join(e.photos, "zeta"))
	mkdirAll(t, filepath.Join(e.photos, ".homecloud", "trash"))

	got, err := e.svc.List("/photos", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"2026", "zeta", "A.jpg", "b.jpg"}
	if !equal(names(got.Entries), want) {
		t.Fatalf("names = %v, want %v", names(got.Entries), want)
	}
	if got.Share == nil || got.Share.ID != "photos" || !got.Share.Available || got.Share.TotalBytes == 0 {
		t.Fatalf("share info = %+v", got.Share)
	}
	file := got.Entries[2]
	if file.Path != "/photos/A.jpg" || file.Kind != KindFile || file.Size != 1 || file.Mime != "image/jpeg" {
		t.Fatalf("file entry = %+v", file)
	}
}

func TestListPaginates(t *testing.T) {
	e := newEnv(t)
	dir := filepath.Join(e.photos, "many")
	for i := range 5 {
		writeFile(t, filepath.Join(dir, "f"+strconv.Itoa(i)+".txt"), "x")
	}

	var all []string
	cursor := ""
	for page := 0; ; page++ {
		got, err := e.svc.List("/photos/many", cursor, 2)
		if err != nil {
			t.Fatal(err)
		}
		all = append(all, names(got.Entries)...)
		if got.NextCursor == "" {
			break
		}
		cursor = got.NextCursor
		if page > 5 {
			t.Fatal("pagination does not end")
		}
	}
	if !equal(all, []string{"f0.txt", "f1.txt", "f2.txt", "f3.txt", "f4.txt"}) {
		t.Fatalf("pages = %v", all)
	}
	if _, err := e.svc.List("/photos/many", "-1", 2); !errors.Is(err, ErrBadCursor) {
		t.Fatalf("bad cursor error = %v", err)
	}
}

func TestListErrors(t *testing.T) {
	e := newEnv(t)
	writeFile(t, filepath.Join(e.photos, "a.jpg"), "x")
	tests := []struct {
		path string
		want error
	}{
		{"/photos/missing", ErrNotFound},
		{"/photos/a.jpg", ErrNotFolder},
		{"/nope", shares.ErrNotFound},
		{"/photos/.homecloud", ErrReserved},
		{"/photos/.HomeCloud/trash", ErrReserved},
		{"/photos/../docs", pathguard.ErrInvalidPath},
	}
	for _, tt := range tests {
		if _, err := e.svc.List(tt.path, "", 0); !errors.Is(err, tt.want) {
			t.Errorf("List(%q) error = %v, want %v", tt.path, err, tt.want)
		}
	}
}

func TestStat(t *testing.T) {
	e := newEnv(t)
	root, err := e.svc.Stat("/photos")
	if err != nil || root.Name != "Photos" || root.Kind != KindFolder {
		t.Fatalf("Stat share root = %+v, %v", root, err)
	}
	doc, err := e.svc.Stat("/docs/cv.pdf")
	if err != nil || doc.Name != "cv.pdf" || doc.Mime != "application/pdf" || doc.Size != 3 {
		t.Fatalf("Stat file = %+v, %v", doc, err)
	}
}

func TestMkdir(t *testing.T) {
	e := newEnv(t)
	got, err := e.svc.Mkdir("/photos/2026/Kerala")
	if err != nil {
		t.Fatal(err)
	}
	if got.Path != "/photos/2026/Kerala" || got.Kind != KindFolder || !exists(filepath.Join(e.photos, "2026", "Kerala")) {
		t.Fatalf("Mkdir = %+v", got)
	}

	tests := []struct {
		path string
		want error
	}{
		{"/photos/2026/Kerala", ErrExists},
		{"/photos/missing/child", ErrNotFound},
		{"/photos", ErrShareRoot},
		{"/docs/new", ErrReadOnly},
		{"/photos/.homecloud", ErrReserved},
		{"/photos/CON", pathguard.ErrInvalidPath},
	}
	for _, tt := range tests {
		if _, err := e.svc.Mkdir(tt.path); !errors.Is(err, tt.want) {
			t.Errorf("Mkdir(%q) error = %v, want %v", tt.path, err, tt.want)
		}
	}
}

func TestMoveRenamesAndMoves(t *testing.T) {
	e := newEnv(t)
	writeFile(t, filepath.Join(e.photos, "a.jpg"), "a")

	got, err := e.svc.Move("/photos/a.jpg", "/photos/2026/Goa/beach.jpg")
	if err != nil {
		t.Fatal(err)
	}
	if got.Path != "/photos/2026/Goa/beach.jpg" || !exists(filepath.Join(e.photos, "2026", "Goa", "beach.jpg")) || exists(filepath.Join(e.photos, "a.jpg")) {
		t.Fatalf("Move = %+v", got)
	}

	if _, err := e.svc.Move("/photos/2026", "/photos/Years"); err != nil {
		t.Fatalf("rename folder: %v", err)
	}
	if !exists(filepath.Join(e.photos, "Years", "Goa", "beach.jpg")) {
		t.Fatal("folder contents not moved")
	}
}

func TestMoveCaseOnlyRename(t *testing.T) {
	e := newEnv(t)
	writeFile(t, filepath.Join(e.photos, "img.jpg"), "x")
	got, err := e.svc.Move("/photos/img.jpg", "/photos/IMG.jpg")
	if err != nil {
		t.Fatalf("case-only rename: %v", err)
	}
	if got.Name != "IMG.jpg" {
		t.Fatalf("Move = %+v", got)
	}
	list, err := e.svc.List("/photos", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, n := range names(list.Entries) {
		if n == "IMG.jpg" {
			found = true
		}
	}
	if !found {
		t.Fatalf("listing after case rename = %v", names(list.Entries))
	}
}

func TestMoveRefusals(t *testing.T) {
	e := newEnv(t)
	writeFile(t, filepath.Join(e.photos, "a.jpg"), "a")
	writeFile(t, filepath.Join(e.photos, "b.jpg"), "b")

	tests := []struct {
		name, from, to string
		want           error
	}{
		{"overwrite", "/photos/a.jpg", "/photos/b.jpg", ErrExists},
		{"between shares", "/photos/a.jpg", "/docs/a.jpg", ErrCrossShare},
		{"from read-only share", "/docs/cv.pdf", "/docs/cv2.pdf", ErrReadOnly},
		{"share root", "/photos", "/photos/x", ErrShareRoot},
		{"onto share root", "/photos/a.jpg", "/photos", ErrShareRoot},
		{"into itself", "/photos/2026", "/photos/2026/Goa/2026", ErrIntoItself},
		{"missing source", "/photos/nope.jpg", "/photos/x.jpg", ErrNotFound},
		{"missing destination folder", "/photos/a.jpg", "/photos/none/a.jpg", ErrNotFound},
		{"into internal folder", "/photos/a.jpg", "/photos/.homecloud/a.jpg", ErrReserved},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := e.svc.Move(tt.from, tt.to); !errors.Is(err, tt.want) {
				t.Fatalf("Move error = %v, want %v", err, tt.want)
			}
		})
	}
	if data, _ := os.ReadFile(filepath.Join(e.photos, "b.jpg")); string(data) != "b" {
		t.Fatal("b.jpg was overwritten")
	}
}

func TestTrashAndRestore(t *testing.T) {
	e := newEnv(t)
	writeFile(t, filepath.Join(e.photos, "2026", "Goa", "beach.jpg"), "sand")

	items, err := e.svc.Trash([]string{"/photos/2026/Goa/beach.jpg", "/photos/2026/Goa"})
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 2 || items[0].OriginalPath != "/photos/2026/Goa/beach.jpg" || items[0].Size != 4 ||
		items[1].Kind != KindFolder || !items[0].ExpiresAt.Equal(e.clock.Add(30*24*time.Hour)) {
		t.Fatalf("Trash = %+v", items)
	}
	if exists(filepath.Join(e.photos, "2026", "Goa")) {
		t.Fatal("folder still in place after trash")
	}

	listed, err := e.svc.ListTrash()
	if err != nil || len(listed) != 2 {
		t.Fatalf("ListTrash = %+v, %v", listed, err)
	}

	// Restoring the file first recreates its missing parent folder.
	restored, err := e.svc.Restore([]string{items[0].ID})
	if err != nil {
		t.Fatal(err)
	}
	if restored[0].Path != "/photos/2026/Goa/beach.jpg" {
		t.Fatalf("Restore = %+v", restored)
	}
	// The folder now clashes with the recreated one and gets a new name.
	restored, err = e.svc.Restore([]string{items[1].ID})
	if err != nil {
		t.Fatal(err)
	}
	if restored[0].Path != "/photos/2026/Goa (1)" || !exists(filepath.Join(e.photos, "2026", "Goa (1)")) {
		t.Fatalf("Restore folder = %+v", restored)
	}
	if listed, _ := e.svc.ListTrash(); len(listed) != 0 {
		t.Fatalf("trash not empty after restore: %+v", listed)
	}
}

func TestTrashRefusals(t *testing.T) {
	e := newEnv(t)
	tests := []struct {
		paths []string
		want  error
	}{
		{[]string{"/photos"}, ErrShareRoot},
		{[]string{"/docs/cv.pdf"}, ErrReadOnly},
		{[]string{"/photos/missing.jpg"}, ErrNotFound},
		{[]string{"/photos/.homecloud/trash"}, ErrReserved},
	}
	for _, tt := range tests {
		if _, err := e.svc.Trash(tt.paths); !errors.Is(err, tt.want) {
			t.Errorf("Trash(%v) error = %v, want %v", tt.paths, err, tt.want)
		}
	}
}

func TestEmptyTrash(t *testing.T) {
	e := newEnv(t)
	writeFile(t, filepath.Join(e.photos, "a.jpg"), "a")
	writeFile(t, filepath.Join(e.photos, "b.jpg"), "b")
	items, err := e.svc.Trash([]string{"/photos/a.jpg", "/photos/b.jpg"})
	if err != nil {
		t.Fatal(err)
	}

	if n, err := e.svc.EmptyTrash([]string{items[0].ID}); err != nil || n != 1 {
		t.Fatalf("EmptyTrash(one) = %d, %v", n, err)
	}
	if n, err := e.svc.EmptyTrash(nil); err != nil || n != 1 {
		t.Fatalf("EmptyTrash(all) = %d, %v", n, err)
	}
	if listed, _ := e.svc.ListTrash(); len(listed) != 0 {
		t.Fatalf("trash = %+v", listed)
	}
	for _, bad := range []string{"photos", "photos:../../x", "photos:abc", "nope:0123456789abcdef0123456789abcdef"} {
		if _, err := e.svc.EmptyTrash([]string{bad}); err == nil {
			t.Errorf("EmptyTrash(%q) succeeded", bad)
		}
	}
}

func TestPurgeExpired(t *testing.T) {
	e := newEnv(t)
	writeFile(t, filepath.Join(e.photos, "old.jpg"), "o")
	writeFile(t, filepath.Join(e.photos, "new.jpg"), "n")
	if _, err := e.svc.Trash([]string{"/photos/old.jpg"}); err != nil {
		t.Fatal(err)
	}
	e.clock = e.clock.Add(29 * 24 * time.Hour)
	if _, err := e.svc.Trash([]string{"/photos/new.jpg"}); err != nil {
		t.Fatal(err)
	}
	e.clock = e.clock.Add(2 * 24 * time.Hour)

	if n := e.svc.PurgeExpired(); n != 1 {
		t.Fatalf("PurgeExpired = %d, want 1", n)
	}
	listed, _ := e.svc.ListTrash()
	if len(listed) != 1 || listed[0].Name != "new.jpg" {
		t.Fatalf("remaining trash = %+v", listed)
	}
}

func TestPurgeRemovesOrphanedMetadata(t *testing.T) {
	e := newEnv(t)
	writeFile(t, filepath.Join(e.photos, "a.jpg"), "a")
	items, err := e.svc.Trash([]string{"/photos/a.jpg"})
	if err != nil {
		t.Fatal(err)
	}
	_, id, _ := e.svc.parseTrashID(items[0].ID)
	dir := filepath.Join(e.photos, ".homecloud", "trash")
	if err := os.Remove(filepath.Join(dir, id)); err != nil {
		t.Fatal(err)
	}

	if listed, _ := e.svc.ListTrash(); len(listed) != 0 {
		t.Fatalf("orphan listed: %+v", listed)
	}
	if n := e.svc.PurgeExpired(); n != 1 || exists(filepath.Join(dir, id+".json")) {
		t.Fatalf("PurgeExpired = %d, metadata left: %v", n, exists(filepath.Join(dir, id+".json")))
	}
}

func TestOpen(t *testing.T) {
	e := newEnv(t)
	f, info, err := e.svc.Open("/docs/cv.pdf")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if info.Size() != 3 {
		t.Fatalf("size = %d", info.Size())
	}
	if _, _, err := e.svc.Open("/docs"); !errors.Is(err, ErrNotFile) {
		t.Fatalf("Open folder error = %v", err)
	}
	if _, _, err := e.svc.Open("/docs/none.pdf"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Open missing error = %v", err)
	}
}

func TestMoveUnique(t *testing.T) {
	dir := t.TempDir()
	for _, n := range []string{"IMG.jpg", "IMG (1).jpg", ".env"} {
		writeFile(t, filepath.Join(dir, n), "x")
	}
	tests := []struct{ name, want string }{
		{"IMG.jpg", "IMG (2).jpg"},
		{".env", ".env (1)"},
		{"fresh.txt", "fresh.txt"},
	}
	for _, tt := range tests {
		src := filepath.Join(t.TempDir(), "src")
		writeFile(t, src, "y")
		got, err := moveUnique(src, dir, tt.name)
		if err != nil || got != tt.want {
			t.Errorf("moveUnique(%q) = %q, %v; want %q", tt.name, got, err, tt.want)
		}
	}
}

func TestMimeAndInline(t *testing.T) {
	tests := []struct {
		name, mime string
		inline     bool
	}{
		{"a.JPG", "image/jpeg", true},
		{"a.heic", "image/heic", false},
		{"a.svg", "image/svg+xml", false},
		{"a.html", "text/html; charset=utf-8", false},
		{"a.txt", "text/plain; charset=utf-8", true},
		{"a.pdf", "application/pdf", true},
		{"noext", "application/octet-stream", false},
	}
	for _, tt := range tests {
		if got := MimeType(tt.name); got != tt.mime {
			t.Errorf("MimeType(%q) = %q, want %q", tt.name, got, tt.mime)
		}
		if got := InlineSafe(MimeType(tt.name)); got != tt.inline {
			t.Errorf("InlineSafe(%q) = %v, want %v", tt.name, got, tt.inline)
		}
	}
}

func TestSearch(t *testing.T) {
	e := newEnv(t)
	writeFile(t, filepath.Join(e.photos, "2026", "Goa", "Beach-Sunset.jpg"), "x")
	writeFile(t, filepath.Join(e.photos, "beach.txt"), "x")
	writeFile(t, filepath.Join(e.photos, ".homecloud", "trash", "beach-old.jpg"), "x")
	writeFile(t, filepath.Join(e.docs, "beach-plan.pdf"), "x")

	got, err := e.svc.Search(context.Background(), "/photos", "BEACH")
	if err != nil {
		t.Fatal(err)
	}
	paths := []string{}
	for _, en := range got.Entries {
		paths = append(paths, en.Path)
	}
	if !equal(paths, []string{"/photos/2026/Goa/Beach-Sunset.jpg", "/photos/beach.txt"}) || got.Truncated {
		t.Fatalf("search in share = %v (truncated %v)", paths, got.Truncated)
	}

	all, err := e.svc.Search(context.Background(), "/", "beach")
	if err != nil || len(all.Entries) != 3 {
		t.Fatalf("search all shares = %+v, %v", all.Entries, err)
	}

	for _, q := range []string{"", "   ", strings.Repeat("a", 201)} {
		if _, err := e.svc.Search(context.Background(), "/photos", q); !errors.Is(err, ErrBadQuery) {
			t.Errorf("Search(%q) error = %v", q, err)
		}
	}
	if _, err := e.svc.Search(context.Background(), "/photos/.homecloud", "x"); !errors.Is(err, ErrReserved) {
		t.Fatalf("search inside internal folder error = %v", err)
	}
}

func TestSearchCapsResults(t *testing.T) {
	e := newEnv(t)
	for i := range MaxSearchResults + 5 {
		writeFile(t, filepath.Join(e.photos, "many", "img"+strconv.Itoa(i)+".jpg"), "")
	}
	got, err := e.svc.Search(context.Background(), "/photos", "img")
	if err != nil || len(got.Entries) != MaxSearchResults || !got.Truncated {
		t.Fatalf("got %d entries, truncated %v, err %v", len(got.Entries), got.Truncated, err)
	}
}

// TestLargeFolder covers the test plan's 5,000-photo folder: listing stays
// fast and pages cleanly at the 2,000-entry cap.
func TestLargeFolder(t *testing.T) {
	if testing.Short() {
		t.Skip("large folder")
	}
	e := newEnv(t)
	dir := filepath.Join(e.photos, "camera")
	mkdirAll(t, dir)
	for i := range 5000 {
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("IMG_%05d.jpg", i)), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	start := time.Now()
	var total, pages int
	cursor := ""
	for {
		l, err := e.svc.List("/photos/camera", cursor, 0)
		if err != nil {
			t.Fatal(err)
		}
		total += len(l.Entries)
		pages++
		if l.NextCursor == "" {
			break
		}
		cursor = l.NextCursor
	}
	elapsed := time.Since(start)
	if total != 5000 || pages != 3 {
		t.Fatalf("listed %d entries in %d pages", total, pages)
	}
	// Generous bound for slow CI disks; locally this takes well under a second.
	if elapsed > 10*time.Second {
		t.Fatalf("listing 5,000 entries took %v", elapsed)
	}
	t.Logf("listed 5,000 entries in %v", elapsed)
}
