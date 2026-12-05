// Package shares manages the folders the agent exposes. Each share is a full
// local path that the user adds on the laptop; clients address files as
// /<share id>/<path inside the share>.
package shares

import (
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
	"unicode"
)

type Share struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Path     string `json:"path"`
	ReadOnly bool   `json:"readOnly"`
}

var (
	ErrInvalidName   = errors.New("shares: invalid name")
	ErrDuplicateName = errors.New("shares: name already used")
	ErrInvalidPath   = errors.New("shares: invalid folder path")
	ErrNotFolder     = errors.New("shares: path is not an existing folder")
	ErrDriveRoot     = errors.New("shares: a whole drive cannot be shared")
	ErrBlocked       = errors.New("shares: system or app folder cannot be shared")
	ErrNetworkPath   = errors.New("shares: network folders cannot be shared")
	ErrOverlap       = errors.New("shares: folder overlaps an existing share")
	ErrNotFound      = errors.New("shares: share not found")
	ErrInvalidStored = errors.New("shares: invalid stored share")
)

const (
	maxNameLen = 64
	maxIDLen   = 32
)

var idPattern = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

func normalizeName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" || len([]rune(name)) > maxNameLen {
		return "", fmt.Errorf("%w: must be 1-%d characters", ErrInvalidName, maxNameLen)
	}
	for _, r := range name {
		if unicode.IsControl(r) {
			return "", fmt.Errorf("%w: control character", ErrInvalidName)
		}
	}
	return name, nil
}

// slugify derives a URL-safe share ID from a display name. The ID is fixed at
// creation so renaming a share does not break links or cached thumbnails.
func slugify(name string) string {
	var b strings.Builder
	dash := false
	for _, r := range strings.ToLower(name) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			dash = false
			continue
		}
		if b.Len() > 0 && !dash {
			b.WriteByte('-')
			dash = true
		}
	}
	id := strings.TrimRight(b.String(), "-")
	if len(id) > maxIDLen {
		id = strings.TrimRight(id[:maxIDLen], "-")
	}
	if id == "" {
		id = "share"
	}
	return id
}

func uniqueID(name string, existing []Share) string {
	base := slugify(name)
	taken := make(map[string]bool, len(existing))
	for _, s := range existing {
		taken[s.ID] = true
	}
	id := base
	for n := 2; taken[id]; n++ {
		suffix := fmt.Sprintf("-%d", n)
		trimmed := base
		if len(trimmed)+len(suffix) > maxIDLen {
			trimmed = strings.TrimRight(trimmed[:maxIDLen-len(suffix)], "-")
		}
		id = trimmed + suffix
	}
	return id
}

// CheckStored validates the structure of shares loaded from config. It does
// not touch the file system: a share on an unplugged drive stays configured
// and is reported as unavailable at request time.
func CheckStored(list []Share) error {
	ids := make(map[string]bool, len(list))
	names := make(map[string]bool, len(list))
	for i, s := range list {
		if !idPattern.MatchString(s.ID) || len(s.ID) > maxIDLen {
			return fmt.Errorf("%w: shares[%d] has invalid id %q", ErrInvalidStored, i, s.ID)
		}
		if ids[s.ID] {
			return fmt.Errorf("%w: duplicate id %q", ErrInvalidStored, s.ID)
		}
		ids[s.ID] = true

		name, err := normalizeName(s.Name)
		if err != nil {
			return fmt.Errorf("%w: shares[%d]: %w", ErrInvalidStored, i, err)
		}
		key := strings.ToLower(name)
		if names[key] {
			return fmt.Errorf("%w: duplicate name %q", ErrInvalidStored, name)
		}
		names[key] = true

		if !filepath.IsAbs(s.Path) {
			return fmt.Errorf("%w: shares[%d] path must be absolute", ErrInvalidStored, i)
		}
	}
	return nil
}
