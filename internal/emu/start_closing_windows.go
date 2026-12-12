//go:build windows

package emu

import (
	"fmt"
	"syscall"
	"unsafe"

	"modavd/internal/host"
)

var openBootEvent = syscall.NewLazyDLL("kernel32.dll").NewProc("OpenEventW")

// QEMU keeps this manual-reset event signaled from window close to process
// exit. Ordinary window hiding, minimizing and bridge restarts do not set it.
func bootWindowClosing(q host.Process) bool {
	if q.PID == 0 || q.Created == 0 {
		return false
	}
	name, _ := syscall.UTF16PtrFromString(fmt.Sprintf("Local\\ModAVD.BootClosing.%d.%d", q.PID, q.Created))
	event, _, _ := openBootEvent.Call(syscall.SYNCHRONIZE, 0, uintptr(unsafe.Pointer(name)))
	if event == 0 {
		return false
	}
	defer syscall.CloseHandle(syscall.Handle(event))
	state, err := syscall.WaitForSingleObject(syscall.Handle(event), 0)
	return err == nil && state == syscall.WAIT_OBJECT_0
}
