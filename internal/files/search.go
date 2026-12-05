package files

import (
	"context"
	"errors"
	"io/fs"
	"path"
	"path/filepath"
	"strings"
	"time"
)

const (
	// MaxSearchResults caps one search.
	MaxSearchResults = 500
	searchTimeout    = 10 * time.Second
	maxQueryLen      = 200
)

var ErrBadQuery = errors.New("files: search query must be 1-200 characters")

type SearchResult struct {
	Entries []Entry `json:"entries"`
	// Truncated is true when the cap or time limit stopped the search.
	Truncated bool `json:"truncated"`
}

// Search finds files and folders whose name contains q (case-insensitive)
// under clientPath, or across all shares from "/". Hidden and internal
// entries are skipped, and symlinks and junctions are not followed.
func (s *Service) Search(ctx context.Context, clientPath, q string) (SearchResult, error) {
	q = strings.TrimSpace(q)
	if q == "" || len(q) > maxQueryLen {
		return SearchResult{}, ErrBadQuery
	}
	ctx, cancel := context.WithTimeout(ctx, searchTimeout)
	defer cancel()

	var roots []target
	if isTopLevel(clientPath) {
		for _, sh := range s.shares.List() {
			t, err := s.resolve("/" + sh.ID)
			if err == nil {
				roots = append(roots, t)
			}
		}
	} else {
		t, err := s.resolve(clientPath)
		if err != nil {
			return SearchResult{}, err
		}
		roots = append(roots, t)
	}

	res := SearchResult{Entries: []Entry{}}
	needle := strings.ToLower(q)
	for _, root := range roots {
		if done := s.walkSearch(ctx, root, needle, &res); done {
			break
		}
	}
	sortEntries(res.Entries)
	return res, nil
}

// walkSearch returns true when the search must stop (cap or timeout).
func (s *Service) walkSearch(ctx context.Context, root target, needle string, res *SearchResult) bool {
	stop := false
	err := filepath.WalkDir(root.abs, func(p string, d fs.DirEntry, err error) error {
		if ctx.Err() != nil {
			res.Truncated, stop = true, true
			return filepath.SkipAll
		}
		if err != nil {
			// Unreadable folder: skip it and keep searching.
			return nil
		}
		if p == root.abs {
			return nil
		}
		name := d.Name()
		if hiddenNames[strings.ToLower(name)] {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		info, err := d.Info()
		if err != nil || isHiddenOrSystem(info) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if !info.Mode().IsRegular() && !info.IsDir() {
			return nil
		}
		if strings.Contains(strings.ToLower(name), needle) {
			rel, relErr := filepath.Rel(root.abs, p)
			if relErr == nil {
				client := path.Join(root.client, filepath.ToSlash(rel))
				res.Entries = append(res.Entries, entryFromInfo(name, client, info))
			}
			if len(res.Entries) >= MaxSearchResults {
				res.Truncated, stop = true, true
				return filepath.SkipAll
			}
		}
		return nil
	})
	if err != nil {
		s.logger.Warn("files: search walk", "root", root.client, "error", err)
	}
	return stop
}
