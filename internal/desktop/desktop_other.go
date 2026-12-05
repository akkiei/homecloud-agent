//go:build !windows

package desktop

import (
	"context"
	"errors"
	"os/exec"
	"runtime"
	"strings"
)

func opener() string {
	if runtime.GOOS == "darwin" {
		return "open"
	}
	return "xdg-open"
}

func OpenURL(u string) error { return exec.Command(opener(), u).Start() }

func OpenFolder(path string) error { return exec.Command(opener(), path).Start() }

func OpenPowerSettings() error { return ErrUnsupported }

// BrowseFolder uses AppleScript on macOS, for development.
func BrowseFolder(ctx context.Context) (string, error) {
	if runtime.GOOS != "darwin" {
		return "", ErrUnsupported
	}
	out, err := exec.CommandContext(ctx, "osascript", "-e", `POSIX path of (choose folder with prompt "Choose a folder to share with HomeCloud")`).Output()
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return "", nil // the user cancelled
	}
	if err != nil {
		return "", err
	}
	return strings.TrimSuffix(strings.TrimSpace(string(out)), "/"), nil
}

func AutostartEnabled() bool { return false }

func SetAutostart(bool) error { return ErrUnsupported }

func SingleInstance() (func(), bool, error) { return func() {}, false, nil }
