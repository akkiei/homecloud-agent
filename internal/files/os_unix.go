//go:build !windows

package files

import (
	"io/fs"

	"golang.org/x/sys/unix"
)

func diskUsage(dir string) (free, total uint64, err error) {
	var st unix.Statfs_t
	if err := unix.Statfs(dir, &st); err != nil {
		return 0, 0, err
	}
	bsize := uint64(st.Bsize) // int64 on Linux, uint32 on macOS
	return st.Bavail * bsize, st.Blocks * bsize, nil
}

// Hidden and system attributes exist only on Windows; dotfiles are listed.
func isHiddenOrSystem(fs.FileInfo) bool { return false }

func markHidden(string) {}
