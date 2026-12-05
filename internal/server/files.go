package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"strconv"

	"github.com/go-chi/chi/v5"

	"github.com/akkiei/homecloud-agent/internal/audit"
	"github.com/akkiei/homecloud-agent/internal/files"
	"github.com/akkiei/homecloud-agent/internal/pathguard"
	"github.com/akkiei/homecloud-agent/internal/shares"
	"github.com/akkiei/homecloud-agent/internal/thumbs"
)

const (
	maxJSONBody   = 64 << 10
	maxBatchItems = 1000
)

func mountFiles(r chi.Router, svc *files.Service, auth Authenticator, th *thumbs.Service, transfers func(http.Handler) http.Handler, auditLog *audit.Log, logger *slog.Logger) {
	h := &fileHandlers{svc: svc, auth: auth, logger: logger, audit: auditLog}
	h.media = &mediaHandlers{files: svc, thumbs: th, auth: auth, logger: logger, fail: h.fail, jobs: map[string]zipJob{}, transfers: transfers}
	mountMedia(r, h.media)

	r.Group(func(r chi.Router) {
		r.Use(auth.Bearer)
		r.Get("/shares", h.shares)
		r.Get("/files", h.list)
		r.Get("/files/stat", h.stat)
		r.Get("/search", h.search)
		r.Post("/folders", h.mkdir)
		r.Post("/files/move", h.move)
		r.Post("/files/trash", h.trash)
		r.Get("/trash", h.listTrash)
		r.Post("/trash/restore", h.restore)
		r.Post("/trash/empty", h.emptyTrash)
	})
	r.With(auth.SignedURL("dl"), transfers).Get("/dl", h.download)
}

type fileHandlers struct {
	svc    *files.Service
	auth   Authenticator
	logger *slog.Logger
	media  *mediaHandlers
	audit  *audit.Log
}

func (h *fileHandlers) shares(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"shares": h.svc.ListShares()})
}

// withLinks adds signed download and preview URLs to file entries. The URLs
// are relative to the agent; the web app prefixes the tunnel URL.
func (h *fileHandlers) withLinks(e files.Entry) files.Entry {
	if e.Kind != files.KindFile {
		return e
	}
	e.DownloadURL = "/api/v1/dl?" + h.auth.SignURL("dl", e.Path)
	if thumb, preview, ok := h.media.thumbLinks(e); ok {
		// Images are previewed as a scaled JPEG, which also covers HEIC.
		e.ThumbURL, e.PreviewURL = thumb, preview
	} else if files.InlineSafe(e.Mime) {
		e.PreviewURL = e.DownloadURL + "&inline=1"
	}
	return e
}

func (h *fileHandlers) withLinksAll(entries []files.Entry) []files.Entry {
	for i := range entries {
		entries[i] = h.withLinks(entries[i])
	}
	return entries
}

func (h *fileHandlers) list(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit := 0
	if raw := q.Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 {
			writeError(w, http.StatusBadRequest, "bad_request")
			return
		}
		limit = n
	}
	listing, err := h.svc.List(q.Get("path"), q.Get("cursor"), limit)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	listing.Entries = h.withLinksAll(listing.Entries)
	writeJSON(w, http.StatusOK, listing)
}

func (h *fileHandlers) stat(w http.ResponseWriter, r *http.Request) {
	e, err := h.svc.Stat(r.URL.Query().Get("path"))
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, h.withLinks(e))
}

func (h *fileHandlers) search(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	res, err := h.svc.Search(r.Context(), q.Get("path"), q.Get("q"))
	if err != nil {
		h.fail(w, r, err)
		return
	}
	res.Entries = h.withLinksAll(res.Entries)
	writeJSON(w, http.StatusOK, res)
}

type pathRequest struct {
	Path string `json:"path"`
}

