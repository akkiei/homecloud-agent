//go:build !windows

package pathguard

import "path/filepath"

// RealPath returns the absolute path of an existing file or folder with every
// symlink resolved.
func RealPath(p string) (string, error) {
	resolved, err := filepath.EvalSymlinks(p)
	if err != nil {
		return "", err
	}
	return filepath.Abs(resolved)
}
