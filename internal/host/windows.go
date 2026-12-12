//go:build windows

package host

import (
	"context"
	"os"
	"os/exec"
	"time"

	"modavd/internal/win"
)

// Windows owns its native types, process methods and child-handle state.
type Process = win.Process
type Listener = win.Listener
type StartOptions = win.StartOptions
type FileLock = win.FileLock
type L3Group = win.L3Group
type CoreClass = win.CoreClass

const SpawnHelperArg = win.SpawnHelperArg
const HideConsole = win.HideConsole

// SetOrphanHelper updates the Windows backend's single helper setting.
func SetOrphanHelper(path string) { win.OrphanHelper = path }

func HideConsoleCmd(cmd *exec.Cmd) { win.HideConsoleCmd(cmd) }

func ListProcesses() ([]Process, error)      { return win.ListProcesses() }
func FindProcess(pid uint32) (Process, bool) { return win.FindProcess(pid) }
func ProcessName(pid uint32) string          { return win.ProcessName(pid) }
func KillTree(p Process) error               { return win.KillTree(p) }

// GetProcessMemory reads the memory counters of p; an error when p is gone or cannot be opened.
func GetProcessMemory(p Process) (ProcessMemory, error) {
	commit, peak, ws, faults, err := p.Memory()
	return ProcessMemory{Commit: commit, PeakCommit: peak, WorkingSet: ws, PageFaults: faults}, err
}

// ProcessSnapshot reads every process's name and memory counters in one system call (no command lines or paths).
func ProcessSnapshot() ([]ProcessCounters, error) {
	ps, err := win.SystemProcesses()
	out := make([]ProcessCounters, len(ps))
	for k, p := range ps {
		out[k] = ProcessCounters(p)
	}
	return out, err
}

// OpenPaging opens the performance counters behind Paging.
func OpenPaging() (PagingQuery, error) {
	q, err := win.OpenPaging()
	if err != nil {
		return nil, err
	}
	return pagingQuery{q}, nil
}

type pagingQuery struct{ q *win.PagingQuery }

func (p pagingQuery) Read() (Paging, error) {
	in, out, err := p.q.Read()
	return Paging{PagesIn: in, PagesOut: out}, err
}

func (p pagingQuery) Close() { p.q.Close() }

// GetPowerStatus reads where the computer's power comes from.
func GetPowerStatus() (PowerStatus, error) {
	ac, flag, percent, saver, err := win.PowerStatus()
	if err != nil {
		return PowerStatus{AC: PowerUnknown, Percent: -1}, err
	}
	return powerStatusOf(ac, flag, percent, saver), nil
}

// powerStatusOf reads SYSTEM_POWER_STATUS: ACLineStatus 0 offline / 1 online / 255 unknown; BatteryFlag 128 no
// system battery, 255 unknown; BatteryLifePercent 255 unknown.
func powerStatusOf(ac, flag, percent uint8, saver bool) PowerStatus {
	s := PowerStatus{AC: PowerUnknown, Percent: -1, Saver: saver}
	switch ac {
	case 0:
		s.AC = PowerBattery
	case 1:
		s.AC = PowerAC
	}
	s.HasBattery = flag != 128 && flag != 255
	if s.HasBattery && percent <= 100 {
		s.Percent = int(percent)
	}
	return s
}

// EmulatorWindowState reads the state of emulator process pid's main window.
func EmulatorWindowState(pid uint32) (WindowState, error) {
	s, err := win.EmulatorWindowState(pid)
	return WindowState(s), err
}

// GetSystemMemory reads the computer's physical memory and commit charge.
func GetSystemMemory() (SystemMemory, error) {
	total, avail, limit, committed, err := win.SystemMemory()
	return SystemMemory{TotalPhys: total, AvailPhys: avail, CommitLimit: limit, Committed: committed}, err
}

func StartDetached(exe string, args []string, opt StartOptions) (Process, error) {
	return win.StartDetached(exe, args, opt)
}

