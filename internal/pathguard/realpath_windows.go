//go:build windows

package pathguard

import (
	"io/fs"
	"strings"

	"golang.org/x/sys/windows"
)

// volumeNameDOS asks GetFinalPathNameByHandle for a drive-letter path
// (VOLUME_NAME_DOS | FILE_NAME_NORMALIZED); x/sys/windows has no constant for it.
const volumeNameDOS = 0x0

// RealPath returns the final path of an existing file or folder as Windows
// sees it: symlinks and junctions followed, 8.3 short names expanded, and the
// on-disk letter case.
//
// filepath.EvalSymlinks is not used because since Go 1.23 it no longer follows
// junctions (mount points), which would let a junction inside a share escape
// the path guard.
func RealPath(p string) (string, error) {
	name, err := windows.UTF16PtrFromString(p)
	if err != nil {
		return "", &fs.PathError{Op: "realpath", Path: p, Err: err}
	}
	h, err := windows.CreateFile(
		name,
		0,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil,
		windows.OPEN_EXISTING,
		windows.FILE_FLAG_BACKUP_SEMANTICS, // required to open a folder
		0,
	)
	if err != nil {
		return "", &fs.PathError{Op: "realpath", Path: p, Err: err}
	}
	defer windows.CloseHandle(h)

	buf := make([]uint16, windows.MAX_PATH)
	for {
		n, err := windows.GetFinalPathNameByHandle(h, &buf[0], uint32(len(buf)), volumeNameDOS)
		if err != nil {
			return "", &fs.PathError{Op: "realpath", Path: p, Err: err}
		}
		if int(n) < len(buf) {
			return stripVerbatimPrefix(windows.UTF16ToString(buf[:n])), nil
		}
		buf = make([]uint16, n+1)
	}
}

func stripVerbatimPrefix(s string) string {
	switch {
	case strings.HasPrefix(s, `\\?\UNC\`):
		return `\\` + s[len(`\\?\UNC\`):]
	case strings.HasPrefix(s, `\\?\`):
		return s[len(`\\?\`):]
	}
	return s
}
