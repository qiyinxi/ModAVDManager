// Copyright 2026 Ji Mao Cai
// SPDX-License-Identifier: AGPL-3.0-or-later

package win

import (
	"syscall"
	"time"
	"unsafe"
)

type CPUTimes struct{ Idle, Kernel, User, DPC, Interrupt uint64 }

// ProcessorTimes sums SYSTEM_PROCESSOR_PERFORMANCE_INFORMATION across logical processors.
// Kernel includes idle, interrupts and DPCs; User + Kernel is the elapsed capacity.
func ProcessorTimes() (CPUTimes, bool) {
	type processor struct {
		Idle, Kernel, User, DPC, Interrupt uint64
		InterruptCount, padding            uint32
	}
	const size = unsafe.Sizeof(processor{})
	for n := 64; n <= 4096; n *= 2 {
		buf := make([]processor, n)
		var used uint32
		st, _, _ := procNtQuerySystemInformation.Call(8, uintptr(unsafe.Pointer(&buf[0])), uintptr(n)*size, uintptr(unsafe.Pointer(&used)))
		if uint32(st) == statusInfoLengthMismatch || uint32(st) == statusBufferTooSmall {
			continue
		}
		if st != 0 || used == 0 || uintptr(used)%size != 0 || uintptr(used) > uintptr(n)*size {
			return CPUTimes{}, false
		}
		var sum CPUTimes
		for _, p := range buf[:uintptr(used)/size] {
			sum.Idle += p.Idle
			sum.Kernel += p.Kernel
			sum.User += p.User
			sum.DPC += p.DPC
			sum.Interrupt += p.Interrupt
		}
		return sum, true
	}
	return CPUTimes{}, false
}

var getShellWindow = moduser32.NewProc("GetShellWindow")
var sendMessageTimeout = moduser32.NewProc("SendMessageTimeoutW")

func DesktopResponse() (string, int64) {
	start := time.Now()
	hwnd, _, _ := getShellWindow.Call()
	if hwnd == 0 {
		return "unavailable", time.Since(start).Milliseconds()
	}
	var result uintptr
	// WM_NULL, SMTO_BLOCK | SMTO_ABORTIFHUNG. Probe the shell, not the system desktop window.
	ok, _, e := sendMessageTimeout.Call(hwnd, 0, 0, 0, 3, 200, uintptr(unsafe.Pointer(&result)))
	status := "ok"
	if ok == 0 {
		status = "no_response"
		if e == syscall.Errno(1460) {
			status = "timeout"
		}
	}
	return status, time.Since(start).Milliseconds()
}
