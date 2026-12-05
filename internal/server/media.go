package server

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"log/slog"
	"mime"
	"net/http"
	"os"
	"strconv"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/akkiei/homecloud-agent/internal/auth"
	"github.com/akkiei/homecloud-agent/internal/files"
	"github.com/akkiei/homecloud-agent/internal/thumbs"
)

const (
	thumbGridSize    = 256
	thumbPreviewSize = 2048
	zipJobLifetime   = auth.URLLifetime
)

type mediaHandlers struct {
	files  *files.Service
	thumbs *thumbs.Service // nil disables thumbnails
	auth   Authenticator
	logger *slog.Logger
	fail   func(http.ResponseWriter, *http.Request, error)

	transfers func(http.Handler) http.Handler

	mu   sync.Mutex
	jobs map[string]zipJob
}

type zipJob struct {
	paths   []string
	name    string
	expires time.Time
}

func mountMedia(r chi.Router, h *mediaHandlers) {
	r.With(h.auth.SignedURL("thumb")).Get("/thumb", h.thumb)
	r.With(h.auth.Bearer).Post("/zip/sign", h.signZip)
	r.With(h.auth.SignedURL("zip"), h.transfers).Get("/zip", h.zip)
}

// thumbLinks returns the grid thumbnail and full-screen preview URLs for
// files the thumbnail service can render.
func (h *mediaHandlers) thumbLinks(e files.Entry) (thumb, preview string, ok bool) {
	if h.thumbs == nil || !h.thumbs.Supports(e.Name) {
		return "", "", false
	}
	base := "/api/v1/thumb?" + h.auth.SignURL("thumb", e.Path)
	return base + "&s=" + strconv.Itoa(thumbGridSize), base + "&s=" + strconv.Itoa(thumbPreviewSize), true
}

func (h *mediaHandlers) thumb(w http.ResponseWriter, r *http.Request) {
	if h.thumbs == nil {
		writeError(w, http.StatusNotFound, "not_found")
		return
	}
	size, err := strconv.Atoi(r.URL.Query().Get("s"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request")
		return
	}
	loc, err := h.files.LocateFile(r.URL.Query().Get("p"))
	if err != nil {
		h.fail(w, r, err)
		return
	}
	out, err := h.thumbs.Get(r.Context(), loc.ShareID+"|"+loc.Path, loc.Abs, loc.Info, size)
	switch {
	case errors.Is(err, thumbs.ErrBadSize):
		writeError(w, http.StatusBadRequest, "bad_request")
		return
	case errors.Is(err, thumbs.ErrUnsupported):
		writeError(w, http.StatusUnsupportedMediaType, "unsupported")
		return
	case err != nil:
		h.logger.Warn("server: thumbnail failed", "path", loc.Path, "error", err)
		writeError(w, http.StatusUnprocessableEntity, "thumbnail_failed")
		return
	}
	f, err := os.Open(out)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		h.fail(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "image/jpeg")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "private, max-age=600")
	http.ServeContent(w, r, "", st.ModTime(), f)
}

type zipRequest struct {
	Paths []string `json:"paths"`
	Name  string   `json:"name"`
}

// signZip remembers a selection for a short time and returns a signed link
// that a plain <a href> download can use.
func (h *mediaHandlers) signZip(w http.ResponseWriter, r *http.Request) {
	var req zipRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	if err := h.files.CheckZip(req.Paths); err != nil {
		h.fail(w, r, err)
		return
	}
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		h.fail(w, r, err)
		return
	}
	id := hex.EncodeToString(b)
	name := req.Name
	if name == "" || len(name) > 100 {
		name = "HomeCloud"
	}
	now := time.Now()
	h.mu.Lock()
	for k, j := range h.jobs {
		if now.After(j.expires) {
			delete(h.jobs, k)
		}
	}
	h.jobs[id] = zipJob{paths: req.Paths, name: name, expires: now.Add(zipJobLifetime)}
	h.mu.Unlock()
	writeJSON(w, http.StatusOK, map[string]string{"url": "/api/v1/zip?" + h.auth.SignURL("zip", id)})
}

func (h *mediaHandlers) zip(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("p")
	h.mu.Lock()
	job, ok := h.jobs[id]
	h.mu.Unlock()
	if !ok || time.Now().After(job.expires) {
		writeError(w, http.StatusNotFound, "not_found")
		return
	}
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": job.name + ".zip"}))
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "no-store")
	if err := h.files.WriteZip(r.Context(), job.paths, w); err != nil {
		// Headers are sent; the client sees a truncated download.
		h.logger.Warn("server: zip stopped", "error", err)
	}
}
