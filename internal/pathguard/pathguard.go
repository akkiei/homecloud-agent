// Package pathguard maps client-supplied paths onto the file system and
// guarantees the result stays inside a share root. Every file operation that
// takes a path from a client must go through Resolve.
package pathguard

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

var (
	ErrInvalidPath     = errors.New("pathguard: invalid path")
	ErrOutsideRoot     = errors.New("pathguard: path escapes share root")
	ErrRootUnavailable = errors.New("pathguard: share root unavailable")
)

// Resolve maps userPath, a forward-slash path relative to root, to an absolute
// path. The target may not exist yet (an upload or mkdir target), but its
// deepest existing ancestor must resolve, after symlinks and junctions are
// followed, to a location inside root.
func Resolve(root, userPath string) (string, error) {
	if err := validate(userPath); err != nil {
		return "", err
	}

	rootReal, err := RealPath(root)
	if err != nil {
		return "", fmt.Errorf("%w: %w", ErrRootUnavailable, err)
	}

	joined := filepath.Join(root, filepath.FromSlash(strings.TrimPrefix(userPath, "/")))

	ancestor, err := deepestExisting(joined)
	if err != nil {
		return "", fmt.Errorf("pathguard: stat: %w", err)
	}
	ancestorReal, err := RealPath(ancestor)
	if err != nil {
		return "", fmt.Errorf("%w: cannot resolve %q: %w", ErrOutsideRoot, ancestor, err)
	}
	if !Within(rootReal, ancestorReal) {
		return "", ErrOutsideRoot
	}
	return joined, nil
}

// Within reports whether child is parent or lies inside it. Both paths must be
// absolute and already resolved. On Windows the comparison is case-insensitive
// because filepath.Rel is.
func Within(parent, child string) bool {
	rel, err := filepath.Rel(parent, child)
	if err != nil {
		return false
	}
	if rel == "." {
		return true
	}
	return rel != ".." &&
		!strings.HasPrefix(rel, ".."+string(filepath.Separator)) &&
		!filepath.IsAbs(rel)
}

func validate(p string) error {
	// Backslashes and colons are refused outright: the API speaks forward-slash
	// relative paths only, and a colon would allow drive letters or NTFS
	// alternate data streams (a.txt:secret).
	if strings.ContainsAny(p, "\x00:\\<>\"|?*") {
		return fmt.Errorf("%w: forbidden character", ErrInvalidPath)
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == "" {
			continue
		}
		if err := validateSegment(seg); err != nil {
			return err
		}
	}
	return nil
}

func validateSegment(seg string) error {
	if seg == "." || seg == ".." {
		return fmt.Errorf("%w: relative segment", ErrInvalidPath)
	}
	for _, r := range seg {
		if r < 0x20 {
			return fmt.Errorf("%w: control character", ErrInvalidPath)
		}
	}
	// Windows silently strips trailing dots and spaces, so "a." and "a" would
	// name the same file.
	if strings.HasSuffix(seg, ".") || strings.HasSuffix(seg, " ") {
		return fmt.Errorf("%w: trailing dot or space", ErrInvalidPath)
	}
	if isReservedName(seg) {
		return fmt.Errorf("%w: reserved device name", ErrInvalidPath)
	}
	return nil
}

func isReservedName(seg string) bool {
	base, _, _ := strings.Cut(seg, ".")
	base = strings.ToUpper(strings.TrimRight(base, " "))
	switch base {
	case "CON", "PRN", "AUX", "NUL", "CONIN$", "CONOUT$":
		return true
	}
	if len(base) >= 4 && (strings.HasPrefix(base, "COM") || strings.HasPrefix(base, "LPT")) {
		switch base[3:] {
		case "1", "2", "3", "4", "5", "6", "7", "8", "9", "¹", "²", "³":
			return true
		}
	}
	return false
}

func deepestExisting(p string) (string, error) {
	for {
		_, err := os.Lstat(p)
		if err == nil {
			return p, nil
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return "", err
		}
		parent := filepath.Dir(p)
		if parent == p {
			return "", err
		}
		p = parent
	}
}
