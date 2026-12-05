package files

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/akkiei/homecloud-agent/internal/pathguard"
	"github.com/akkiei/homecloud-agent/internal/shares"
)

// Each share keeps deleted items in <share>/.homecloud/trash as two entries:
// <item id> (the moved file or folder) and <item id>.json (its metadata).
// Keeping trash on the share's own drive makes delete and restore a rename.

var itemIDPattern = regexp.MustCompile(`^[0-9a-f]{32}$`)

type trashMeta struct {
	OriginalPath string    `json:"originalPath"` // inside the share, slash-separated
	Name         string    `json:"name"`
	Kind         string    `json:"kind"`
	Size         int64     `json:"size"`
	DeletedAt    time.Time `json:"deletedAt"`
}

type TrashItem struct {
	ID           string    `json:"id"` // "<share id>:<item id>"
	ShareID      string    `json:"shareId"`
	ShareName    string    `json:"shareName"`
	OriginalPath string    `json:"originalPath"` // client path
	Name         string    `json:"name"`
	Kind         string    `json:"kind"`
	Size         int64     `json:"size"`
	DeletedAt    time.Time `json:"deletedAt"`
	ExpiresAt    time.Time `json:"expiresAt"`
}

// trashDir returns the share's trash folder, resolved through the path guard
// so a planted link at .homecloud cannot redirect it outside the share.
func trashDir(sh shares.Share, create bool) (string, error) {
	dir, err := pathguard.Resolve(sh.Path, internalDir+"/trash")
	if err != nil {
		return "", err
	}
	if create {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return "", fmt.Errorf("files: create trash: %w", err)
		}
		markHidden(filepath.Dir(dir))
	}
	return dir, nil
}

// Trash moves entries to their share's trash. Every path is checked before
// anything moves; a failure while moving stops the batch and returns the
// items already trashed.
func (s *Service) Trash(clientPaths []string) ([]TrashItem, error) {
	targets := make([]target, 0, len(clientPaths))
	for _, p := range clientPaths {
		t, err := s.resolveWritable(p)
		if err != nil {
			return nil, err
		}
		if t.rel == "" {
			return nil, ErrShareRoot
		}
		if _, err := os.Lstat(t.abs); err != nil {
			return nil, notExist(err)
		}
		targets = append(targets, t)
	}

	var done []TrashItem
	for _, t := range targets {
		item, err := s.trashOne(t)
		if err != nil {
			return done, err
		}
		done = append(done, item)
	}
	return done, nil
}

func (s *Service) trashOne(t target) (TrashItem, error) {
	info, err := os.Lstat(t.abs)
	if err != nil {
		return TrashItem{}, notExist(err)
	}
	dir, err := trashDir(t.share, true)
	if err != nil {
		return TrashItem{}, err
	}
	id, err := newItemID()
	if err != nil {
		return TrashItem{}, err
	}
	meta := trashMeta{
		OriginalPath: t.rel,
		Name:         path.Base(t.client),
		Kind:         KindFile,
		DeletedAt:    s.now().UTC(),
	}
	if info.IsDir() {
		meta.Kind = KindFolder
	} else {
		meta.Size = info.Size()
	}

	// Metadata first: after a crash an orphaned .json is cleaned up by the
	// purge, while an item without metadata could never be restored.
	metaPath := filepath.Join(dir, id+".json")
	if err := writeMeta(metaPath, meta); err != nil {
		return TrashItem{}, err
	}
	if err := renameNoReplace(t.abs, filepath.Join(dir, id)); err != nil {
		if rmErr := os.Remove(metaPath); rmErr != nil {
			s.logger.Error("files: remove trash metadata after failed move", "path", metaPath, "error", rmErr)
		}
		return TrashItem{}, fmt.Errorf("files: move to trash: %w", notExist(err))
	}
	return s.trashItem(t.share, id, meta), nil
}

func (s *Service) trashItem(sh shares.Share, id string, m trashMeta) TrashItem {
	return TrashItem{
		ID:           sh.ID + ":" + id,
		ShareID:      sh.ID,
		ShareName:    sh.Name,
		OriginalPath: path.Join("/", sh.ID, m.OriginalPath),
		Name:         m.Name,
		Kind:         m.Kind,
		Size:         m.Size,
		DeletedAt:    m.DeletedAt,
		ExpiresAt:    m.DeletedAt.Add(s.opts.TrashRetention),
	}
}

// ListTrash returns trashed items across all available shares, newest first.
func (s *Service) ListTrash() ([]TrashItem, error) {
	out := []TrashItem{}
	for _, sh := range s.shares.List() {
		items, err := s.readTrash(sh)
		if err != nil {
			s.logger.Warn("files: read trash", "share", sh.ID, "error", err)
			continue
		}
		for _, it := range items {
			if !it.orphan {
				out = append(out, s.trashItem(sh, it.id, it.meta))
			}
		}
	}
	slices.SortFunc(out, func(a, b TrashItem) int { return b.DeletedAt.Compare(a.DeletedAt) })
	return out, nil
}

type storedItem struct {
	id   string
	meta trashMeta
	// orphan marks metadata whose item is gone, left by a crash between
	// writing the metadata and moving the item.
	orphan bool
}

func (s *Service) readTrash(sh shares.Share) ([]storedItem, error) {
	dir, err := trashDir(sh, false)
	if err != nil {
		return nil, err
	}
	dirents, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("files: read trash: %w", err)
	}
	var items []storedItem
	for _, de := range dirents {
		id, ok := strings.CutSuffix(de.Name(), ".json")
		if !ok || !itemIDPattern.MatchString(id) {
			continue
		}
		meta, err := readMeta(filepath.Join(dir, de.Name()))
		if err != nil {
			s.logger.Warn("files: skip unreadable trash metadata", "share", sh.ID, "id", id, "error", err)
			continue
		}
		_, statErr := os.Lstat(filepath.Join(dir, id))
		items = append(items, storedItem{id: id, meta: meta, orphan: errors.Is(statErr, fs.ErrNotExist)})
	}
	return items, nil
}

