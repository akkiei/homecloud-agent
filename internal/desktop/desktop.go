// Package desktop wraps the operating-system features the agent uses:
// opening links and folders, the folder picker, start at sign-in, and the
// single-instance lock.
package desktop

import "errors"

// ErrUnsupported is returned where the feature exists only on Windows.
var ErrUnsupported = errors.New("desktop: not supported on this OS")

// AppName names the Run registry value and the single-instance mutex. The
// installer's AppMutex setting must use the same mutex name.
const AppName = "HomeCloud"

// MutexName is the session-local mutex held while the agent runs.
const MutexName = "HomeCloudAgent"
