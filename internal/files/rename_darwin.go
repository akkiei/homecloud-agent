//go:build darwin

package files

import (
	"io/fs"

	"golang.org/x/sys/unix"
)

// renameNoReplace fails with an fs.ErrExist error when to exists.
func renameNoReplace(from, to string) error {
	if err := unix.RenamexNp(from, to, unix.RENAME_EXCL); err != nil {
		return &fs.PathError{Op: "rename", Path: to, Err: err}
	}
	return nil
}
