//go:build !windows

package tunnel

import "os/exec"

func configureCmd(*exec.Cmd) {}

// bindToAgent is Windows-only; in development cloudflared is stopped by the
// command's context when the agent shuts down.
func bindToAgent(*exec.Cmd) error { return nil }
