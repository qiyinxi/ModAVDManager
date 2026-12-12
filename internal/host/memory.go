package host

// ProcessMemory is the memory of one process, in bytes.
type ProcessMemory struct {
	Commit     uint64 // private commit charge (Task Manager's "Commit size")
	PeakCommit uint64 // OS PeakPagefileUsage at this read, not a sampled maximum or a final exit counter
	WorkingSet uint64 // in physical memory now
	PageFaults uint64 // page faults (soft and hard) since the process started
}

// SystemMemory is the memory of the computer, in bytes.
type SystemMemory struct {
	TotalPhys   uint64
	AvailPhys   uint64
	CommitLimit uint64 // physical memory plus page files
	Committed   uint64
}

// ProcessCounters is one process of ProcessSnapshot: name, identity and memory counters, in bytes and counts since
// the process started. No command line or path.
type ProcessCounters struct {
	PID        uint32
	Name       string // executable file name
	Created    uint64 // as Process.Created
	CPUTime    uint64 // kernel and user time in 100 ns units
	PageFaults uint64 // soft and hard
	HardFaults uint64 // the faults that had to read from disk
	WorkingSet uint64
	Commit     uint64 // private commit charge
}

// Paging is how many pages the computer has read from disk to resolve hard faults (\Memory\Pages Input/sec counted
// up) and written out to disk (\Memory\Pages Output/sec) since it started. Only differences between two reads mean
// something.
type Paging struct {
	PagesIn  uint64
	PagesOut uint64
}

// PagingQuery reads Paging again and again (OpenPaging). Not safe for concurrent use.
type PagingQuery interface {
	Read() (Paging, error)
	Close()
}

// Power sources of PowerStatus.AC.
const (
	PowerUnknown = iota
	PowerAC
	PowerBattery
)

// PowerStatus is where the computer's power comes from (GetSystemPowerStatus).
type PowerStatus struct {
	AC         int  // PowerUnknown, PowerAC or PowerBattery
	HasBattery bool // false: no system battery (a desktop) or unknown
	Percent    int  // battery charge, -1 when unknown
	Saver      bool // battery saver is on
}

// WindowState is the state of an emulator process's main window (EmulatorWindowState).
type WindowState struct {
	Windows    int  // main window and side toolbar found; 0 for a headless instance
	Visible    bool // the main window is shown (not hidden by the boss key or the like)
	Minimized  bool // the main window is minimized
	Foreground bool // a window of the process is the foreground window
}
