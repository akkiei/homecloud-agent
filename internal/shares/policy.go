package shares

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/akkiei/homecloud-agent/internal/pathguard"
)

// Policy lists folders that must never be exposed through a share.
type Policy struct {
	// BlockedTrees are refused together with everything inside them, and a
	// share may not contain them either.
	BlockedTrees []string
	// BlockedExact are refused as a share and may not be contained by one,
	// but their subfolders may be shared (for example the user profile).
	BlockedExact []string
}

// checkFolder validates a folder the user wants to add and returns its
// resolved path, which is what gets stored.
func checkFolder(p Policy, candidate string, existing []Share, skipID string) (string, error) {
	candidate = strings.TrimSpace(candidate)
	if isUNC(candidate) {
		return "", ErrNetworkPath
	}
	if !filepath.IsAbs(candidate) {
		return "", fmt.Errorf("%w: use a full path such as D:\\Pictures", ErrInvalidPath)
	}

	info, err := os.Stat(candidate)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return "", fmt.Errorf("%w: folder does not exist", ErrNotFolder)
		}
		return "", fmt.Errorf("shares: stat folder: %w", err)
	}
	if !info.IsDir() {
		return "", ErrNotFolder
	}

	real, err := pathguard.RealPath(candidate)
	if err != nil {
		return "", fmt.Errorf("shares: resolve folder: %w", err)
	}
	if isUNC(real) || isNetworkDrive(real) {
		return "", ErrNetworkPath
	}
	if filepath.Dir(real) == real {
		return "", ErrDriveRoot
	}

	for _, b := range p.BlockedTrees {
		br := realOrClean(b)
		if pathguard.Within(br, real) || pathguard.Within(real, br) {
			return "", ErrBlocked
		}
	}
	for _, e := range p.BlockedExact {
		if pathguard.Within(real, realOrClean(e)) {
			return "", ErrBlocked
		}
	}
	for _, s := range existing {
		if s.ID == skipID {
			continue
		}
		sr := realOrClean(s.Path)
		if pathguard.Within(sr, real) || pathguard.Within(real, sr) {
			return "", fmt.Errorf("%w: %q", ErrOverlap, s.Name)
		}
	}
	return real, nil
}

func isUNC(p string) bool {
	return strings.HasPrefix(p, `\\`) || strings.HasPrefix(p, "//")
}

// realOrClean resolves p when it exists so that comparisons see through
// symlinks, junctions and short names; blocked folders may not exist at all.
func realOrClean(p string) string {
	if r, err := pathguard.RealPath(p); err == nil {
		return r
	}
	return filepath.Clean(p)
}
