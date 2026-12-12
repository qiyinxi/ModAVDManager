package emu

import (
	"os"
	"syscall"
)

const dataPrefetchSupported = true

// fileFlagSequentialScan tells the cache manager the file is read front to back (read ahead, pages behind are the first
// to go).
const fileFlagSequentialScan = 0x08000000

// openForPrefetch opens path for reading with every share flag, so that neither qemu's own open of the file (read and
// write) nor a delete or rename is ever refused because of the prefetch.
func openForPrefetch(path string) (*os.File, error) {
	name, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	h, err := syscall.CreateFile(name, syscall.GENERIC_READ,
		syscall.FILE_SHARE_READ|syscall.FILE_SHARE_WRITE|syscall.FILE_SHARE_DELETE, nil,
		syscall.OPEN_EXISTING, syscall.FILE_ATTRIBUTE_NORMAL|fileFlagSequentialScan, 0)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	return os.NewFile(uintptr(h), path), nil
}

const (
	threadModeBackgroundBegin = 0x00010000
	threadModeBackgroundEnd   = 0x00020000
)

var (
	prefetchKernel32         = syscall.NewLazyDLL("kernel32.dll")
	procGetCurrentThread     = prefetchKernel32.NewProc("GetCurrentThread")
	procSetThreadPriorityPre = prefetchKernel32.NewProc("SetThreadPriority")
)

// beginBackgroundIO puts the calling thread into background mode (low I/O and memory priority, so reads do not compete
// with qemu and the games for the disk) and returns the call that ends it. The caller holds its OS thread
// (runtime.LockOSThread). When the call fails the thread stays as it is.
func beginBackgroundIO() func() {
	h, _, _ := procGetCurrentThread.Call()
	if r, _, _ := procSetThreadPriorityPre.Call(h, threadModeBackgroundBegin); r == 0 {
		return func() {}
	}
	return func() { procSetThreadPriorityPre.Call(h, threadModeBackgroundEnd) }
}
