package setup

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/akkiei/homecloud-agent/internal/shares"
)

type fakeBackend struct {
	added   []string
	paired  string
	options Options
}

func (f *fakeBackend) State(context.Context) State {
	return State{Version: "test", Shares: []ShareState{}, Options: f.options}
}
func (f *fakeBackend) AddShare(name, path string, ro bool) (shares.Share, error) {
	if path == `C:\Windows` {
		return shares.Share{}, shares.ErrBlocked
	}
	f.added = append(f.added, name)
	return shares.Share{ID: "x", Name: name, Path: path, ReadOnly: ro}, nil
}
func (f *fakeBackend) UpdateShare(id, name string, ro bool) (shares.Share, error) {
	return shares.Share{ID: id, Name: name, ReadOnly: ro}, nil
}
func (f *fakeBackend) RemoveShare(string) error { return nil }
func (f *fakeBackend) Pair(_ context.Context, site, code string) error {
	if code != "ABCD2345" {
		return ErrPairCode
	}
	f.paired = site
	return nil
}
func (f *fakeBackend) SetOptions(o Options) error                   { f.options = o; return nil }
func (f *fakeBackend) BrowseFolder(context.Context) (string, error) { return "", nil }
func (f *fakeBackend) OpenPowerSettings() error                     { return ErrUnsupported }

func newHandler() (*Handler, *fakeBackend) {
	b := &fakeBackend{}
	return New(b, "8787", slog.New(slog.NewTextHandler(io.Discard, nil))), b
}

type req struct {
	method, path, host, origin, token, body string
}

func (h *Handler) do(r req) *httptest.ResponseRecorder {
	var body io.Reader
	if r.body != "" {
		body = strings.NewReader(r.body)
	}
	hr := httptest.NewRequest(r.method, r.path, body)
	hr.Host = r.host
	if r.host == "" {
		hr.Host = "127.0.0.1:8787"
	}
	if r.origin != "" {
		hr.Header.Set("Origin", r.origin)
	}
	if r.token != "" {
		hr.Header.Set(TokenHeader, r.token)
	}
	if r.body != "" {
		hr.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, hr)
	return rec
}

func TestPageIsServedOnLoopbackOnly(t *testing.T) {
	h, _ := newHandler()
	ok := h.do(req{method: "GET", path: "/setup/"})
	if ok.Code != http.StatusOK || !strings.Contains(ok.Body.String(), "HomeCloud on this laptop") {
		t.Fatalf("page = %d", ok.Code)
	}
	if csp := ok.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "script-src 'self'") || !strings.Contains(csp, "frame-ancestors 'none'") {
		t.Fatalf("CSP = %q", csp)
	}
	for _, host := range []string{"bright-fox.trycloudflare.com", "evil.example:8787", "127.0.0.1:9999"} {
		if rec := h.do(req{method: "GET", path: "/setup/", host: host}); rec.Code != http.StatusNotFound {
			t.Errorf("host %s: status %d, want 404", host, rec.Code)
		}
	}
}

func TestAPIRequiresTokenAndLocalOrigin(t *testing.T) {
	h, b := newHandler()
	tok := h.NewToken()
	body := `{"name":"Photos","path":"D:\\Pictures","readOnly":false}`

	tests := []struct {
		name string
		r    req
		want int
	}{
		{"no token", req{method: "POST", path: "/setup/api/shares", body: body}, http.StatusUnauthorized},
		{"wrong token", req{method: "POST", path: "/setup/api/shares", body: body, token: strings.Repeat("0", 48)}, http.StatusUnauthorized},
		{"foreign origin", req{method: "POST", path: "/setup/api/shares", body: body, token: tok, origin: "https://evil.example"}, http.StatusForbidden},
		{"tunnel host", req{method: "POST", path: "/setup/api/shares", body: body, token: tok, host: "x.trycloudflare.com"}, http.StatusNotFound},
		{"ok", req{method: "POST", path: "/setup/api/shares", body: body, token: tok, origin: "http://127.0.0.1:8787"}, http.StatusOK},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if rec := h.do(tt.r); rec.Code != tt.want {
				t.Fatalf("status = %d, want %d (%s)", rec.Code, tt.want, rec.Body.String())
			}
		})
	}
	if len(b.added) != 1 {
		t.Fatalf("shares added = %v, want exactly one", b.added)
	}
}

func TestFormPostsAreRefused(t *testing.T) {
	h, _ := newHandler()
	r := httptest.NewRequest("POST", "/setup/api/shares", strings.NewReader("name=x"))
	r.Host = "127.0.0.1:8787"
	r.Header.Set(TokenHeader, h.NewToken())
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	if rec.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("status = %d", rec.Code)
	}
}

func TestFriendlyErrors(t *testing.T) {
	h, b := newHandler()
	tok := h.NewToken()
	rec := h.do(req{method: "POST", path: "/setup/api/shares", token: tok, body: `{"name":"Win","path":"C:\\Windows"}`})
	var body map[string]string
	_ = json.Unmarshal(rec.Body.Bytes(), &body)
	if rec.Code != http.StatusBadRequest || !strings.Contains(body["error"], "system or app folder") {
		t.Fatalf("blocked folder = %d %v", rec.Code, body)
	}

	rec = h.do(req{method: "POST", path: "/setup/api/pair", token: tok, body: `{"siteUrl":"https://x.vercel.app","code":"WRONG"}`})
	if rec.Code != http.StatusBadRequest || b.paired != "" {
		t.Fatalf("bad code = %d", rec.Code)
	}
	rec = h.do(req{method: "POST", path: "/setup/api/pair", token: tok, body: `{"siteUrl":"https://x.vercel.app","code":"ABCD2345"}`})
	if rec.Code != http.StatusOK || b.paired != "https://x.vercel.app" {
		t.Fatalf("pair = %d", rec.Code)
	}
}

func TestPageURLKeepsTokenInFragment(t *testing.T) {
	h, _ := newHandler()
	u := h.PageURL("8787")
	if !strings.HasPrefix(u, "http://127.0.0.1:8787/setup/#t=") {
		t.Fatalf("PageURL = %q", u)
	}
	tok := strings.TrimPrefix(u, "http://127.0.0.1:8787/setup/#t=")
	if rec := h.do(req{method: "GET", path: "/setup/api/state", token: tok}); rec.Code != http.StatusOK {
		t.Fatalf("token from PageURL refused: %d", rec.Code)
	}
}
