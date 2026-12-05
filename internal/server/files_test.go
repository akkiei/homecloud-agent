package server

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/akkiei/homecloud-agent/internal/files"
	"github.com/akkiei/homecloud-agent/internal/pathguard"
	"github.com/akkiei/homecloud-agent/internal/shares"
)

type fileEnv struct {
	handler http.Handler
	photos  string
}

func newFileEnv(t *testing.T, auth Authenticator) *fileEnv {
	t.Helper()
	base := t.TempDir()
	photos := filepath.Join(base, "Pictures")
	docs := filepath.Join(base, "Docs")
	for _, d := range []string{filepath.Join(photos, "2026"), docs} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	mustWrite(t, filepath.Join(photos, "a.txt"), "0123456789")
	mustWrite(t, filepath.Join(photos, "page.html"), "<script>alert(1)</script>")
	mustWrite(t, filepath.Join(docs, "cv.pdf"), "pdf")

	real := func(p string) string {
		r, err := pathguard.RealPath(p)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	reg := shares.NewRegistry(shares.Policy{}, []shares.Share{
		{ID: "photos", Name: "Photos", Path: real(photos)},
		{ID: "docs", Name: "Docs", Path: real(docs), ReadOnly: true},
	}, func([]shares.Share) error { return nil })
	svc := files.New(reg, discard(), files.Options{TrashRetention: 24 * time.Hour})

	return &fileEnv{
		handler: NewRouter(Options{
			Logger:       discard(),
			AllowedHosts: []string{testHost},
			Files:        svc,
			Auth:         auth,
		}),
		photos: photos,
	}
}

func mustWrite(t *testing.T, p, content string) {
	t.Helper()
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func (e *fileEnv) do(t *testing.T, method, target string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var req *http.Request
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		req = httptest.NewRequest(method, target, bytes.NewReader(data))
		req.Header.Set("Content-Type", "application/json")
	} else {
		req = httptest.NewRequest(method, target, nil)
	}
	rec := httptest.NewRecorder()
	e.handler.ServeHTTP(rec, req)
	return rec
}

func errorCode(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	var body struct {
		Error string `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode error body %q: %v", rec.Body.String(), err)
	}
	return body.Error
}

func TestFileRoutesNeedAnAuthenticator(t *testing.T) {
	e := newFileEnv(t, nil)
	if rec := e.do(t, http.MethodGet, "/api/v1/files?path=/photos", nil); rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404 when no authenticator is set", rec.Code)
	}
}

// denyAll stands in for the M2 authenticator to prove every route is wired
// through it.
type denyAll struct{}

func (denyAll) Bearer(http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		writeError(w, http.StatusUnauthorized, "unauthorized")
	})
}

func (d denyAll) SignedURL(string) func(http.Handler) http.Handler { return d.Bearer }

func TestEveryFileRouteGoesThroughAuth(t *testing.T) {
	e := newFileEnv(t, denyAll{})
	routes := []struct{ method, path string }{
		{http.MethodGet, "/api/v1/shares"},
		{http.MethodGet, "/api/v1/files?path=/"},
		{http.MethodGet, "/api/v1/files/stat?path=/photos"},
		{http.MethodPost, "/api/v1/folders"},
		{http.MethodPost, "/api/v1/files/move"},
		{http.MethodPost, "/api/v1/files/trash"},
		{http.MethodGet, "/api/v1/trash"},
		{http.MethodPost, "/api/v1/trash/restore"},
		{http.MethodPost, "/api/v1/trash/empty"},
		{http.MethodGet, "/api/v1/dl?path=/photos/a.txt"},
	}
	for _, r := range routes {
		if rec := e.do(t, r.method, r.path, map[string]string{}); rec.Code != http.StatusUnauthorized {
			t.Errorf("%s %s: status = %d, want 401", r.method, r.path, rec.Code)
		}
	}
}

func TestListAndStat(t *testing.T) {
	e := newFileEnv(t, InsecureNoAuth{})

	rec := e.do(t, http.MethodGet, "/api/v1/files?path=/photos", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("list status = %d %s", rec.Code, rec.Body.String())
	}
	var listing files.Listing
	if err := json.Unmarshal(rec.Body.Bytes(), &listing); err != nil {
		t.Fatal(err)
	}
	if len(listing.Entries) != 3 || listing.Entries[0].Name != "2026" || listing.Share.ID != "photos" {
		t.Fatalf("listing = %+v", listing)
	}

	rec = e.do(t, http.MethodGet, "/api/v1/shares", nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"readOnly":true`) {
		t.Fatalf("shares = %d %s", rec.Code, rec.Body.String())
	}

	if rec = e.do(t, http.MethodGet, "/api/v1/files/stat?path=/photos/a.txt", nil); rec.Code != http.StatusOK {
		t.Fatalf("stat status = %d", rec.Code)
	}
}

func TestErrorCodes(t *testing.T) {
	e := newFileEnv(t, InsecureNoAuth{})
	tests := []struct {
		name, method, target string
		body                 any
		status               int
		code                 string
	}{
		{"traversal", http.MethodGet, "/api/v1/files?path=/photos/../docs", nil, 400, "invalid_path"},
		{"internal folder", http.MethodGet, "/api/v1/files?path=/photos/.homecloud", nil, 400, "reserved_name"},
		{"unknown share", http.MethodGet, "/api/v1/files?path=/nope", nil, 404, "not_found"},
		{"bad limit", http.MethodGet, "/api/v1/files?path=/photos&limit=x", nil, 400, "bad_request"},
		{"read-only mkdir", http.MethodPost, "/api/v1/folders", map[string]string{"path": "/docs/new"}, 403, "share_read_only"},
		{"read-only trash", http.MethodPost, "/api/v1/files/trash", map[string][]string{"paths": {"/docs/cv.pdf"}}, 403, "share_read_only"},
		{"existing folder", http.MethodPost, "/api/v1/folders", map[string]string{"path": "/photos/2026"}, 409, "already_exists"},
		{"overwrite", http.MethodPost, "/api/v1/files/move", map[string]string{"from": "/photos/a.txt", "to": "/photos/page.html"}, 409, "already_exists"},
		{"cross share", http.MethodPost, "/api/v1/files/move", map[string]string{"from": "/photos/a.txt", "to": "/docs/a.txt"}, 400, "cross_share_move"},
		{"share root", http.MethodPost, "/api/v1/files/trash", map[string][]string{"paths": {"/photos"}}, 400, "share_root"},
		{"missing field", http.MethodPost, "/api/v1/folders", map[string]string{}, 400, "bad_request"},
		{"unknown field", http.MethodPost, "/api/v1/folders", map[string]string{"path": "/photos/x", "extra": "1"}, 400, "bad_request"},
		{"empty batch", http.MethodPost, "/api/v1/files/trash", map[string][]string{"paths": {}}, 400, "bad_request"},
		{"download folder", http.MethodGet, "/api/v1/dl?path=/photos/2026", nil, 400, "not_a_file"},
		{"bad trash id", http.MethodPost, "/api/v1/trash/restore", map[string][]string{"ids": {"photos:../x"}}, 400, "invalid_path"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := e.do(t, tt.method, tt.target, tt.body)
			if rec.Code != tt.status || errorCode(t, rec) != tt.code {
				t.Fatalf("got %d %s, want %d %s", rec.Code, rec.Body.String(), tt.status, tt.code)
			}
		})
	}
}

