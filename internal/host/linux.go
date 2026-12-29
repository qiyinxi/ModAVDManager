//go:build linux && amd64

package host

import (
	"context"
	"os"

	"modavd/internal/linux"
	"modavd/internal/posix"
)

type Process = linux.Process
type Listener = linux.Listener
type StartOptions = linux.StartOptions

const SpawnHelperArg = linux.SpawnHelperArg

func SetOrphanHelper(path string) { linux.SetOrphanHelper(path) }

func ListProcesses() ([]Process, error)      { return linux.ListProcesses() }
func FindProcess(pid uint32) (Process, bool) { return linux.FindProcess(pid) }
func ProcessName(pid uint32) string          { return linux.ProcessName(pid) }
func KillTree(p Process) error               { return linux.KillTree(p) }

func StartDetached(exe string, args []string, opt StartOptions) (Process, error) {
	return linux.StartDetached(exe, args, opt)
}

func StartOrphan(exe string, args []string, opt StartOptions) (Process, error) {
	return linux.StartOrphan(exe, args, opt)
}

func SpawnHelperMain(args []string, stdout *os.File) int {
	return linux.SpawnHelperMain(args, stdout)
}

func Listeners() ([]Listener, error)             { return linux.Listeners() }
func ListenerPID(port int) (uint32, bool, error) { return linux.ListenerPID(port) }
func BusyPorts(ports []int) ([]int, error)       { return linux.BusyPorts(ports) }

func DiskFree(path string) (uint64, error) { return posix.AvailableBytes(path) }
func MonotonicMS() int64                   { return linux.MonotonicMS() }

// KVMGuestIBT reports whether KVM offers its guests Indirect Branch Tracking.
func KVMGuestIBT() (bool, error) { return linux.KVMGuestIBT() }

// Windows listener quirks and macOS Metal devices do not apply on Linux.
func OddListenerState(int) (uint32, bool)            { return 0, false }
func MetalDevices(context.Context) ([]string, error) { return nil, errUnsupported }
