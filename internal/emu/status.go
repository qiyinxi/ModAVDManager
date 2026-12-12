package emu

// Queries: list / info and the InstanceInfo every result carries. Port of AUTO-MAS manager.py getInfo / _status_of /
// _device_info / instance_options.

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sync"
	"time"

	"modavd/internal/avd"
	"modavd/internal/host"
	"modavd/internal/jsonord"
	"modavd/internal/root"
)

// qemuScan, when a test sets it, replaces the process scan behind List, Info, StopTargets and qemuOf (not findQemu), so
// a test sees exactly the qemu processes it wants. nil: the real scan of the Manager's root. The real scan does not
// take another root's mas_<i> for the test root's (adb.QemuBelongsTo: the runtime file in
// %LOCALAPPDATA%\Temp\avd\running, before it exists the run lock in the instance directory), but a test should not
// depend on what runs on the machine either.
var qemuScan func(indexes []int) map[int]host.Process

// statusBooted is the getprop of instanceInfo; a test replaces it. answered: adb reached the guest at all (the
// getprop ran, whatever it printed); false when the device is offline or unknown to the server.
var statusBooted = func(m *Manager, ctx context.Context, i int) (booted, answered bool) {
	return m.bootProbe(ctx, i, statusAdbTimeout, true)
}

// closingItself: a running, not booted instance that no modavd is starting, stopping or bridging is going down by
// itself (its window was closed, Android was powered off inside): no unfinished modavd boot of this qemu (setup
// marker; a start in progress holds the start lock anyway) and adb no longer reaches the guest. Measured 11-13 on a
// windowed instance: after WM_CLOSE the guest says sys.powerctl=shutdown, adb loses it at ~3 s and qemu exits at
// ~7.5 s; that gap read as "starting" (开机中). A guest reboot reads the same until its adbd is back (seconds), then
// "starting" again; so does a qemu launched outside modavd until its adbd is up. So does an emulator that hangs, for as
// long as it hangs (no longer ended for it, ModAVD/ModAVD#352): InstanceInfo.ClosingItself tells this from a stop that
// some modavd runs, so the manager keeps 强制关机 open.
func (m *Manager) closingItself(i int, p host.Process, answered bool, now time.Time) bool {
	if answered {
		return false
	}
	mk, ok := m.readSetupMarker(i)
	use, _ := setupMarkerUse(mk, ok, p, now)
	return !use
}

// qemus is the process scan of the queries: qemuScan when a test set it, else m.scanQemu.
func (m *Manager) qemus(indexes []int) (map[int]host.Process, error) {
	if qemuScan != nil {
		return qemuScan(indexes), nil
	}
	return m.scanQemu(indexes)
}

// qemuOf is the qemu process of instance i of m's root, through qemuScan.
func (m *Manager) qemuOf(i int) (host.Process, bool, error) {
	procs, err := m.qemus([]int{i})
	if err != nil {
		return host.Process{}, false, err
	}
	p, ok := procs[i]
	return p, ok, nil
}

// StopTargets is a sorted snapshot of this root's running instances and instances
// busy with creation or a bridge task's restart, including gaps without qemu. The process
// scan, metadata and locks need no adb: List would start the private server and
// ask each instance, up to 5 s out of a 30 s shutdown budget.
func (m *Manager) StopTargets(ctx context.Context) ([]int, error) {
	if err := requireLifecycle(); err != nil {
		return nil, err
	}
	if err := ctxErr(ctx); err != nil {
		return nil, err
	}
	insts, err := avd.List(m.Root)
	if err != nil {
		return nil, err
	}
	indexes := make([]int, len(insts))
	for k, in := range insts {
		indexes[k] = in.Index
	}
	procs, err := m.qemus(indexes)
	if err != nil {
		return nil, err
	}
	targets := make([]int, 0, len(indexes))
	for _, i := range indexes {
		if _, ok := procs[i]; !ok {
			if state, _, _ := m.creation(i); state != creationCreating && !m.lockHeld(i, bridgeBootLock) {
				continue
			}
		}
		targets = append(targets, i)
	}
	slices.Sort(targets)
	return slices.Compact(targets), nil
}