func (h *fileHandlers) mkdir(w http.ResponseWriter, r *http.Request) {
	var req pathRequest
	if !decodeJSON(w, r, &req) || !requireField(w, req.Path) {
		return
	}
	e, err := h.svc.Mkdir(req.Path)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	h.audit.Record(r.Context(), "mkdir", "path", e.Path)
	writeJSON(w, http.StatusCreated, e)
}

type moveRequest struct {
	From string `json:"from"`
	To   string `json:"to"`
}

func (h *fileHandlers) move(w http.ResponseWriter, r *http.Request) {
	var req moveRequest
	if !decodeJSON(w, r, &req) || !requireField(w, req.From) || !requireField(w, req.To) {
		return
	}
	e, err := h.svc.Move(req.From, req.To)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	h.audit.Record(r.Context(), "move", "from", req.From, "to", e.Path)
	writeJSON(w, http.StatusOK, h.withLinks(e))
}

type pathsRequest struct {
	Paths []string `json:"paths"`
}

func (h *fileHandlers) trash(w http.ResponseWriter, r *http.Request) {
	var req pathsRequest
	if !decodeJSON(w, r, &req) || !requireBatch(w, req.Paths, false) {
		return
	}
	items, err := h.svc.Trash(req.Paths)
	for _, it := range items {
		h.audit.Record(r.Context(), "trash", "path", it.OriginalPath, "id", it.ID)
	}
	if err != nil {
		h.failPartial(w, r, err, "trashed", items)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"trashed": items})
}

func (h *fileHandlers) listTrash(w http.ResponseWriter, r *http.Request) {
	items, err := h.svc.ListTrash()
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

type idsRequest struct {
	IDs []string `json:"ids"`
}

func (h *fileHandlers) restore(w http.ResponseWriter, r *http.Request) {
	var req idsRequest
	if !decodeJSON(w, r, &req) || !requireBatch(w, req.IDs, false) {
		return
	}
	entries, err := h.svc.Restore(req.IDs)
	for _, e := range entries {
		h.audit.Record(r.Context(), "restore", "path", e.Path)
	}
	if err != nil {
		h.failPartial(w, r, err, "restored", h.withLinksAll(entries))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"restored": h.withLinksAll(entries)})
}

// emptyTrash deletes the listed items, or all trash when ids is empty.
func (h *fileHandlers) emptyTrash(w http.ResponseWriter, r *http.Request) {
	var req idsRequest
	if !decodeJSON(w, r, &req) || !requireBatch(w, req.IDs, true) {
		return
	}
	n, err := h.svc.EmptyTrash(req.IDs)
	if n > 0 {
		h.audit.Record(r.Context(), "delete_forever", "count", n, "ids", req.IDs)
	}
	if err != nil {
		h.failPartial(w, r, err, "deleted", n)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"deleted": n})
}

func (h *fileHandlers) download(w http.ResponseWriter, r *http.Request) {
	// SignedURL has already checked that p was signed for "dl".
	f, info, err := h.svc.Open(r.URL.Query().Get("p"))
	if err != nil {
		h.fail(w, r, err)
		return
	}
	defer func() {
		if err := f.Close(); err != nil {
			h.logger.Warn("server: close download", "error", err)
		}
	}()

	contentType := files.MimeType(info.Name())
	inline := r.URL.Query().Get("inline") == "1" && files.InlineSafe(contentType)
	disposition := "attachment"
	if inline {
		disposition = "inline"
	}
	hdr := w.Header()
	hdr.Set("Content-Type", contentType)
	if v := mime.FormatMediaType(disposition, map[string]string{"filename": info.Name()}); v != "" {
		hdr.Set("Content-Disposition", v)
	} else {
		hdr.Set("Content-Disposition", disposition)
	}
	hdr.Set("X-Content-Type-Options", "nosniff")
	hdr.Set("Cache-Control", "private, no-cache")
	if contentType != "application/pdf" {
		// The browser's built-in PDF viewer does not run in a sandbox.
		hdr.Set("Content-Security-Policy", "sandbox; default-src 'none'; img-src 'self'; media-src 'self'")
	}
	// ServeContent handles Range, If-Range and If-Modified-Since, so
	// downloads can resume and media can seek.
	http.ServeContent(w, r, info.Name(), info.ModTime(), f)
}

