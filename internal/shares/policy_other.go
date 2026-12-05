//go:build !windows

package shares

import "os"

// DefaultPolicy blocks system folders on macOS and Linux, which are used only
// for local development. extraTrees adds the agent's own folders.
func DefaultPolicy(extraTrees ...string) Policy {
	p := Policy{
		BlockedTrees: []string{
			"/System", "/Library", "/bin", "/sbin", "/usr", "/etc", "/private/etc", "/dev", "/proc",
		},
	}
	if home, err := os.UserHomeDir(); err == nil {
		p.BlockedTrees = append(p.BlockedTrees, home+"/Library", home+"/.ssh")
		p.BlockedExact = append(p.BlockedExact, home)
	}
	p.BlockedTrees = append(p.BlockedTrees, extraTrees...)
	return p
}

func isNetworkDrive(string) bool { return false }