func TestPostRequiresJSONContentType(t *testing.T) {
	e := newFileEnv(t, InsecureNoAuth{})
	// A cross-site HTML form can only send these content types.
	for _, ct := range []string{"text/plain", "application/x-www-form-urlencoded", ""} {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/folders", strings.NewReader(`{"path":"/photos/x"}`))
		if ct != "" {
			req.Header.Set("Content-Type", ct)
		}
		rec := httptest.NewRecorder()
		e.handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnsupportedMediaType {
			t.Errorf("Content-Type %q: status = %d, want 415", ct, rec.Code)
		}
	}
	if _, err := os.Stat(filepath.Join(e.photos, "x")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("folder created despite wrong content type")
	}
}

func TestTrashRestoreFlow(t *testing.T) {
	e := newFileEnv(t, InsecureNoAuth{})

	rec := e.do(t, http.MethodPost, "/api/v1/files/trash", map[string][]string{"paths": {"/photos/a.txt"}})
	if rec.Code != http.StatusOK {
		t.Fatalf("trash = %d %s", rec.Code, rec.Body.String())
	}
	var trashed struct {
		Trashed []files.TrashItem `json:"trashed"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &trashed); err != nil || len(trashed.Trashed) != 1 {
		t.Fatalf("trash body = %s", rec.Body.String())
	}

	rec = e.do(t, http.MethodPost, "/api/v1/trash/restore", map[string][]string{"ids": {trashed.Trashed[0].ID}})
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"/photos/a.txt"`) {
		t.Fatalf("restore = %d %s", rec.Code, rec.Body.String())
	}
}