// List is every instance with its status (one process scan, getprop only for running ones).
func (m *Manager) List(ctx context.Context) (*ListResult, error) {
	if err := requireLifecycle(); err != nil {
		return nil, err
	}
	insts, err := avd.List(m.Root)
	if err != nil {
		return nil, err
	}
	indexes := make([]int, len(insts))
	for k, in := range insts {
		indexes[k] = in.Index
	}
	procs, err := m.qemus(indexes)
	if err != nil {
		return nil, err
	}
	res := &ListResult{RootInfo: m.RootInfo(), Instances: make([]InstanceInfo, len(insts))}
	// AUTO-MAS asks the running instances one after another; each getprop may take up to statusAdbTimeout, so ask them
	// all at once (re-registration is serialized per serial inside adb.Client anyway). A private server that is down
	// is started once here first, not by every getprop at the same time. Its failure shows in the getprops.
	if len(procs) > 0 {
		m.ADB.EnsureServer(ctx, privateServerWait)
	}
	var wg sync.WaitGroup
	for k, in := range insts {
		var p *host.Process
		if q, ok := procs[in.Index]; ok {
			p = &q
		}
		wg.Go(func() { res.Instances[k] = m.instanceInfo(ctx, in, p, nil) })
	}
	wg.Wait()
	return res, nil
}

// Info is one instance. errs.NotFound when it does not exist.
func (m *Manager) Info(ctx context.Context, i int) (*InstanceInfo, error) {
	if err := requireLifecycle(); err != nil {
		return nil, err
	}
	in, err := m.instance(i)
	if err != nil {
		return nil, err
	}
	var p *host.Process
	q, ok, err := m.qemuOf(i)
	if err != nil {
		return nil, err
	}
	if ok {
		p = &q
	}
	info := m.instanceInfo(ctx, in, p, nil)
	return &info, nil
}

