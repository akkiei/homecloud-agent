//go:build windows

package power

import (
	"fmt"
	"runtime"
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	kernel32                    = windows.NewLazySystemDLL("kernel32.dll")
	procSetThreadExecutionState = kernel32.NewProc("SetThreadExecutionState")
	powrprof                    = windows.NewLazySystemDLL("powrprof.dll")
	procRegisterSuspendResume   = powrprof.NewProc("PowerRegisterSuspendResumeNotification")
	procUnregisterSuspendResume = powrprof.NewProc("PowerUnregisterSuspendResumeNotification")
)

// Constants from WinBase.h and WinUser.h; x/sys/windows does not define them.
const (
	esContinuous     = 0x80000000
	esSystemRequired = 0x00000001

	deviceNotifyCallback = 2
	pbtAPMSuspend        = 0x4
	pbtAPMResumeSuspend  = 0x7
	pbtAPMResumeAuto     = 0x12
)

// winKeeper owns one locked OS thread, because SetThreadExecutionState
// applies to the calling thread and Go moves goroutines between threads.
type winKeeper struct{ set chan bool }

func newKeeper() keeper {
	k := &winKeeper{set: make(chan bool)}
	go func() {
		runtime.LockOSThread()
		current := false
		for awake := range k.set {
			if awake == current {
				continue
			}
			flags := uintptr(esContinuous)
			if awake {
				flags |= esSystemRequired
			}
			procSetThreadExecutionState.Call(flags)
			current = awake
		}
	}()
	return k
}

func (k *winKeeper) Set(awake bool) { k.set <- awake }

type subscribeParams struct {
	callback uintptr
	context  uintptr
}

var (
	cbOnce  sync.Once
	cbPtr   uintptr
	cbMu    sync.Mutex
	cbFuncs func(suspend bool)
)

// WatchSuspend calls fn(true) just before the laptop sleeps and fn(false)
// after it wakes. The returned function stops watching.
func WatchSuspend(fn func(suspend bool)) (func(), error) {
	cbOnce.Do(func() {
		cbPtr = windows.NewCallback(func(_, typ, _ uintptr) uintptr {
			cbMu.Lock()
			f := cbFuncs
			cbMu.Unlock()
			if f == nil {
				return 0
			}
			switch typ {
			case pbtAPMSuspend:
				go f(true)
			case pbtAPMResumeAuto, pbtAPMResumeSuspend:
				go f(false)
			}
			return 0
		})
	})
	cbMu.Lock()
	cbFuncs = fn
	cbMu.Unlock()

	params := subscribeParams{callback: cbPtr}
	var handle uintptr
	r, _, err := procRegisterSuspendResume.Call(deviceNotifyCallback, uintptr(unsafe.Pointer(&params)), uintptr(unsafe.Pointer(&handle)))
	if r != 0 {
		return func() {}, fmt.Errorf("power: register suspend notification: %w", err)
	}
	return func() {
		procUnregisterSuspendResume.Call(handle)
		cbMu.Lock()
		cbFuncs = nil
		cbMu.Unlock()
	}, nil
}