func TestTrashBatchIsValidatedBeforeMoving(t *testing.T) {
	e := newFileEnv(t, InsecureNoAuth{})
	rec := e.do(t, http.MethodPost, "/api/v1/files/trash", map[string][]string{"paths": {"/photos/a.txt", "/photos/missing"}})
	// Every path is checked before anything moves, so nothing is trashed.
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d %s", rec.Code, rec.Body.String())
	}
	if _, err := os.Stat(filepath.Join(e.photos, "a.txt")); err != nil {
		t.Fatalf("a.txt trashed despite failed batch validation: %v", err)
	}
}

func TestDownloadSupportsRange(t *testing.T) {
	e := newFileEnv(t, InsecureNoAuth{})
	req := httptest.NewRequest(http.MethodGet, "/api/v1/dl?path=/photos/a.txt", nil)
	req.Header.Set("Range", "bytes=2-5")
	rec := httptest.NewRecorder()
	e.handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusPartialContent || rec.Body.String() != "2345" {
		t.Fatalf("range = %d %q", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Content-Range"); got != "bytes 2-5/10" {
		t.Fatalf("Content-Range = %q", got)
	}
}

func TestDownloadHeaders(t *testing.T) {
	e := newFileEnv(t, InsecureNoAuth{})
	tests := []struct {
		target, disposition, contentType string
	}{
		{"/api/v1/dl?path=/photos/a.txt", "attachment", "text/plain"},
		{"/api/v1/dl?path=/photos/a.txt&inline=1", "inline", "text/plain"},
		// Script-capable types are always downloaded, even with inline=1.
		{"/api/v1/dl?path=/photos/page.html&inline=1", "attachment", "text/html"},
		{"/api/v1/dl?path=/docs/cv.pdf&inline=1", "inline", "application/pdf"},
	}
	for _, tt := range tests {
		rec := e.do(t, http.MethodGet, tt.target, nil)
		h := rec.Header()
		if rec.Code != http.StatusOK ||
			!strings.HasPrefix(h.Get("Content-Disposition"), tt.disposition+";") ||
			!strings.HasPrefix(h.Get("Content-Type"), tt.contentType) ||
			h.Get("X-Content-Type-Options") != "nosniff" {
			t.Errorf("%s: %d %v", tt.target, rec.Code, h)
		}
	}
}

func TestDownloadEncodesUnicodeFilename(t *testing.T) {
	e := newFileEnv(t, InsecureNoAuth{})
	mustWrite(t, filepath.Join(e.photos, "früh 写真.txt"), "x")
	rec := e.do(t, http.MethodGet, "/api/v1/dl?path="+urlEncode("/photos/früh 写真.txt"), nil)
	if got := rec.Header().Get("Content-Disposition"); !strings.Contains(got, "filename*=utf-8''") {
		t.Fatalf("Content-Disposition = %q", got)
	}
}

func urlEncode(s string) string {
	var b strings.Builder
	for _, c := range []byte(s) {
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.IndexByte("/.-_", c) >= 0 {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}