// decodeJSON requires a JSON content type: a cross-site HTML form cannot
// send one, and a cross-site fetch that does triggers a CORS preflight.
func decodeJSON(w http.ResponseWriter, r *http.Request, dst any) bool {
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/json" {
		writeError(w, http.StatusUnsupportedMediaType, "json_required")
		return false
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxJSONBody))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request")
		return false
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		writeError(w, http.StatusBadRequest, "bad_request")
		return false
	}
	return true
}

func requireField(w http.ResponseWriter, v string) bool {
	if v == "" {
		writeError(w, http.StatusBadRequest, "bad_request")
		return false
	}
	return true
}

func requireBatch(w http.ResponseWriter, items []string, allowEmpty bool) bool {
	if (!allowEmpty && len(items) == 0) || len(items) > maxBatchItems {
		writeError(w, http.StatusBadRequest, "bad_request")
		return false
	}
	return true
}

type apiError struct {
	status int
	code   string
}

// classify maps service errors to fixed API codes. Unknown errors become a
// generic 500 so internal details never reach the client.
func classify(err error) apiError {
	switch {
	case errors.Is(err, pathguard.ErrInvalidPath), errors.Is(err, files.ErrBadCursor),
		errors.Is(err, files.ErrBadTrashID), errors.Is(err, files.ErrBadQuery):
		return apiError{http.StatusBadRequest, "invalid_path"}
	case errors.Is(err, files.ErrReserved):
		return apiError{http.StatusBadRequest, "reserved_name"}
	case errors.Is(err, files.ErrNotFolder):
		return apiError{http.StatusBadRequest, "not_a_folder"}
	case errors.Is(err, files.ErrNotFile):
		return apiError{http.StatusBadRequest, "not_a_file"}
	case errors.Is(err, files.ErrCrossShare):
		return apiError{http.StatusBadRequest, "cross_share_move"}
	case errors.Is(err, files.ErrIntoItself):
		return apiError{http.StatusBadRequest, "move_into_itself"}
	case errors.Is(err, files.ErrShareRoot):
		return apiError{http.StatusBadRequest, "share_root"}
	case errors.Is(err, files.ErrReadOnly):
		return apiError{http.StatusForbidden, "share_read_only"}
	case errors.Is(err, pathguard.ErrOutsideRoot):
		return apiError{http.StatusForbidden, "path_not_allowed"}
	case errors.Is(err, files.ErrNotFound), errors.Is(err, shares.ErrNotFound):
		return apiError{http.StatusNotFound, "not_found"}
	case errors.Is(err, files.ErrExists):
		return apiError{http.StatusConflict, "already_exists"}
	case errors.Is(err, pathguard.ErrRootUnavailable):
		return apiError{http.StatusServiceUnavailable, "share_unavailable"}
	}
	return apiError{http.StatusInternalServerError, "internal_error"}
}

func (h *fileHandlers) fail(w http.ResponseWriter, r *http.Request, err error) {
	e := h.logError(r, err)
	writeError(w, e.status, e.code)
}

// failPartial reports an error from a batch together with the items that
// were already processed, so the UI can update them.
func (h *fileHandlers) failPartial(w http.ResponseWriter, r *http.Request, err error, key string, done any) {
	e := h.logError(r, err)
	writeJSON(w, e.status, map[string]any{"error": e.code, key: done})
}

func (h *fileHandlers) logError(r *http.Request, err error) apiError {
	e := classify(err)
	if e.status >= http.StatusInternalServerError {
		h.logger.Error("server: file request failed", "method", r.Method, "path", r.URL.Path, "error", err)
	} else {
		h.logger.Info("server: file request refused", "method", r.Method, "path", r.URL.Path, "code", e.code,
			"detail", fmt.Sprint(err))
	}
	return e
}
