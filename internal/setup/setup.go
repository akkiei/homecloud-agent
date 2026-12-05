// Package setup serves the local page for pairing and managing shared
// folders. It is reachable only on the loopback address: it can change what
// the laptop shares, so it must never be exposed through the tunnel.
package setup

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/akkiei/homecloud-agent/internal/shares"
)

//go:embed static
var static embed.FS

// TokenHeader carries the per-open token on every API call.
const TokenHeader = "X-Setup-Token"

const tokenLifetime = 2 * time.Hour

type ShareState struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Path      string `json:"path"`
	ReadOnly  bool   `json:"readOnly"`
	Available bool   `json:"available"`
	// Rejected explains why a stored share is not served.
	Rejected string `json:"rejected,omitempty"`
}

type State struct {
	Version       string       `json:"version"`
	Paired        bool         `json:"paired"`
	SiteURL       string       `json:"siteUrl"`
	TunnelURL     string       `json:"tunnelUrl"`
	HeartbeatOK   bool         `json:"heartbeatOk"`
	PublicHealthy *bool        `json:"publicHealthy"`
	Paused        bool         `json:"paused"`
	Shares        []ShareState `json:"shares"`
	Options       Options      `json:"options"`
	DefaultFolder string       `json:"defaultFolder"`
	IsWindows     bool         `json:"isWindows"`
}

type Options struct {
	StartWithWindows bool   `json:"startWithWindows"`
	KeepAwake        string `json:"keepAwake"`
}

// Backend is the running agent as the setup page sees it.
type Backend interface {
	State(ctx context.Context) State
	AddShare(name, path string, readOnly bool) (shares.Share, error)
	UpdateShare(id, name string, readOnly bool) (shares.Share, error)
	RemoveShare(id string) error
	Pair(ctx context.Context, siteURL, code string) error
	SetOptions(o Options) error
	// BrowseFolder opens the native folder picker and returns "" when the
	// user cancels it.
	BrowseFolder(ctx context.Context) (string, error)
	OpenPowerSettings() error
}

type Handler struct {
	backend Backend
	hosts   map[string]bool
	origins map[string]bool
	logger  *slog.Logger
	mux     *http.ServeMux

	mu     sync.Mutex
	tokens map[string]time.Time
}

// New serves the page for the given port. Only requests addressed to the
// loopback host on that port are answered.
func New(backend Backend, port string, logger *slog.Logger) *Handler {
	h := &Handler{
		backend: backend,
		hosts:   map[string]bool{"127.0.0.1:" + port: true, "localhost:" + port: true},
		origins: map[string]bool{"http://127.0.0.1:" + port: true, "http://localhost:" + port: true},
		logger:  logger,
		tokens:  map[string]time.Time{},
		mux:     http.NewServeMux(),
	}
	files, err := fs.Sub(static, "static")
	if err != nil {
		panic(err) // embedded at build time; cannot fail at runtime
	}
	h.mux.Handle("GET /setup/", http.StripPrefix("/setup/", http.FileServerFS(files)))
	h.mux.HandleFunc("GET /setup/api/state", h.api(h.state))
	h.mux.HandleFunc("POST /setup/api/shares", h.api(h.addShare))
	h.mux.HandleFunc("PATCH /setup/api/shares/{id}", h.api(h.updateShare))
	h.mux.HandleFunc("DELETE /setup/api/shares/{id}", h.api(h.removeShare))
	h.mux.HandleFunc("POST /setup/api/pair", h.api(h.pair))
	h.mux.HandleFunc("POST /setup/api/options", h.api(h.options))
	h.mux.HandleFunc("POST /setup/api/browse", h.api(h.browse))
	h.mux.HandleFunc("POST /setup/api/power-settings", h.api(h.powerSettings))
	return h
}

// NewToken returns a fresh token for opening the page.
func (h *Handler) NewToken() string {
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		panic(err) // crypto/rand does not fail on supported platforms
	}
	t := hex.EncodeToString(b)
	now := time.Now()
	h.mu.Lock()
	for k, exp := range h.tokens {
		if now.After(exp) {
			delete(h.tokens, k)
		}
	}
	h.tokens[t] = now.Add(tokenLifetime)
	h.mu.Unlock()
	return t
}

// PageURL is what the tray and first run open in the browser. The token is
// in the fragment, so it never reaches a server log or a Referer header.
func (h *Handler) PageURL(port string) string {
	return "http://127.0.0.1:" + port + "/setup/#t=" + h.NewToken()
}

func (h *Handler) validToken(t string) bool {
	if t == "" {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	for k, exp := range h.tokens {
		if subtle.ConstantTimeCompare([]byte(k), []byte(t)) == 1 && time.Now().Before(exp) {
			return true
		}
	}
	return false
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// DNS rebinding: a page on another site that resolves to 127.0.0.1
	// still sends its own Host name.
	if !h.hosts[strings.ToLower(r.Host)] {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "not_found"})
		return
	}
	if o := r.Header.Get("Origin"); o != "" && !h.origins[o] {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "origin_not_allowed"})
		return
	}
	hdr := w.Header()
	hdr.Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self' data:; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'")
	hdr.Set("X-Content-Type-Options", "nosniff")
	hdr.Set("Referrer-Policy", "no-referrer")
	hdr.Set("Cache-Control", "no-store")
	if r.URL.Path == "/setup" {
		http.Redirect(w, r, "/setup/", http.StatusFound)
		return
	}
	h.mux.ServeHTTP(w, r)
}

