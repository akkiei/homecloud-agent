package files

import (
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/akkiei/homecloud-agent/internal/pathguard"
)

var (
	ErrTooLarge = errors.New("files: upload exceeds the size limit")
	ErrNoSpace  = errors.New("files: not enough free space")
)

type UploadLimits struct {
	MaxBytes     int64
	MinFreeBytes uint64
}

// UploadTarget is where a finished upload goes.
type UploadTarget struct {
	ShareID string
	Dir     string // client path of the folder
	Name    string
}

// CheckUpload validates a new upload before any byte is accepted: the
// folder exists in a writable share, the name is allowed, the size is within
// the limit, and the drive keeps its minimum free space afterwards.
func (s *Service) CheckUpload(dir, name string, size int64, limits UploadLimits) (UploadTarget, error) {
	if name == "" || strings.Contains(name, "/") {
		return UploadTarget{}, fmt.Errorf("%w: file name", pathguard.ErrInvalidPath)
	}
	t, err := s.resolveWritable(dir)
	if err != nil {
		return UploadTarget{}, err
	}
	info, err := os.Stat(t.abs)
	if err != nil {
		return UploadTarget{}, notExist(err)
	}
	if !info.IsDir() {
		return UploadTarget{}, ErrNotFolder
	}
	if _, err := s.resolve(path.Join(t.client, name)); err != nil {
		return UploadTarget{}, err
	}
	if size < 0 || (limits.MaxBytes > 0 && size > limits.MaxBytes) {
		return UploadTarget{}, ErrTooLarge
	}
	free, _, err := diskUsage(t.share.Path)
	if err != nil {
		return UploadTarget{}, fmt.Errorf("files: disk usage: %w", err)
	}
	if free < uint64(size) || free-uint64(size) < limits.MinFreeBytes {
		return UploadTarget{}, ErrNoSpace
	}
	return UploadTarget{ShareID: t.share.ID, Dir: t.client, Name: name}, nil
}

// HasFreeSpace reports whether a share's drive still has more than minFree
// bytes free; uploads stop when it does not.
func (s *Service) HasFreeSpace(shareID string, minFree uint64) bool {
	sh, ok := s.shares.Get(shareID)
	if !ok {
		return false
	}
	free, _, err := diskUsage(sh.Path)
	if err != nil {
		s.logger.Warn("files: disk usage", "share", shareID, "error", err)
		return false
	}
	return free > minFree
}

// UploadTempDir returns <share>/.homecloud/uploads-tmp, creating it. It is on
// the share's drive so finishing an upload is a rename, not a copy.
func (s *Service) UploadTempDir(shareID string) (string, error) {
	sh, ok := s.shares.Get(shareID)
	if !ok {
		return "", ErrNotFound
	}
	dir, err := pathguard.Resolve(sh.Path, internalDir+"/uploads-tmp")
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", fmt.Errorf("files: create upload folder: %w", err)
	}
	markHidden(filepath.Dir(dir))
	return dir, nil
}

// CompleteUpload moves a finished upload into its folder, adding " (n)" on
// a name clash, and sets its modified time. The folder is recreated if it
// was removed while the upload ran.
func (s *Service) CompleteUpload(src string, t UploadTarget, modified time.Time) (Entry, error) {
	dir, err := s.resolveWritable(t.Dir)
	if err != nil {
		return Entry{}, err
	}
	if dir.share.ID != t.ShareID {
		return Entry{}, ErrCrossShare
	}
	if err := os.MkdirAll(dir.abs, 0o755); err != nil {
		return Entry{}, fmt.Errorf("files: recreate folder: %w", err)
	}
	name, err := moveUnique(src, dir.abs, t.Name)
	if err != nil {
		return Entry{}, fmt.Errorf("files: place upload: %w", err)
	}
	final := filepath.Join(dir.abs, name)
	if !modified.IsZero() {
		if err := os.Chtimes(final, modified, modified); err != nil {
			s.logger.Warn("files: keep modified time", "path", final, "error", err)
		}
	}
	info, err := os.Stat(final)
	if err != nil {
		return Entry{}, fmt.Errorf("files: stat upload: %w", err)
	}
	return entryFromInfo(name, path.Join(dir.client, name), info), nil
}

// ShareIDs lists the served shares, for the upload janitor.
func (s *Service) ShareIDs() []string {
	list := s.shares.List()
	ids := make([]string, len(list))
	for i, sh := range list {
		ids[i] = sh.ID
	}
	return ids
}
