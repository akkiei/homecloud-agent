//go:build windows

package desktop

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

const runKey = `Software\Microsoft\Windows\CurrentVersion\Run`

func shellOpen(target string) error {
	verb, err := windows.UTF16PtrFromString("open")
	if err != nil {
		return err
	}
	file, err := windows.UTF16PtrFromString(target)
	if err != nil {
		return err
	}
	return windows.ShellExecute(0, verb, file, nil, nil, windows.SW_SHOWNORMAL)
}

func OpenURL(u string) error { return shellOpen(u) }

func OpenFolder(path string) error { return shellOpen(path) }

func OpenPowerSettings() error { return shellOpen("ms-settings:powersleep") }

// folderPicker uses PowerShell's FolderBrowserDialog, which needs no cgo.
// A topmost owner form keeps the dialog above the browser.
const folderPicker = `Add-Type -AssemblyName System.Windows.Forms
$owner = New-Object System.Windows.Forms.Form -Property @{TopMost = $true}
$d = New-Object System.Windows.Forms.FolderBrowserDialog
$d.Description = 'Choose a folder to share with HomeCloud'
$d.UseDescriptionForTitle = $true
if ($d.ShowDialog($owner) -eq [System.Windows.Forms.DialogResult]::OK) {
  [Console]::OutputEncoding = [System.Text.Encoding]::UTF8
  [Console]::Out.Write($d.SelectedPath)
}`

func BrowseFolder(ctx context.Context) (string, error) {
	cmd := exec.CommandContext(ctx, "powershell.exe", "-NoProfile", "-NonInteractive", "-STA", "-ExecutionPolicy", "Bypass", "-Command", folderPicker)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: windows.CREATE_NO_WINDOW}
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("desktop: folder picker: %w", err)
	}
	return strings.TrimSpace(string(out)), nil
}

func AutostartEnabled() bool {
	k, err := registry.OpenKey(registry.CURRENT_USER, runKey, registry.QUERY_VALUE)
	if err != nil {
		return false
	}
	defer k.Close()
	_, _, err = k.GetStringValue(AppName)
	return err == nil
}

// SetAutostart adds or removes the per-user Run entry for this exe.
func SetAutostart(on bool) error {
	k, _, err := registry.CreateKey(registry.CURRENT_USER, runKey, registry.SET_VALUE)
	if err != nil {
		return fmt.Errorf("desktop: open Run key: %w", err)
	}
	defer k.Close()
	if !on {
		if err := k.DeleteValue(AppName); err != nil && !errors.Is(err, registry.ErrNotExist) {
			return fmt.Errorf("desktop: remove Run value: %w", err)
		}
		return nil
	}
	exe, err := os.Executable()
	if err != nil {
		return fmt.Errorf("desktop: locate exe: %w", err)
	}
	return k.SetStringValue(AppName, `"`+exe+`"`)
}

// SingleInstance takes the session mutex. alreadyRunning is true when
// another agent holds it; release frees it on exit.
func SingleInstance() (release func(), alreadyRunning bool, err error) {
	name, err := windows.UTF16PtrFromString(MutexName)
	if err != nil {
		return func() {}, false, err
	}
	h, err := windows.CreateMutex(nil, false, name)
	if errors.Is(err, windows.ERROR_ALREADY_EXISTS) {
		if h != 0 {
			windows.CloseHandle(h)
		}
		return func() {}, true, nil
	}
	if err != nil {
		return func() {}, false, fmt.Errorf("desktop: create mutex: %w", err)
	}
	return func() { windows.CloseHandle(h) }, false, nil
}