type apiFunc func(w http.ResponseWriter, r *http.Request) (any, error)

func (h *Handler) api(fn apiFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !h.validToken(r.Header.Get(TokenHeader)) {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "token_required"})
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodDelete && !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
			writeJSON(w, http.StatusUnsupportedMediaType, map[string]string{"error": "json_required"})
			return
		}
		out, err := fn(w, r)
		if err != nil {
			status, msg := describe(err)
			if status >= 500 {
				h.logger.Error("setup: request failed", "path", r.URL.Path, "error", err)
			}
			writeJSON(w, status, map[string]string{"error": msg})
			return
		}
		writeJSON(w, http.StatusOK, out)
	}
}

func decode(r *http.Request, dst any) error {
	dec := json.NewDecoder(http.MaxBytesReader(nil, r.Body, 16<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return errBadRequest
	}
	return nil
}

var errBadRequest = errors.New("setup: bad request")

func (h *Handler) state(_ http.ResponseWriter, r *http.Request) (any, error) {
	return h.backend.State(r.Context()), nil
}

type shareRequest struct {
	Name     string `json:"name"`
	Path     string `json:"path"`
	ReadOnly bool   `json:"readOnly"`
}

func (h *Handler) addShare(_ http.ResponseWriter, r *http.Request) (any, error) {
	var req shareRequest
	if err := decode(r, &req); err != nil {
		return nil, err
	}
	return h.backend.AddShare(req.Name, req.Path, req.ReadOnly)
}

func (h *Handler) updateShare(_ http.ResponseWriter, r *http.Request) (any, error) {
	var req shareRequest
	if err := decode(r, &req); err != nil {
		return nil, err
	}
	return h.backend.UpdateShare(r.PathValue("id"), req.Name, req.ReadOnly)
}

func (h *Handler) removeShare(_ http.ResponseWriter, r *http.Request) (any, error) {
	return map[string]bool{"ok": true}, h.backend.RemoveShare(r.PathValue("id"))
}

type pairRequest struct {
	SiteURL string `json:"siteUrl"`
	Code    string `json:"code"`
}

func (h *Handler) pair(_ http.ResponseWriter, r *http.Request) (any, error) {
	var req pairRequest
	if err := decode(r, &req); err != nil {
		return nil, err
	}
	return map[string]bool{"ok": true}, h.backend.Pair(r.Context(), req.SiteURL, req.Code)
}

func (h *Handler) options(_ http.ResponseWriter, r *http.Request) (any, error) {
	var o Options
	if err := decode(r, &o); err != nil {
		return nil, err
	}
	return map[string]bool{"ok": true}, h.backend.SetOptions(o)
}

func (h *Handler) browse(_ http.ResponseWriter, r *http.Request) (any, error) {
	p, err := h.backend.BrowseFolder(r.Context())
	return map[string]string{"path": p}, err
}

func (h *Handler) powerSettings(_ http.ResponseWriter, _ *http.Request) (any, error) {
	return map[string]bool{"ok": true}, h.backend.OpenPowerSettings()
}

// describe turns errors into the messages the page shows. The page is local
// to the owner's laptop, so it can be specific about why a folder was refused.
func describe(err error) (int, string) {
	switch {
	case errors.Is(err, errBadRequest):
		return http.StatusBadRequest, "The request was not understood."
	case errors.Is(err, shares.ErrInvalidName):
		return http.StatusBadRequest, "Give the folder a name of 1–64 characters."
	case errors.Is(err, shares.ErrDuplicateName):
		return http.StatusConflict, "Another shared folder already has that name."
	case errors.Is(err, shares.ErrInvalidPath):
		return http.StatusBadRequest, `Enter the full path, such as D:\Pictures.`
	case errors.Is(err, shares.ErrNotFolder):
		return http.StatusBadRequest, "That folder does not exist."
	case errors.Is(err, shares.ErrDriveRoot):
		return http.StatusBadRequest, `A whole drive can't be shared. Choose a folder on it, such as D:\Pictures.`
	case errors.Is(err, shares.ErrBlocked):
		return http.StatusBadRequest, "That is a system or app folder, or contains one. Choose a folder with your own files."
	case errors.Is(err, shares.ErrNetworkPath):
		return http.StatusBadRequest, "Network folders can't be shared."
	case errors.Is(err, shares.ErrOverlap):
		return http.StatusConflict, "That folder is inside another shared folder, or contains one."
	case errors.Is(err, shares.ErrNotFound):
		return http.StatusNotFound, "That shared folder no longer exists."
	case errors.Is(err, ErrPairCode):
		return http.StatusBadRequest, "That code is wrong or has expired. Create a new one on the site."
	case errors.Is(err, ErrSiteURL):
		return http.StatusBadRequest, "Enter your site's address, such as https://homecloud-you.vercel.app."
	case errors.Is(err, ErrUnsupported):
		return http.StatusNotImplemented, "Not available on this computer."
	}
	return http.StatusInternalServerError, "Something went wrong. Check the agent log for details."
}

var (
	ErrPairCode    = errors.New("setup: pairing code rejected")
	ErrSiteURL     = errors.New("setup: invalid site URL")
	ErrUnsupported = errors.New("setup: unsupported on this OS")
)

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v) // client went away; nothing to do
}
