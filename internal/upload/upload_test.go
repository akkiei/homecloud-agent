package upload

import (
	"encoding/base64"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/akkiei/homecloud-agent/internal/audit"
	"github.com/akkiei/homecloud-agent/internal/files"
	"github.com/akkiei/homecloud-agent/internal/pathguard"
	"github.com/akkiei/homecloud-agent/internal/shares"
)

type env struct {
	srv    *httptest.Server
	photos string
	m      *Manager
}

func newEnv(t *testing.T, limits files.UploadLimits) *env {
	t.Helper()
	base := t.TempDir()
	photos, docs := filepath.Join(base, "Pictures"), filepath.Join(base, "Docs")
	for _, d := range []string{filepath.Join(photos, "2026"), docs} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	real := func(p string) string {
		r, err := pathguard.RealPath(p)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	reg := shares.NewRegistry(shares.Policy{}, []shares.Share{
		{ID: "photos", Name: "Photos", Path: real(photos)},
		{ID: "docs", Name: "Docs", Path: real(docs), ReadOnly: true},
	}, func([]shares.Share) error { return nil })
	m := New(files.New(reg, logger, files.Options{}), limits, logger, audit.Discard())
	srv := httptest.NewServer(m)
	t.Cleanup(srv.Close)
	return &env{srv: srv, photos: real(photos), m: m}
}

func meta(kv ...string) string {
	var parts []string
	for i := 0; i < len(kv); i += 2 {
		parts = append(parts, kv[i]+" "+base64.StdEncoding.EncodeToString([]byte(kv[i+1])))
	}
	return strings.Join(parts, ",")
}

func (e *env) create(t *testing.T, share string, size int, metadata string) *http.Response {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, e.srv.URL+Prefix+share+"/", nil)
	req.Header.Set("Tus-Resumable", "1.0.0")
	req.Header.Set("Upload-Length", strconv.Itoa(size))
	req.Header.Set("Upload-Metadata", metadata)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	return res
}

func (e *env) patch(t *testing.T, location string, offset int, chunk string) *http.Response {
	t.Helper()
	if strings.HasPrefix(location, "/") {
		location = e.srv.URL + location
	}
	req, _ := http.NewRequest(http.MethodPatch, location, strings.NewReader(chunk))
	req.Header.Set("Tus-Resumable", "1.0.0")
	req.Header.Set("Upload-Offset", strconv.Itoa(offset))
	req.Header.Set("Content-Type", "application/offset+octet-stream")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	return res
}

func (e *env) head(t *testing.T, location string) int {
	t.Helper()
	if strings.HasPrefix(location, "/") {
		location = e.srv.URL + location
	}
	req, _ := http.NewRequest(http.MethodHead, location, nil)
	req.Header.Set("Tus-Resumable", "1.0.0")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	n, _ := strconv.Atoi(res.Header.Get("Upload-Offset"))
	return n
}

var bigLimits = files.UploadLimits{MaxBytes: 1 << 30}

func TestResumableUploadLandsWithModifiedTime(t *testing.T) {
	e := newEnv(t, bigLimits)
	modified := time.Date(2024, 3, 1, 10, 0, 0, 0, time.UTC)
	res := e.create(t, "photos", 11, meta("dir", "/photos/2026", "filename", "beach.jpg", "modified", strconv.FormatInt(modified.UnixMilli(), 10)))
	if res.StatusCode != http.StatusCreated {
		t.Fatalf("create status = %d", res.StatusCode)
	}
	loc := res.Header.Get("Location")

	// First chunk, then the client "reconnects" and asks where to resume.
	if r := e.patch(t, loc, 0, "hello "); r.StatusCode != http.StatusNoContent {
		t.Fatalf("patch 1 status = %d", r.StatusCode)
	}
	off := e.head(t, loc)
	if off != 6 {
		t.Fatalf("resume offset = %d, want 6", off)
	}
	final := e.patch(t, loc, off, "world")
	if final.StatusCode != http.StatusNoContent {
		t.Fatalf("patch 2 status = %d", final.StatusCode)
	}
	if got := final.Header.Get(FinalPathHeader); got != "/photos/2026/beach.jpg" {
		t.Fatalf("final path header = %q", got)
	}

	p := filepath.Join(e.photos, "2026", "beach.jpg")
	data, err := os.ReadFile(p)
	if err != nil || string(data) != "hello world" {
		t.Fatalf("file = %q, %v", data, err)
	}
	st, _ := os.Stat(p)
	if !st.ModTime().Equal(modified) {
		t.Fatalf("mtime = %v, want %v", st.ModTime(), modified)
	}
	left, _ := filepath.Glob(filepath.Join(e.photos, ".homecloud", "uploads-tmp", "*"))
	if len(left) != 0 {
		t.Fatalf("temp files left: %v", left)
	}
}

