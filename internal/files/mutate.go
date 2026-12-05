package files

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/akkiei/homecloud-agent/internal/pathguard"
)

// maxNameClashes bounds the "name (n).ext" search.
const maxNameClashes = 999

// Mkdir creates one folder. Its parent must exist.
func (s *Service) Mkdir(clientPath string) (Entry, error) {
	t, err := s.resolveWritable(clientPath)
	if err != nil {
		return Entry{}, err
	}
	if t.rel == "" {
		return Entry{}, ErrShareRoot
	}
	if err := os.Mkdir(t.abs, 0o755); err != nil {
		if errors.Is(err, fs.ErrExist) {
			return Entry{}, ErrExists
		}
		return Entry{}, notExist(err)
	}
	info, err := os.Stat(t.abs)
	if err != nil {
		return Entry{}, fmt.Errorf("files: stat new folder: %w", err)
	}
	return entryFromInfo(path.Base(t.client), t.client, info), nil
}

// Move renames or moves a file or folder inside one share. It never
// overwrites an existing entry; the destination's parent must exist.
func (s *Service) Move(from, to string) (Entry, error) {
	src, err := s.resolveWritable(from)
	if err != nil {
		return Entry{}, err
	}
	dst, err := s.resolve(to)
	if err != nil {
		return Entry{}, err
	}
	if src.share.ID != dst.share.ID {
		return Entry{}, ErrCrossShare
	}
	if src.rel == "" || dst.rel == "" {
		return Entry{}, ErrShareRoot
	}

	srcInfo, err := os.Lstat(src.abs)
	if err != nil {
		return Entry{}, notExist(err)
	}
	if dstInfo, err := os.Lstat(dst.abs); err == nil {
		if !os.SameFile(srcInfo, dstInfo) {
			return Entry{}, ErrExists
		}
		// Same file under a different letter case (a.jpg -> A.jpg on a
		// case-insensitive drive): a plain rename changes only the case.
		if err := os.Rename(src.abs, dst.abs); err != nil {
			return Entry{}, fmt.Errorf("files: rename: %w", err)
		}
	} else {
		if !errors.Is(err, fs.ErrNotExist) {
			return Entry{}, fmt.Errorf("files: stat destination: %w", err)
		}
		if pathguard.Within(src.abs, dst.abs) {
			return Entry{}, ErrIntoItself
		}
		if err := renameNoReplace(src.abs, dst.abs); err != nil {
			if errors.Is(err, fs.ErrExist) {
				return Entry{}, ErrExists
			}
			return Entry{}, notExist(err)
		}
	}

	info, err := os.Stat(dst.abs)
	if err != nil {
		return Entry{}, fmt.Errorf("files: stat moved entry: %w", err)
	}
	return entryFromInfo(path.Base(dst.client), dst.client, info), nil
}

// moveUnique moves src into dir under name, adding " (n)" before the
// extension when the name is taken. It returns the final name.
func moveUnique(src, dir, name string) (string, error) {
	ext := filepath.Ext(name)
	base := strings.TrimSuffix(name, ext)
	if ext == name {
		// A name such as ".env" has no base part.
		base, ext = name, ""
	}
	candidate := name
	for n := 1; ; n++ {
		err := renameNoReplace(src, filepath.Join(dir, candidate))
		if err == nil {
			return candidate, nil
		}
		if !errors.Is(err, fs.ErrExist) {
			return "", err
		}
		if n > maxNameClashes {
			return "", fmt.Errorf("files: no free name for %q: %w", name, ErrExists)
		}
		candidate = fmt.Sprintf("%s (%d)%s", base, n, ext)
	}
}