// instanceInfo builds the InstanceInfo of in. p is its qemu process when running. booted, when not nil, is the
// already known boot state (skips the getprop).
func (m *Manager) instanceInfo(ctx context.Context, in *avd.Instance, p *host.Process, booted *bool) InstanceInfo {
	i := in.Index
	ports := m.Root.Ports()
	info := InstanceInfo{
		Index:      i,
		Name:       in.Name,
		Title:      in.Title,
		Serial:     ports.Serial(i),
		AdbAddress: fmt.Sprintf("127.0.0.1:%d", ports.Adb(i)),
		Ports:      Ports{Console: ports.Console(i), Adb: ports.Adb(i), Grpc: ports.Grpc(i)},
		Screencap:  Screencap{Shm: shmName(ports, i)},
		Path:       in.Dir,
	}
	// create's setup (createinit.go) is read before the getprop, which may wait up to statusAdbTimeout: its shutdown
	// is what makes the getprop wait, and a setup that ends meanwhile would leave the qemu of the snapshot with no
	// creation state, read as "starting"
	info.Creation, info.CreationError, info.CreationLog = m.creation(i)
	if info.Creation == creationCreating {
		info.CreationProgress = m.createPercent(i)
	}
	closing := false
	if p != nil {
		info.Running = true
		m.RecoverOverlay(i) // layer 4 of overlay.go: windows left disabled by an overlay that is gone
		info.Window, _ = qemuWindowed(*p)
		info.PID = int(p.PID)
		if t := p.StartedAt(); !t.IsZero() {
			info.StartedAt = t.Format(time.RFC3339)
			info.StartedAtMS = t.UnixMilli()
		}
		answered := true
		if booted != nil {
			info.Booted = *booted
		} else {
			info.Booted, answered = statusBooted(m, ctx, i)
		}
		closing = !info.Booted && m.closingItself(i, *p, answered, time.Now())
		// Only for a running instance: the name is per console port, not per root, so an offline instance would
		// report another root's mapping on the same port.
		info.Screencap.ShmReady = host.SharedMemoryExists(info.Screencap.Shm)
	}
	info.Status = statusOf(info.Running, info.Booted)
	startHeld := m.lockHeld(i, "start")
	// Booted is Android's own state and stays as it is; online also needs the after-boot setup of this boot to be done
	// (bootready.go). Not for the result of Start itself (booted known): it is built right after the setup.
	if info.Status == StatusOnline && booted == nil {
		setup := m.bootSetupOf(i, *p, startHeld, time.Now(), m.guestBootIDOf(ctx, i), "")
		if !setup.Ready {
			info.Status, info.SetupStep, info.SetupProgress = StatusStarting, setup.Step, setup.Progress
		}
		info.SetupUnfinished = setup.Unfinished
	}
	info.Busy = busyOf(m.stopping(i), startHeld, m.lockHeld(i, "bridge"))
	// The bridge's startup task (bridgeboot.go): during its first boot the boot speaks for itself as above; once that
	// boot is set up, the task is starting until it ends (the bridge's step, its restarts, the gaps without qemu), on
	// the task's one bar.
	if task, ok := m.readBridgeBoot(i); booted == nil && ok && (task.SetUp || task.Restarting) {
		info.Status, info.Busy = StatusStarting, "starting"
		info.SetupStep, info.SetupProgress, info.SetupUnfinished = task.Step, task.Done*100/progressTotal, ""
		if task.Restarting && !info.Booted {
			info.SetupStep = "bridge-restart"
		}
	}
	if info.Busy == "" && closing {
		info.Busy, info.ClosingItself = "stopping", true
	}
	if info.Status != StatusOnline {
		info.BootProgress = min(m.startBar(i, startHeld), progressTotal-1)
	}
	// "creating" overrides what the boots of that setup look like from outside
	switch info.Creation {
	case creationCreating:
		info.Status, info.Busy, info.ClosingItself = StatusCreating, "creating", false
		info.SetupStep, info.SetupProgress, info.SetupUnfinished, info.BootProgress = "", 0, "", 0
	case creationFailed:
		info.Status = StatusCreateFailed
		info.SetupStep, info.SetupProgress, info.SetupUnfinished, info.BootProgress = "", 0, "", 0
	}

	cfg := InstanceConfig{Engine: in.EngineKind(), MemoryMB: avd.MemoryFor(m.Root, i), FPS: in.FPS(), Resolution: in.Resolution()}
	if p, ok := root.ImageProfileForSystemDir(in.Config.Value("image.sysdir.1")); ok {
		cfg.ImageProfile = p.ID
	}
	if n, ok := in.CPU(); ok {
		cfg.CPU = n
	}
	if n, ok := in.DataPartitionGB(); ok {
		cfg.DataPartitionGB = n
	}
	meta := m.Root.InstanceMeta(i)
	cfg.DPISetting = avd.DPIMeta(meta)
	cfg.Width, cfg.Height, cfg.DPI = in.Display(cfg.DPISetting)
	cfg.Orientation = in.Orientation()
	info.Regional = regionalConfig(meta)
	cfg.DataDiskMode = avd.DataDiskManual
	if avd.DataDiskAutoMeta(meta) {
		cfg.DataDiskMode = avd.DataDiskAuto
	}
	cfg.Sound = avd.SoundModeMeta(meta)
	cfg.AppKeepalive = keepBackgroundApps(meta)
	info.Config = cfg

	if meta != nil {
		info.Diagnostics, _ = meta.Get("diagnostics").BoolVal()
		info.DiagnosticsSince = metaText(meta.Get("diagnosticsSince"))
		info.Initialized = metaTruthy(meta.Get("initialized"))
		info.Launcher = metaText(meta.Get("launcher"))
		info.Renderer = metaText(meta.Get("renderer"))
		info.SoftwareRenderer = metaTruthy(meta.Get("softwareRenderer"))
		info.AppProxy = appProxySummary(meta)
		store := playStoreRecord(meta)
		info.PlayStore, info.PlayStorePartial = store == playStoreInstalled, store == playStorePartial
		ramdisk := kernelSURamdiskPath(m.Root, i)
		info.KernelSU = kernelSURecord(meta) && regularFile(ramdisk) && regularFile(ramdisk+".json")
		info.KernelSUPartial = !info.KernelSU && (kernelSURecord(meta) || kernelSUHasGuestData(meta) || regularFile(ramdisk))
		info.GLES32 = gles32Record(meta)
	}
	info.BossKey = m.bossKeyOf(i)
	hostFree := int64(-1)
	if n, err := hostDiskFree(in.Dir); err == nil {
		hostFree = int64(min(n, uint64(1)<<62))
	}
	info.DataSpace = dataSpaceInfo(i, meta, cfg.DataPartitionGB, hostFree)
	info.DataSpace.HostBytes = hostDataBytes(in.Dir)
	info.Bridge = m.bridgeState(ctx, i, in.Config, info.Booted, info.Initialized)
	return info
}