func TestNameClashGetsSuffix(t *testing.T) {
	e := newEnv(t, bigLimits)
	if err := os.WriteFile(filepath.Join(e.photos, "2026", "a.jpg"), []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	res := e.create(t, "photos", 3, meta("dir", "/photos/2026", "filename", "a.jpg"))
	final := e.patch(t, res.Header.Get("Location"), 0, "new")
	if got := final.Header.Get(FinalPathHeader); got != "/photos/2026/a (1).jpg" {
		t.Fatalf("final path = %q", got)
	}
	if old, _ := os.ReadFile(filepath.Join(e.photos, "2026", "a.jpg")); string(old) != "old" {
		t.Fatal("existing file was overwritten")
	}
}

func TestCreateRefusals(t *testing.T) {
	e := newEnv(t, files.UploadLimits{MaxBytes: 100})
	tests := []struct {
		name, share, metadata string
		size, want            int
	}{
		{"read-only share", "docs", meta("dir", "/docs", "filename", "x.txt"), 1, http.StatusForbidden},
		{"too large", "photos", meta("dir", "/photos", "filename", "big.bin"), 101, http.StatusRequestEntityTooLarge},
		{"folder in another share", "photos", meta("dir", "/docs", "filename", "x.txt"), 1, http.StatusBadRequest},
		{"missing folder", "photos", meta("dir", "/photos/none", "filename", "x.txt"), 1, http.StatusNotFound},
		{"reserved name", "photos", meta("dir", "/photos", "filename", "CON.txt"), 1, http.StatusBadRequest},
		{"slash in name", "photos", meta("dir", "/photos", "filename", "../x.txt"), 1, http.StatusBadRequest},
		{"internal folder", "photos", meta("dir", "/photos/.homecloud", "filename", "x.txt"), 1, http.StatusBadRequest},
		{"unknown share", "nope", meta("dir", "/nope", "filename", "x.txt"), 1, http.StatusNotFound},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if res := e.create(t, tt.share, tt.size, tt.metadata); res.StatusCode != tt.want {
				t.Fatalf("status = %d, want %d", res.StatusCode, tt.want)
			}
		})
	}
}

func TestRefusesWhenSpaceWouldDropBelowMinimum(t *testing.T) {
	e := newEnv(t, files.UploadLimits{MaxBytes: 1 << 40, MinFreeBytes: 1 << 62})
	if res := e.create(t, "photos", 1, meta("dir", "/photos", "filename", "x")); res.StatusCode != http.StatusInsufficientStorage {
		t.Fatalf("status = %d, want 507", res.StatusCode)
	}
}

func TestCleanStaleRemovesOldUploads(t *testing.T) {
	e := newEnv(t, bigLimits)
	res := e.create(t, "photos", 10, meta("dir", "/photos", "filename", "x.bin"))
	if res.StatusCode != http.StatusCreated {
		t.Fatalf("create = %d", res.StatusCode)
	}
	tmp := filepath.Join(e.photos, ".homecloud", "uploads-tmp")
	infos, _ := filepath.Glob(filepath.Join(tmp, "*.info"))
	if len(infos) != 1 {
		t.Fatalf("info files = %v", infos)
	}
	if n := e.m.CleanStale(time.Hour); n != 0 {
		t.Fatalf("fresh upload removed")
	}
	old := time.Now().Add(-49 * time.Hour)
	if err := os.Chtimes(infos[0], old, old); err != nil {
		t.Fatal(err)
	}
	if n := e.m.CleanStale(StaleAfter); n != 1 {
		t.Fatalf("CleanStale = %d, want 1", n)
	}
	if left, _ := filepath.Glob(filepath.Join(tmp, "*")); len(left) != 0 {
		t.Fatalf("left behind: %v", left)
	}
}
