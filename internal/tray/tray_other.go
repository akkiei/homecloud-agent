//go:build !windows

package tray

import "context"

// Run has no tray outside Windows (development); it waits for ctx.
func Run(ctx context.Context, _ App) {
	<-ctx.Done()
}