// Restore moves trashed items back to their original folder, recreating
// missing parent folders and renaming on a name clash.
func (s *Service) Restore(ids []string) ([]Entry, error) {
	var done []Entry
	for _, raw := range ids {
		e, err := s.restoreOne(raw)
		if err != nil {
			return done, err
		}
		done = append(done, e)
	}
	return done, nil
}

func (s *Service) restoreOne(raw string) (Entry, error) {
	sh, id, err := s.parseTrashID(raw)
	if err != nil {
		return Entry{}, err
	}
	if sh.ReadOnly {
		return Entry{}, ErrReadOnly
	}
	dir, err := trashDir(sh, false)
	if err != nil {
		return Entry{}, err
	}
	metaPath := filepath.Join(dir, id+".json")
	meta, err := readMeta(metaPath)
	if err != nil {
		return Entry{}, notExist(err)
	}
	dest, err := s.resolve(path.Join("/", sh.ID, meta.OriginalPath))
	if err != nil {
		return Entry{}, err
	}
	parent := filepath.Dir(dest.abs)
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return Entry{}, fmt.Errorf("files: recreate folder: %w", err)
	}
	name, err := moveUnique(filepath.Join(dir, id), parent, filepath.Base(dest.abs))
	if err != nil {
		return Entry{}, fmt.Errorf("files: restore: %w", notExist(err))
	}
	if err := os.Remove(metaPath); err != nil {
		s.logger.Error("files: remove trash metadata after restore", "path", metaPath, "error", err)
	}

	final := filepath.Join(parent, name)
	info, err := os.Stat(final)
	if err != nil {
		return Entry{}, fmt.Errorf("files: stat restored entry: %w", err)
	}
	return entryFromInfo(name, path.Join(path.Dir(dest.client), name), info), nil
}

// EmptyTrash deletes trashed items for good. With no ids it empties the
// trash of every writable share.
func (s *Service) EmptyTrash(ids []string) (int, error) {
	if len(ids) == 0 {
		count := 0
		for _, sh := range s.shares.List() {
			if sh.ReadOnly {
				continue
			}
			items, err := s.readTrash(sh)
			if err != nil {
				return count, err
			}
			for _, it := range items {
				if err := s.deleteItem(sh, it.id); err != nil {
					return count, err
				}
				count++
			}
		}
		return count, nil
	}

	for i, raw := range ids {
		sh, id, err := s.parseTrashID(raw)
		if err != nil {
			return i, err
		}
		if sh.ReadOnly {
			return i, ErrReadOnly
		}
		if err := s.deleteItem(sh, id); err != nil {
			return i, err
		}
	}
	return len(ids), nil
}

// PurgeExpired deletes items older than the retention period, and orphaned
// metadata, in every share. Read-only shares are included: this is the
// agent's own housekeeping, not a client write.
func (s *Service) PurgeExpired() int {
	cutoff := s.now().Add(-s.opts.TrashRetention)
	count := 0
	for _, sh := range s.shares.List() {
		items, err := s.readTrash(sh)
		if err != nil {
			s.logger.Warn("files: purge trash", "share", sh.ID, "error", err)
			continue
		}
		for _, it := range items {
			if !it.orphan && it.meta.DeletedAt.After(cutoff) {
				continue
			}
			if err := s.deleteItem(sh, it.id); err != nil {
				s.logger.Error("files: purge trash item", "share", sh.ID, "id", it.id, "error", err)
				continue
			}
			count++
		}
	}
	return count
}

func (s *Service) deleteItem(sh shares.Share, id string) error {
	dir, err := trashDir(sh, false)
	if err != nil {
		return err
	}
	metaPath := filepath.Join(dir, id+".json")
	if _, err := os.Stat(metaPath); err != nil {
		return notExist(err)
	}
	if err := os.RemoveAll(filepath.Join(dir, id)); err != nil {
		return fmt.Errorf("files: delete trash item: %w", err)
	}
	if err := os.Remove(metaPath); err != nil {
		return fmt.Errorf("files: delete trash metadata: %w", err)
	}
	return nil
}

func (s *Service) parseTrashID(raw string) (shares.Share, string, error) {
	shareID, id, ok := strings.Cut(raw, ":")
	if !ok || !itemIDPattern.MatchString(id) {
		return shares.Share{}, "", ErrBadTrashID
	}
	sh, found := s.shares.Get(shareID)
	if !found {
		return shares.Share{}, "", ErrNotFound
	}
	return sh, id, nil
}

func newItemID() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("files: random id: %w", err)
	}
	return hex.EncodeToString(b), nil
}

func writeMeta(p string, m trashMeta) error {
	data, err := json.Marshal(m)
	if err != nil {
		return fmt.Errorf("files: encode trash metadata: %w", err)
	}
	if err := os.WriteFile(p, data, 0o600); err != nil {
		return fmt.Errorf("files: write trash metadata: %w", err)
	}
	return nil
}

func readMeta(p string) (trashMeta, error) {
	data, err := os.ReadFile(p)
	if err != nil {
		return trashMeta{}, err
	}
	var m trashMeta
	if err := json.Unmarshal(data, &m); err != nil {
		return trashMeta{}, fmt.Errorf("files: decode trash metadata: %w", err)
	}
	return m, nil
}
