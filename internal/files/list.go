package files

import (
	"cmp"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// MaxPageSize caps how many entries one listing returns.
const MaxPageSize = 2000

// hiddenNames are never listed (compared in lower case).
var hiddenNames = map[string]bool{
	"desktop.ini":               true,
	"thumbs.db":                 true,
	"$recycle.bin":              true,
	"system volume information": true,
	".ds_store":                 true,
	internalDir:                 true,
}

type Listing struct {
	Path       string     `json:"path"`
	Share      *ShareInfo `json:"share,omitempty"`
	Entries    []Entry    `json:"entries"`
	NextCursor string     `json:"nextCursor,omitempty"`
}

// List returns one page of a folder, folders first and then by name. The
// top level ("/") lists the shares.
func (s *Service) List(clientPath, cursor string, limit int) (Listing, error) {
	if isTopLevel(clientPath) {
		return s.listShares(), nil
	}
	if limit <= 0 || limit > MaxPageSize {
		limit = MaxPageSize
	}
	offset := 0
	if cursor != "" {
		n, err := strconv.Atoi(cursor)
		if err != nil || n < 0 {
			return Listing{}, ErrBadCursor
		}
		offset = n
	}

	t, err := s.resolve(clientPath)
	if err != nil {
		return Listing{}, err
	}
	info, err := os.Stat(t.abs)
	if err != nil {
		return Listing{}, notExist(err)
	}
	if !info.IsDir() {
		return Listing{}, ErrNotFolder
	}
	dirents, err := os.ReadDir(t.abs)
	if err != nil {
		return Listing{}, fmt.Errorf("files: read folder: %w", err)
	}

	entries := make([]Entry, 0, len(dirents))
	for _, de := range dirents {
		if e, ok := s.entryFor(t, de); ok {
			entries = append(entries, e)
		}
	}
	sortEntries(entries)

	sh := s.shareInfo(t.share)
	out := Listing{Path: t.client, Share: &sh, Entries: []Entry{}}
	if offset < len(entries) {
		end := min(offset+limit, len(entries))
		out.Entries = entries[offset:end]
		if end < len(entries) {
			out.NextCursor = strconv.Itoa(end)
		}
	}
	return out, nil
}

func (s *Service) entryFor(t target, de os.DirEntry) (Entry, bool) {
	name := de.Name()
	if hiddenNames[strings.ToLower(name)] {
		return Entry{}, false
	}
	full := filepath.Join(t.abs, name)
	info, err := de.Info()
	if err != nil {
		// The entry vanished between ReadDir and Info; skip it.
		s.logger.Debug("files: skip entry", "path", full, "error", err)
		return Entry{}, false
	}
	if isHiddenOrSystem(info) {
		return Entry{}, false
	}
	if !info.Mode().IsRegular() && !info.IsDir() {
		// Symlinks, junctions and other reparse points: describe what they
		// point to. Access still goes through the path guard.
		if info, err = os.Stat(full); err != nil {
			return Entry{}, false
		}
		if !info.Mode().IsRegular() && !info.IsDir() {
			return Entry{}, false
		}
	}
	return entryFromInfo(name, path.Join(t.client, name), info), true
}

func sortEntries(entries []Entry) {
	slices.SortFunc(entries, func(a, b Entry) int {
		if (a.Kind == KindFolder) != (b.Kind == KindFolder) {
			if a.Kind == KindFolder {
				return -1
			}
			return 1
		}
		return cmp.Or(
			strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)),
			strings.Compare(a.Name, b.Name),
		)
	})
}

func (s *Service) listShares() Listing {
	out := Listing{Path: "/", Entries: []Entry{}}
	for _, sh := range s.shares.List() {
		e := Entry{Name: sh.Name, Path: "/" + sh.ID, Kind: KindShare}
		if info, err := os.Stat(sh.Path); err == nil {
			e.Modified = info.ModTime().UTC()
		}
		out.Entries = append(out.Entries, e)
	}
	return out
}

// Stat describes one file or folder. A share's root is described with the
// share's display name.
func (s *Service) Stat(clientPath string) (Entry, error) {
	t, err := s.resolve(clientPath)
	if err != nil {
		return Entry{}, err
	}
	info, err := os.Stat(t.abs)
	if err != nil {
		return Entry{}, notExist(err)
	}
	name := path.Base(t.client)
	if t.rel == "" {
		name = t.share.Name
	}
	return entryFromInfo(name, t.client, info), nil
}
