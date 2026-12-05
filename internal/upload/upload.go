// Package upload serves resumable tus uploads, one tusd handler per share.
package upload

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/tus/tusd/v2/pkg/filestore"
	"github.com/tus/tusd/v2/pkg/handler"
	"github.com/tus/tusd/v2/pkg/memorylocker"
	xslog "golang.org/x/exp/slog"

	"github.com/akkiei/homecloud-agent/internal/audit"
	"github.com/akkiei/homecloud-agent/internal/files"
	"github.com/akkiei/homecloud-agent/internal/pathguard"
	"github.com/akkiei/homecloud-agent/internal/shares"
)

// Prefix is where uploads are mounted; the share id follows it.
const Prefix = "/api/v1/uploads/"

// StaleAfter is how long an unfinished upload is kept.
const StaleAfter = 48 * time.Hour

// FinalPathHeader tells the client where the finished file ended up, which
// differs from the requested name after a name clash.
const FinalPathHeader = "Upload-Final-Path"

type Manager struct {
	files  *files.Service
	limits files.UploadLimits
	logger *slog.Logger
	audit  *audit.Log

	mu       sync.Mutex
	handlers map[string]http.Handler
}

func New(svc *files.Service, limits files.UploadLimits, logger *slog.Logger, auditLog *audit.Log) *Manager {
	return &Manager{files: svc, limits: limits, logger: logger, audit: auditLog, handlers: map[string]http.Handler{}}
}

func (m *Manager) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	rest := strings.TrimPrefix(r.URL.Path, Prefix)
	shareID, _, _ := strings.Cut(rest, "/")
	if shareID == "" {
		writeError(w, http.StatusNotFound, "not_found")
		return
	}
	h, err := m.handlerFor(shareID)
	if err != nil {
		if errors.Is(err, files.ErrNotFound) {
			writeError(w, http.StatusNotFound, "not_found")
			return
		}
		m.logger.Error("upload: create handler", "share", shareID, "error", err)
		writeError(w, http.StatusServiceUnavailable, "share_unavailable")
		return
	}
	if r.Method == http.MethodPatch && !m.files.HasFreeSpace(shareID, m.limits.MinFreeBytes) {
		writeError(w, http.StatusInsufficientStorage, "no_space")
		return
	}
	http.StripPrefix(Prefix+shareID+"/", h).ServeHTTP(w, r)
}

func (m *Manager) handlerFor(shareID string) (http.Handler, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if h, ok := m.handlers[shareID]; ok {
		return h, nil
	}
	dir, err := m.files.UploadTempDir(shareID)
	if err != nil {
		return nil, err
	}
	composer := handler.NewStoreComposer()
	filestore.New(dir).UseIn(composer)
	memorylocker.New().UseIn(composer)

	h, err := handler.NewHandler(handler.Config{
		BasePath:      Prefix + shareID + "/",
		StoreComposer: composer,
		MaxSize:       m.limits.MaxBytes,
		// Downloads go through the signed /dl route instead.
		DisableDownload: true,
		// cloudflared sets X-Forwarded-Proto/Host, so Location URLs use the
		// public https tunnel address.
		RespectForwardedHeaders:   true,
		Logger:                    xslog.New(bridge{base: m.logger.Handler().WithAttrs([]slog.Attr{slog.String("component", "tusd")})}),
		PreUploadCreateCallback:   m.beforeCreate(shareID),
		PreFinishResponseCallback: m.beforeFinish(shareID),
	})
	if err != nil {
		return nil, fmt.Errorf("upload: new tus handler: %w", err)
	}
	m.handlers[shareID] = h
	return h, nil
}

func (m *Manager) beforeCreate(shareID string) func(handler.HookEvent) (handler.HTTPResponse, handler.FileInfoChanges, error) {
	return func(ev handler.HookEvent) (handler.HTTPResponse, handler.FileInfoChanges, error) {
		meta := ev.Upload.MetaData
		dir, name := meta["dir"], meta["filename"]
		if ev.Upload.SizeIsDeferred {
			return handler.HTTPResponse{}, handler.FileInfoChanges{}, handler.NewError("ERR_SIZE_REQUIRED", "upload length required", http.StatusBadRequest)
		}
		if first, _, _ := strings.Cut(strings.TrimPrefix(dir, "/"), "/"); first != shareID {
			return handler.HTTPResponse{}, handler.FileInfoChanges{}, handler.NewError("ERR_WRONG_SHARE", "folder is not in this share", http.StatusBadRequest)
		}
		if _, err := m.files.CheckUpload(dir, name, ev.Upload.Size, m.limits); err != nil {
			return handler.HTTPResponse{}, handler.FileInfoChanges{}, tusError(err)
		}
		// Keep only the fields the agent uses.
		clean := handler.MetaData{"dir": dir, "filename": name}
		if v := meta["modified"]; v != "" {
			clean["modified"] = v
		}
		return handler.HTTPResponse{}, handler.FileInfoChanges{MetaData: clean}, nil
	}
}

