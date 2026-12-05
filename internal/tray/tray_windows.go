//go:build windows

package tray

import (
	"context"
	_ "embed"
	"time"

	"fyne.io/systray"
)

var (
	//go:embed icons/online.ico
	iconOnline []byte
	//go:embed icons/offline.ico
	iconOffline []byte
)

// shareSlots is how many shared folders the "Open a shared folder" submenu
// lists; menu items are reused because the tray cannot rebuild submenus.
const shareSlots = 10

const refreshEvery = 3 * time.Second

// Run shows the tray until ctx ends or the user chooses Quit. It must be
// called from the main goroutine.
func Run(ctx context.Context, app App) {
	systray.Run(func() { onReady(ctx, app) }, func() {})
}

func onReady(ctx context.Context, app App) {
	systray.SetIcon(iconOffline)
	systray.SetTitle("HomeCloud")
	systray.SetTooltip("HomeCloud")

	status := systray.AddMenuItem("Starting…", "")
	status.Disable()
	systray.AddSeparator()
	openSite := systray.AddMenuItem("Open HomeCloud", "Open your HomeCloud site")
	manage := systray.AddMenuItem("Manage shared folders…", "Pair this laptop and choose shared folders")
	folders := systray.AddMenuItem("Open a shared folder", "")
	slots := make([]*systray.MenuItem, shareSlots)
	for i := range slots {
		slots[i] = folders.AddSubMenuItem("", "")
		slots[i].Hide()
	}
	systray.AddSeparator()
	pause := systray.AddMenuItemCheckbox("Pause sharing", "Stop advertising this laptop without quitting", false)
	autostart := systray.AddMenuItemCheckbox("Start with Windows", "Start HomeCloud when you sign in", app.Autostart())
	awake := systray.AddMenuItemCheckbox("Keep laptop awake while online", "Prevent sleep while HomeCloud runs", app.KeepAwakeAlways())
	logs := systray.AddMenuItem("View logs", "Open the log folder")
	systray.AddSeparator()
	quit := systray.AddMenuItem("Quit", "Stop HomeCloud")

	var current []ShareLink
	refresh := func() {
		s := app.Status()
		status.SetTitle(s.Text)
		systray.SetTooltip("HomeCloud · " + s.Text)
		if s.Online {
			systray.SetIcon(iconOnline)
		} else {
			systray.SetIcon(iconOffline)
		}
		setChecked(pause, s.Paused)
		setChecked(autostart, app.Autostart())
		setChecked(awake, app.KeepAwakeAlways())

		current = app.Shares()
		if len(current) == 0 {
			folders.Disable()
		} else {
			folders.Enable()
		}
		for i, slot := range slots {
			if i < len(current) {
				slot.SetTitle(current[i].Name)
				slot.Show()
			} else {
				slot.Hide()
			}
		}
	}
	refresh()

	for i, slot := range slots {
		go func() {
			for range slot.ClickedCh {
				if i < len(current) {
					app.OpenFolder(current[i].Path)
				}
			}
		}()
	}

	go func() {
		ticker := time.NewTicker(refreshEvery)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				systray.Quit()
				return
			case <-ticker.C:
				refresh()
			case <-openSite.ClickedCh:
				app.OpenSite()
			case <-manage.ClickedCh:
				app.ManageShares()
			case <-pause.ClickedCh:
				app.SetPaused(!pause.Checked())
				refresh()
			case <-autostart.ClickedCh:
				app.SetAutostart(!autostart.Checked())
				refresh()
			case <-awake.ClickedCh:
				app.SetKeepAwakeAlways(!awake.Checked())
				refresh()
			case <-logs.ClickedCh:
				app.OpenLogs()
			case <-quit.ClickedCh:
				app.Quit()
			}
		}
	}()
}

func setChecked(m *systray.MenuItem, on bool) {
	if on {
		m.Check()
	} else {
		m.Uncheck()
	}
}
