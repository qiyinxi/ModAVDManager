//go:build !windows

package host

// ProcessSnapshot calls NtQuerySystemInformation(SystemProcessInformation) on Windows.
func ProcessSnapshot() ([]ProcessCounters, error) { return nil, errUnsupported }

// OpenPaging opens the Windows performance counters \Memory\Pages Input/sec and Pages Output/sec.
func OpenPaging() (PagingQuery, error) { return nil, errUnsupported }

// GetPowerStatus calls GetSystemPowerStatus on Windows.
func GetPowerStatus() (PowerStatus, error) {
	return PowerStatus{AC: PowerUnknown, Percent: -1}, errUnsupported
}

// EmulatorWindowState reads the emulator's main window on Windows.
func EmulatorWindowState(uint32) (WindowState, error) { return WindowState{}, errUnsupported }