func (m *Manager) beforeFinish(shareID string) func(handler.HookEvent) (handler.HTTPResponse, error) {
	return func(ev handler.HookEvent) (handler.HTTPResponse, error) {
		meta := ev.Upload.MetaData
		target := files.UploadTarget{ShareID: shareID, Dir: meta["dir"], Name: meta["filename"]}
		src := ev.Upload.Storage["Path"]
		entry, err := m.files.CompleteUpload(src, target, parseModified(meta["modified"]))
		if err != nil {
			m.logger.Error("upload: finish", "share", shareID, "id", ev.Upload.ID, "error", err)
			return handler.HTTPResponse{}, tusError(err)
		}
		if info := ev.Upload.Storage["InfoPath"]; info != "" {
			if err := os.Remove(info); err != nil {
				m.logger.Warn("upload: remove info file", "path", info, "error", err)
			}
		}
		m.logger.Info("upload: complete", "path", entry.Path, "size", entry.Size)
		// tusd's hook context keeps the request's values, including the actor.
		m.audit.Record(ev.Context, "upload", "path", entry.Path, "size", entry.Size)
		return handler.HTTPResponse{Header: handler.HTTPHeader{FinalPathHeader: entry.Path}}, nil
	}
}

// parseModified reads the file's original modified time in Unix
// milliseconds, as browsers report it in File.lastModified.
func parseModified(v string) time.Time {
	ms, err := strconv.ParseInt(v, 10, 64)
	if err != nil || ms <= 0 {
		return time.Time{}
	}
	return time.UnixMilli(ms)
}

func tusError(err error) error {
	switch {
	case errors.Is(err, files.ErrReadOnly):
		return handler.NewError("ERR_READ_ONLY", "share_read_only", http.StatusForbidden)
	case errors.Is(err, files.ErrTooLarge):
		return handler.NewError("ERR_TOO_LARGE", "too_large", http.StatusRequestEntityTooLarge)
	case errors.Is(err, files.ErrNoSpace):
		return handler.NewError("ERR_NO_SPACE", "no_space", http.StatusInsufficientStorage)
	case errors.Is(err, files.ErrNotFound), errors.Is(err, shares.ErrNotFound):
		return handler.NewError("ERR_NOT_FOUND", "not_found", http.StatusNotFound)
	case errors.Is(err, files.ErrNotFolder):
		return handler.NewError("ERR_NOT_FOLDER", "not_a_folder", http.StatusBadRequest)
	case errors.Is(err, pathguard.ErrInvalidPath), errors.Is(err, files.ErrReserved):
		return handler.NewError("ERR_INVALID_NAME", "invalid_path", http.StatusBadRequest)
	case errors.Is(err, pathguard.ErrRootUnavailable):
		return handler.NewError("ERR_UNAVAILABLE", "share_unavailable", http.StatusServiceUnavailable)
	}
	return handler.NewError("ERR_INTERNAL", "internal_error", http.StatusInternalServerError)
}

// CleanStale removes unfinished uploads older than maxAge from every share.
func (m *Manager) CleanStale(maxAge time.Duration) int {
	cutoff := time.Now().Add(-maxAge)
	removed := 0
	for _, id := range m.files.ShareIDs() {
		dir, err := m.files.UploadTempDir(id)
		if err != nil {
			continue
		}
		infos, err := filepath.Glob(filepath.Join(dir, "*.info"))
		if err != nil {
			continue
		}
		for _, info := range infos {
			st, err := os.Stat(info)
			if err != nil || st.ModTime().After(cutoff) {
				continue
			}
			data := strings.TrimSuffix(info, ".info")
			if err := errors.Join(os.Remove(data), os.Remove(info)); err != nil && !errors.Is(err, os.ErrNotExist) {
				m.logger.Warn("upload: remove stale upload", "path", data, "error", err)
				continue
			}
			removed++
		}
	}
	return removed
}

// bridge forwards tusd's logs, which use golang.org/x/exp/slog, to the
// agent's log/slog handler. Only warnings and errors pass: tusd logs every
// request at info level.
type bridge struct{ base slog.Handler }

func (b bridge) Enabled(ctx context.Context, l xslog.Level) bool {
	return l >= xslog.LevelWarn && b.base.Enabled(ctx, slog.Level(l))
}

func (b bridge) Handle(ctx context.Context, r xslog.Record) error {
	rec := slog.NewRecord(r.Time, slog.Level(r.Level), r.Message, r.PC)
	r.Attrs(func(a xslog.Attr) bool {
		rec.AddAttrs(slog.Any(a.Key, a.Value.Any()))
		return true
	})
	return b.base.Handle(ctx, rec)
}

func (b bridge) WithAttrs(attrs []xslog.Attr) xslog.Handler {
	out := make([]slog.Attr, len(attrs))
	for i, a := range attrs {
		out[i] = slog.Any(a.Key, a.Value.Any())
	}
	return bridge{base: b.base.WithAttrs(out)}
}

func (b bridge) WithGroup(name string) xslog.Handler { return bridge{base: b.base.WithGroup(name)} }

func writeError(w http.ResponseWriter, status int, code string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	fmt.Fprintf(w, `{"error":%q}`+"\n", code)
}
