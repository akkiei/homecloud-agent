//go:build !windows

package thumbs

import "os/exec"

func configureCmd(*exec.Cmd) {}
