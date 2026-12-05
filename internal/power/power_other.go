//go:build !windows

package power

// macOS and Linux are development platforms: no keep-awake, no sleep events.
type noopKeeper struct{}

func newKeeper() keeper { return noopKeeper{} }

func (noopKeeper) Set(bool) {}

func WatchSuspend(func(suspend bool)) (func(), error) { return func() {}, nil }
