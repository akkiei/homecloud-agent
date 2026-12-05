// Package tray shows the HomeCloud icon and menu in the Windows taskbar.
package tray

// Status is what the first menu line and the icon show.
type Status struct {
	Text   string
	Online bool
	Paused bool
}

type ShareLink struct {
	Name string
	Path string
}

// App is the running agent as the tray sees it.
type App interface {
	Status() Status
	Shares() []ShareLink
	OpenSite()
	ManageShares()
	OpenFolder(path string)
	SetPaused(bool)
	Autostart() bool
	SetAutostart(bool)
	KeepAwakeAlways() bool
	SetKeepAwakeAlways(bool)
	OpenLogs()
	Quit()
}
