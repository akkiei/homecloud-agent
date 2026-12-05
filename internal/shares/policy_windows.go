//go:build windows

package shares

import (
	"os"
	"path/filepath"

	"golang.org/x/sys/windows"
)

// DefaultPolicy blocks Windows system and application folders. extraTrees adds
// the agent's own install, config and data folders.
func DefaultPolicy(extraTrees ...string) Policy {
	var p Policy
	for _, env := range []string{
		"SystemRoot", "windir", "ProgramFiles", "ProgramFiles(x86)", "ProgramW6432",
		"ProgramData", "APPDATA", "LOCALAPPDATA",
	} {
		if v := os.Getenv(env); v != "" {
			p.BlockedTrees = append(p.BlockedTrees, v)
		}
	}
	p.BlockedTrees = append(p.BlockedTrees, extraTrees...)
	if v := os.Getenv("USERPROFILE"); v != "" {
		p.BlockedExact = append(p.BlockedExact, v)
	}
	return p
}

func isNetworkDrive(real string) bool {
	vol := filepath.VolumeName(real)
	if vol == "" {
		return false
	}
	root, err := windows.UTF16PtrFromString(vol + `\`)
	if err != nil {
		return false
	}
	return windows.GetDriveType(root) == windows.DRIVE_REMOTE
}