// statusOf maps the two observations to a Status (AUTO-MAS _status_of without the freeze marker, which only lives in
// AUTO-MAS's watchdog).
func statusOf(running, booted bool) Status {
	switch {
	case !running:
		return StatusOffline
	case booted:
		return StatusOnline
	default:
		return StatusStarting
	}
}

// busyOf: a stop that runs wins over a start (a stop does not wait for a start, and ends it). The bridge install
// wins over both: it stops and starts the instance itself, a cold boot or two, while holding the bridge lock.
func busyOf(stopping, starting, bridging bool) string {
	switch {
	case bridging:
		return "bridging"
	case stopping:
		return "stopping"
	case starting:
		return "starting"
	default:
		return ""
	}
}

// Bridge states (InstanceInfo.Bridge).
const (
	bridgeStateOff       = "off"       // instances.<i>.bridge is false: no start installs it
	bridgeStatePending   = "pending"   // wanted and not there yet: the next start modavd launches installs it
	bridgeStateInstalled = "installed" // the booted guest runs it
	bridgeStateUnknown   = "unknown"   // off or still booting with the marker: installed, or not yet (see bridgeState)
)

// bridgeState is InstanceInfo.Bridge. Only a booted guest tells installed from not (one getprop, statusAdbTimeout).
// The boot marker stays for as long as the bridge is installed (it keeps the system writable), so on an instance that
// is off or still booting the marker alone means "installed, or the last install failed": unknown. Pending there is
// what a start would install for sure: no marker yet (it places one first), or the marker of an instance whose first
// boot (which comes before the install) has not run. cfg is the instance's config.ini as List read it: a poll opens no
// file of its own for this (bridgeGuestSupported).
func (m *Manager) bridgeState(ctx context.Context, i int, cfg *avd.Ini, booted, initialized bool) string {
	if !m.bridgeWanted(i, cfg) {
		return bridgeStateOff
	}
	if booted {
		switch b := m.guestBridgeWithin(ctx, i, statusAdbTimeout); {
		case b == bridgeProp:
			return bridgeStateInstalled
		case b != "":
			return bridgeStatePending
		}
		return bridgeStateUnknown
	}
	if !regularFile(bridgeMarker(m.Root, i)) || !initialized {
		return bridgeStatePending
	}
	return bridgeStateUnknown
}

// lockHeld: some process (this one included: the lock is per handle) holds lock kind of instance i right now.
//
// It looks with a shared byte-range lock (host.ExclusiveLockHeld), so concurrent queries never take each other for
// the process that holds the lock. Where that probe is not available it takes the lock itself for an instant.
func (m *Manager) lockHeld(i int, kind string) bool {
	path := m.lockPath(i, kind)
	if held, err := host.ExclusiveLockHeld(path); err == nil {
		return held
	}
	l, ok, err := host.TryLock(path)
	if err != nil {
		return false
	}
	if !ok {
		return true
	}
	l.Unlock()
	return false
}

// metaTruthy is Python's bool() of a JSON value: AUTO-MAS reads these flags with bool(meta.get(key, False)).
func metaTruthy(v *jsonord.Value) bool {
	switch v.Kind() {
	case jsonord.Bool:
		b, _ := v.BoolVal()
		return b
	case jsonord.Number:
		if n, ok := v.Int(); ok {
			return n != 0
		}
		if num, ok := v.ToGo().(json.Number); ok {
			f, err := num.Float64()
			return err != nil || f != 0
		}
		return true
	case jsonord.String:
		s, _ := v.Str()
		return s != ""
	case jsonord.Array:
		return len(v.Items()) > 0
	case jsonord.Object:
		o := v.Obj()
		return o != nil && o.Len() > 0
	default:
		return false
	}
}

// metaText is a string value, "" for anything else (AUTO-MAS meta.get(key) or "").
func metaText(v *jsonord.Value) string {
	if v.Kind() != jsonord.String {
		return ""
	}
	s, _ := v.Str()
	return s
}