func StartOrphan(exe string, args []string, opt StartOptions) (Process, error) {
	return win.StartOrphan(exe, args, opt)
}

func SpawnHelperMain(args []string, stdout *os.File) int {
	return win.SpawnHelperMain(args, stdout)
}

func TryLock(path string) (*FileLock, bool, error) { return win.TryLock(path) }
func Lock(path string, timeout time.Duration) (*FileLock, bool, error) {
	return win.Lock(path, timeout)
}
func ExclusiveLockHeld(path string) (bool, error) { return win.ExclusiveLockHeld(path) }

func RunBound(ctx context.Context, exe string, args ...string) ([]byte, []byte, *os.ProcessState, error) {
	return win.RunBound(ctx, exe, args...)
}

func Listeners() ([]Listener, error)             { return win.Listeners() }
func ListenerPID(port int) (uint32, bool, error) { return win.ListenerPID(port) }
func BusyPorts(ports []int) ([]int, error)       { return win.BusyPorts(ports) }

// OddListenerState is the state other than LISTEN the listener table has shown for port, if any.
func OddListenerState(port int) (uint32, bool) { return win.OddListenerState(port) }

func SetAboveNormalPriority(p Process) error             { return win.SetAboveNormalPriority(p) }
func SetAffinity(p Process, mask uint64) error           { return win.SetAffinity(p, mask) }
func GetAffinity(p Process) (uint64, error)              { return win.GetAffinity(p) }
func L3Groups() []L3Group                                { return win.L3Groups() }
func SharedMemoryExists(name string) bool                { return win.SharedMemoryExists(name) }
func SharedMemoryHolders(name string) ([]Process, error) { return win.SharedMemoryHolders(name) }
func DiskFree(path string) (uint64, error)               { return win.DiskFree(path) }
func GetCompressedFileSize(path string) (uint64, error)  { return win.GetCompressedFileSize(path) }
func AllocatedFileBytes(path string) (uint64, error)     { return win.GetCompressedFileSize(path) }
func ReplaceFileDurable(src, dst string) error           { return win.MoveFileReplaceThrough(src, dst) }
func VolumeFileSystem(path string) (string, error)       { return win.VolumeFileSystem(path) }
func MoveFileReplaceThrough(src, dst string) error       { return win.MoveFileReplaceThrough(src, dst) }
func Protect(data, entropy []byte) ([]byte, error)       { return win.Protect(data, entropy) }
func Unprotect(data, entropy []byte) ([]byte, error)     { return win.Unprotect(data, entropy) }
func SetEmulatorWindowsVisible(pid uint32, visible bool) (int, error) {
	return win.SetEmulatorWindowsVisible(pid, visible)
}
func EmulatorWindowsShown(pid uint32) (bool, int, error) { return win.EmulatorWindowsShown(pid) }
func GetConsoleWindow() uintptr                          { return win.GetConsoleWindow() }
func MessageBox(message string) error                    { return win.MessageBox(message) }
func OpenStableRead(path string) (*os.File, error)       { return win.OpenStableRead(path) }
func FileChangeStamp(f *os.File) string                  { return win.FileChangeStamp(f) }

func TerminateRefused(p Process) bool { return win.TerminateRefused(p) }

// CoreClasses are the efficiency classes of the host's cores, nil when unreadable.
func CoreClasses() []CoreClass { return win.CoreClasses() }

// DisableExecutionThrottling turns EcoQoS off for p; errs.Unsupported on a Windows without the switch.
func DisableExecutionThrottling(p Process) error { return win.DisableExecutionThrottling(p) }

// InfoBox displays an informational message with the Windows backend.
func InfoBox(message string) error { return win.InfoBox(message) }

// MonotonicMS is a millisecond counter that every process reads the same way and that wall-clock changes do not move
// (Windows: GetTickCount64, which counts the time the computer slept).
func MonotonicMS() int64 { return win.TickCount64() }
