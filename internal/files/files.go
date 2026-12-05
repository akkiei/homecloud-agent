// Package files implements the file operations behind the agent's API. All
// client paths have the form /<share id>/<path inside the share> and are
// resolved through the shares registry and the path guard.
package files

import (
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/akkiei/homecloud-agent/internal/shares"
)

var (
	ErrNotFound   = errors.New("files: not found")
	ErrExists     = errors.New("files: already exists")
	ErrReadOnly   = errors.New("files: share is read-only")
	ErrShareRoot  = errors.New("files: not allowed on a share's root folder")
	ErrNotFolder  = errors.New("files: not a folder")
	ErrNotFile    = errors.New("files: not a file")
	ErrCrossShare = errors.New("files: cannot move between shares")
	ErrIntoItself = errors.New("files: cannot move a folder into itself")
	ErrReserved   = errors.New("files: reserved name")
	ErrBadCursor  = errors.New("files: invalid cursor")
	ErrBadTrashID = errors.New("files: invalid trash id")
)

// internalDir holds the agent's own data inside each share (trash, upload
// temp files). Clients can neither see nor address it.
const internalDir = ".homecloud"

const (
	KindShare  = "share"
	KindFolder = "folder"
	KindFile   = "file"
)

type Options struct {
	TrashRetention time.Duration
}

type Service struct {
	shares *shares.Registry
	logger *slog.Logger
	opts   Options
	now    func() time.Time
}

func New(reg *shares.Registry, logger *slog.Logger, opts Options) *Service {
	return &Service{shares: reg, logger: logger, opts: opts, now: time.Now}
}

type Entry struct {
	Name     string    `json:"name"`
	Path     string    `json:"path"`
	Kind     string    `json:"kind"`
	Size     int64     `json:"size"`
	Modified time.Time `json:"modified"`
	Mime     string    `json:"mime,omitempty"`
	// Signed links, added by the HTTP layer for files.
	DownloadURL string `json:"downloadUrl,omitempty"`
	PreviewURL  string `json:"previewUrl,omitempty"`
	ThumbURL    string `json:"thumbUrl,omitempty"`
}

type ShareInfo struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	ReadOnly   bool   `json:"readOnly"`
	Available  bool   `json:"available"`
	FreeBytes  uint64 `json:"freeBytes"`
	TotalBytes uint64 `json:"totalBytes"`
}

// target is a resolved client path.
type target struct {
	share  shares.Share
	abs    string
	client string // normalised client path, "/<share id>/<rel>"
	rel    string // path inside the share, "" for its root
}

func (s *Service) resolve(clientPath string) (target, error) {
	segs := segments(clientPath)
	if len(segs) == 0 {
		return target{}, ErrNotFound
	}
	// Checked before the path guard so .homecloud is refused even when it
	// does not exist yet.
	if len(segs) > 1 && strings.EqualFold(segs[1], internalDir) {
		return target{}, ErrReserved
	}
	sh, abs, err := s.shares.Resolve("/" + strings.Join(segs, "/"))
	if err != nil {
		return target{}, err
	}
	return target{
		share:  sh,
		abs:    abs,
		client: "/" + strings.Join(segs, "/"),
		rel:    strings.Join(segs[1:], "/"),
	}, nil
}

func (s *Service) resolveWritable(clientPath string) (target, error) {
	t, err := s.resolve(clientPath)
	if err != nil {
		return target{}, err
	}
	if t.share.ReadOnly {
		return target{}, ErrReadOnly
	}
	return t, nil
}

// segments splits a client path into its non-empty parts. Validation of each
// part is left to the path guard.
func segments(p string) []string {
	var out []string
	for _, seg := range strings.Split(p, "/") {
		if seg != "" {
			out = append(out, seg)
		}
	}
	return out
}

func isTopLevel(p string) bool { return len(segments(p)) == 0 }

func (s *Service) shareInfo(sh shares.Share) ShareInfo {
	info := ShareInfo{ID: sh.ID, Name: sh.Name, ReadOnly: sh.ReadOnly}
	st, err := os.Stat(sh.Path)
	if err != nil || !st.IsDir() {
		return info
	}
	info.Available = true
	free, total, err := diskUsage(sh.Path)
	if err != nil {
		s.logger.Warn("files: disk usage", "share", sh.ID, "error", err)
		return info
	}
	info.FreeBytes, info.TotalBytes = free, total
	return info
}

// StorageTotals sums free and total space over the drives that hold shares,
// counting each drive once.
func (s *Service) StorageTotals() (free, total uint64) {
	seen := map[string]bool{}
	for _, sh := range s.shares.List() {
		info := s.shareInfo(sh)
		if !info.Available {
			continue
		}
		key := volumeKey(sh.Path, info)
		if seen[key] {
			continue
		}
		seen[key] = true
		free += info.FreeBytes
		total += info.TotalBytes
	}
	return free, total
}

// volumeKey identifies a share's drive: its volume name on Windows, else
// its disk size, which tells drives apart well enough for a status display.
func volumeKey(path string, info ShareInfo) string {
	if v := filepath.VolumeName(path); v != "" {
		return strings.ToUpper(v)
	}
	return fmt.Sprint(info.TotalBytes)
}

// ListShares returns every served share with its availability and the free
// space on its drive.
func (s *Service) ListShares() []ShareInfo {
	list := s.shares.List()
	out := make([]ShareInfo, 0, len(list))
	for _, sh := range list {
		out = append(out, s.shareInfo(sh))
	}
	return out
}

func entryFromInfo(name, client string, info fs.FileInfo) Entry {
	e := Entry{Name: name, Path: client, Modified: info.ModTime().UTC()}
	if info.IsDir() {
		e.Kind = KindFolder
		return e
	}
	e.Kind = KindFile
	e.Size = info.Size()
	e.Mime = MimeType(name)
	return e
}

// notExist maps file-system "not found" errors to ErrNotFound so callers
// get one sentinel.
func notExist(err error) error {
	if errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("%w: %w", ErrNotFound, err)
	}
	return err
}
