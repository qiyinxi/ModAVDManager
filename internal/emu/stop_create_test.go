//go:build windows

package emu

import (
	"context"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"modavd/internal/errs"
	"modavd/internal/host"
	"modavd/internal/logx"
	"modavd/internal/win"
)

func TestStopCreationPolicy(t *testing.T) {
	for _, tc := range []struct {
		name, state       string
		locked, running   bool
		opt               StopOptions
		busy, interrupted bool
	}{
		{name: "creating", state: creationCreating, locked: true, running: true, busy: true},
		{name: "force does not cancel", state: creationCreating, locked: true, running: true, opt: StopOptions{Force: true}, busy: true},
		{name: "before qemu", state: creationCreating, locked: true, busy: true},
		{name: "explicit cancel", state: creationCreating, locked: true, running: true, opt: StopOptions{CancelCreate: true}, interrupted: true},
		{name: "explicit force cancel", state: creationCreating, locked: true, running: true, opt: StopOptions{CancelCreate: true, Force: true}, interrupted: true},
		{name: "own shutdown", state: creationCreating, locked: true, running: true, opt: StopOptions{creating: true}},
		{name: "ready", running: true},
		{name: "failed", state: creationFailed, running: true},
		{name: "abandoned create", state: creationCreating, running: true},
		{name: "offline"},
		{name: "cancel offline", state: creationCreating, locked: true, opt: StopOptions{CancelCreate: true}, interrupted: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := New(managerTestRoot(t, 3), nil)
			if err := m.setCreation(3, tc.state, "", ""); err != nil {
				t.Fatal(err)
			}
			if tc.locked {
				l, ok, err := win.TryLock(m.lockPath(3, "create"))
				if err != nil || !ok {
					t.Fatalf("create lock: %v %v", ok, err)
				}
				t.Cleanup(l.Unlock)
			}
			// A fresh manager, as in another CLI / MCP / GUI process, must see the protection too.
			m = New(m.Root, nil)
			f := &stopFake{syncOK: true}
			savedScan, savedOps := qemuScan, stopOpsOf
			t.Cleanup(func() { qemuScan, stopOpsOf = savedScan, savedOps })
			scans := 0
			qemuScan = func([]int) map[int]win.Process {
				scans++
				if tc.running {
					return map[int]win.Process{3: {PID: 4242}}
				}
				return map[int]win.Process{}
			}
			stopOpsOf = func(*Manager, context.Context, int, win.Process) stopOps { return f.ops() }
			r, err := m.Stop(context.Background(), 3, tc.opt)
			if tc.busy {
				if r != nil || errs.CodeOf(err) != errs.Busy || scans != 0 || len(f.calls) != 0 {
					t.Fatalf("rejected stop: %+v %v, scans %d, calls %v", r, err, scans, f.calls)
				}
				for _, text := range []string{"等新建做完", "modavd status", "--cancel-create"} {
					if !strings.Contains(errs.As(err).Advice, text) {
						t.Errorf("advice %q lacks %q", errs.As(err).Advice, text)
					}
				}
			} else {
				if err != nil || r.InterruptedCreate != tc.interrupted {
					t.Fatalf("stop: %+v %v", r, err)
				}
				want := []string(nil)
				method := "already_offline"
				if tc.running {
					want, method = []string{"prepare", "home", "sync", "graceful"}, "graceful"
					if tc.opt.Force {
						want, method = []string{"prepare", "sync", "force_kill"}, "force"
					}
				}
				if !slices.Equal(f.calls, want) || r.Method != method {
					t.Fatalf("method %s, calls %v, want %s %v", r.Method, f.calls, method, want)
				}
			}
			if got := m.creationRecorded(3); got != tc.state {
				t.Fatalf("stop changed creation metadata: %q", got)
			}
		})
	}
}

// The real shutdown used by create must pass its own guard, without marking the boot as interrupted.
func TestCreateOwnStop(t *testing.T) {
	m, _ := opsTestManager(t)
	h := &createHooks{}
	h.install(t)
	running := true
	createRunning = func(*Manager, int) (bool, error) { return running, nil }
	savedOps := stopOpsOf
	t.Cleanup(func() { stopOpsOf = savedOps })
	qemuScan = func([]int) map[int]win.Process {
		if running {
			return map[int]win.Process{6: {PID: 4242}}
		}
		return map[int]win.Process{}
	}
	f := &stopFake{syncOK: true, onGraceful: func() { running = false }}
	stopOpsOf = func(*Manager, context.Context, int, win.Process) stopOps { return f.ops() }
	createStop = (*Manager).stopAndWait
	i := 6
	info, err := m.Create(context.Background(), CreateRequest{Index: &i, NoBridge: true})
	if err != nil || info.Status != StatusOffline || info.Creation != "" {
		t.Fatalf("create: %+v %v", info, err)
	}
	if !slices.Equal(f.calls, []string{"prepare", "home", "sync", "graceful"}) {
		t.Fatalf("shutdown calls %v", f.calls)
	}
}

func TestCancelCreateCanResume(t *testing.T) {
	m, _ := opsTestManager(t)
	h := &createHooks{}
	h.install(t)
	var stopped *StopResult
	savedOps := stopOpsOf
	t.Cleanup(func() { stopOpsOf = savedOps })
	f := &stopFake{syncOK: true}
	stopOpsOf = func(*Manager, context.Context, int, win.Process) stopOps { return f.ops() }
	h.start = func(m *Manager, ctx context.Context, i int, _ StartOptions) (*StartResult, error) {
		qemuScan = func([]int) map[int]win.Process { return map[int]win.Process{i: {PID: 4242}} }
		var err error
		stopped, err = New(m.Root, nil).Stop(ctx, i, StopOptions{CancelCreate: true})
		if err != nil {
			return nil, err
		}
		qemuScan = func([]int) map[int]win.Process { return map[int]win.Process{} }
		// The boot wait notices that its qemu exited during initialization.
		return nil, errs.New(errs.LaunchFailed, "模拟器在初始化时退出了")
	}
	i := 6
	if _, err := m.Create(context.Background(), CreateRequest{Index: &i, NoBridge: true}); errs.CodeOf(err) != errs.LaunchFailed {
		t.Fatalf("interrupted create: %v", err)
	}
	if stopped == nil || !stopped.InterruptedCreate || stopped.Method != "graceful" || !stopped.Synced {
		t.Fatalf("interruption result: %+v", stopped)
	}
	if info, err := m.Info(context.Background(), i); err != nil || info.Status != StatusCreateFailed {
		t.Fatalf("after interruption: %+v %v", info, err)
	}
	h.start = nil
	info, err := m.Create(context.Background(), CreateRequest{Index: &i, Resume: true})
	if err != nil || info.Status != StatusOffline || info.Creation != "" {
		t.Fatalf("resume: %+v %v", info, err)
	}
}

func TestCreateCancellationBetweenBootsAndAtCompletion(t *testing.T) {
	for _, phase := range []string{"before next boot", "final shutdown"} {
		t.Run(phase, func(t *testing.T) {
			m, _ := opsTestManager(t)
			h := &createHooks{}
			h.install(t)
			var stopped *StopResult
			interrupt := func(m *Manager, i int) {
				var err error
				other := New(m.Root, nil)
				targets, err := other.StopTargets(context.Background())
				if err != nil || !slices.Equal(targets, []int{i}) {
					t.Fatalf("targets between boots: %v %v", targets, err)
				}
				stopped, err = other.Stop(context.Background(), targets[0], StopOptions{CancelCreate: true})
				if err != nil {
					t.Fatal(err)
				}
			}
			if phase == "before next boot" {
				h.start = func(m *Manager, ctx context.Context, i int, _ StartOptions) (*StartResult, error) {
					interrupt(m, i)
					// No QEMU is running between bridge boots. A new internal boot must also honor cancellation.
					if _, err := m.Start(ctx, i, StartOptions{creating: true}); errs.CodeOf(err) != errs.Canceled {
						t.Fatalf("another boot after cancellation: %v", err)
					}
					select {
					case <-ctx.Done():
						return nil, ctxErr(ctx)
					case <-time.After(2 * time.Second):
						t.Fatal("creator did not receive cancellation")
					}
					return nil, nil
				}
			} else {
				// The setup / verification succeeded; only its final shutdown is left. It must not erase a late cancel.
				h.onStop = interrupt
			}
			i := 6
			if _, err := m.Create(context.Background(), CreateRequest{Index: &i, NoBridge: true}); errs.CodeOf(err) != errs.Canceled {
				t.Fatalf("create: %v", err)
			}
			if stopped == nil || !stopped.InterruptedCreate || stopped.Method != "already_offline" {
				t.Fatalf("cancel without qemu: %+v", stopped)
			}
			if info, err := m.Info(context.Background(), i); err != nil || info.Status != StatusCreateFailed {
				t.Fatalf("canceled status: %+v %v", info, err)
			}
			if m.createCanceled(i) {
				t.Fatal("cancellation file left after the creator exited")
			}
			// Also recover a file left by a creator that was killed before cleanup.
			if err := os.WriteFile(m.createCancelPath(i), nil, 0o600); err != nil {
				t.Fatal(err)
			}
			h.start, h.onStop = nil, nil
			if info, err := m.Create(context.Background(), CreateRequest{Index: &i, Resume: true}); err != nil || info.Status != StatusOffline {
				t.Fatalf("resume after cancel: %+v %v", info, err)
			}
		})
	}
}

func TestResumePublishedBeforeQemuProbe(t *testing.T) {
	m, _ := opsTestManager(t)
	i := 6
	if _, err := m.Create(context.Background(), CreateRequest{Index: &i, filesOnly: true}); err != nil {
		t.Fatal(err)
	}
	if err := m.setCreation(i, creationFailed, "old failure", ""); err != nil {
		t.Fatal(err)
	}
	h := &createHooks{}
	h.install(t)
	// Start's own process scan is a real one (qemuScan does not reach it); a real mas_6 on this machine must not be
	// found. The boot is canceled before it would look, so the scan is never asked for.
	savedFind := startFindQemu
	t.Cleanup(func() { startFindQemu = savedFind })
	probed := false
	startFindQemu = func(*Manager, int) (win.Process, bool, error) {
		probed = true
		return win.Process{}, false, nil
	}
	// The error details read the process list too (errorRunning); no real process may change them.
	savedRunning := errorRunning
	t.Cleanup(func() { errorRunning = savedRunning })
	errorRunning = func(*Manager, int) string { return "false" }
	// Nothing in this test may list the machine's real processes.
	savedList := listQemuProcesses
	t.Cleanup(func() { listQemuProcesses = savedList })
	listQemuProcesses = func() ([]host.Process, error) {
		t.Error("the test listed real processes")
		return nil, nil
	}
	h.start = func(m *Manager, ctx context.Context, i int, opt StartOptions) (*StartResult, error) {
		// No watcher scheduling is needed: the next boot must synchronously see the marker.
		return m.Start(ctx, i, opt)
	}
	createRunning = func(m *Manager, i int) (bool, error) {
		other := New(m.Root, nil)
		targets, err := other.StopTargets(context.Background())
		if err != nil || !slices.Equal(targets, []int{i}) {
			t.Errorf("resume targets before qemu probe: %v %v", targets, err)
			return false, nil
		}
		stopped, err := other.Stop(context.Background(), i, StopOptions{CancelCreate: true})
		if err != nil || !stopped.InterruptedCreate || stopped.Method != "already_offline" {
			t.Errorf("cancel resume: %+v %v", stopped, err)
		}
		return false, nil
	}
	_, err := m.Create(context.Background(), CreateRequest{Index: &i, Resume: true})
	if errs.CodeOf(err) != errs.Canceled || errs.DetailsOf(err)[errs.InstanceStatus] != "create_failed" ||
		errs.DetailsOf(err)[errs.QemuRunning] != "false" || m.createCanceled(i) {
		t.Fatalf("canceled resume: %v, details %v, marker %v", err, errs.DetailsOf(err), m.createCanceled(i))
	}
	if probed {
		t.Fatal("the boot looked for a qemu before it saw the cancellation")
	}
}

func TestCreatingStartRechecksCancelAfterStopLock(t *testing.T) {
	m := New(managerTestRoot(t, 3), nil)
	stop, ok, err := win.TryLock(m.lockPath(3, "stop"))
	if err != nil || !ok {
		t.Fatalf("stop lock: %v %v", ok, err)
	}
	t.Cleanup(stop.Unlock)
	waiting := make(chan struct{}, 1)
	m.Log = logx.New(func(_ logx.Level, message string) {
		if strings.Contains(message, "正在关机") && strings.Contains(message, "等它做完再继续") {
			select {
			case waiting <- struct{}{}:
			default:
			}
		}
	})
	saved := startFindQemu
	t.Cleanup(func() { startFindQemu = saved })
	probed := false
	startFindQemu = func(*Manager, int) (win.Process, bool, error) {
		probed = true
		return win.Process{}, false, errs.New(errs.Internal, "must not reach qemu probe")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := m.Start(ctx, 3, StartOptions{creating: true, NoBridge: true})
		done <- err
	}()
	select {
	case <-waiting:
	case err := <-done:
		t.Fatalf("start did not wait for stop: %v", err)
	case <-ctx.Done():
		t.Fatal("start never reached stop lock")
	}
	// A stop publishes cancellation after Start's entry check. Keep the context
	// live and omit the watcher so the post-lock check must enforce the request.
	if err := os.WriteFile(m.createCancelPath(3), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	stop.Unlock()
	if err := <-done; errs.CodeOf(err) != errs.Canceled || probed {
		t.Fatalf("start after cancellation: %v, probed qemu %v", err, probed)
	}
}

func TestCreationBridgeRestartPassesStopGuard(t *testing.T) {
	m := New(managerTestRoot(t, 3), nil)
	if err := m.setCreation(3, creationCreating, "", ""); err != nil {
		t.Fatal(err)
	}
	l, ok, err := win.TryLock(m.lockPath(3, "create"))
	if err != nil || !ok {
		t.Fatalf("lock: %v %v", ok, err)
	}
	t.Cleanup(l.Unlock)
	savedOps, savedScan := stopOpsOf, qemuScan
	t.Cleanup(func() { stopOpsOf, qemuScan = savedOps, savedScan })
	qemuScan = func([]int) map[int]win.Process { return map[int]win.Process{3: {PID: 4242}} }
	f := &stopFake{syncOK: true}
	stopOpsOf = func(*Manager, context.Context, int, win.Process) stopOps { return f.ops() }
	// This minimal root has no SDK for the subsequent Start. The shutdown must pass first.
	_, err = m.bridgeRestart(context.Background(), 3, StartOptions{creating: true})
	if err == nil || errs.CodeOf(err) == errs.Busy || !slices.Equal(f.calls, []string{"prepare", "home", "sync", "graceful"}) {
		t.Fatalf("bridge restart: %v, calls %v", err, f.calls)
	}
	if m.createCanceled(3) {
		t.Fatal("internal bridge restart requested external cancellation")
	}
}

func TestFinishCreationWaitsForCancellation(t *testing.T) {
	m := New(managerTestRoot(t, 3), nil)
	if err := m.setCreation(3, creationCreating, "", ""); err != nil {
		t.Fatal(err)
	}
	stop, ok, err := win.TryLock(m.lockPath(3, "stop"))
	if err != nil || !ok {
		t.Fatalf("stop lock: %v %v", ok, err)
	}
	t.Cleanup(stop.Unlock)
	waiting := make(chan struct{}, 1)
	m.Log = logx.New(func(_ logx.Level, message string) {
		if strings.Contains(message, "等它做完再继续") {
			waiting <- struct{}{}
		}
	})
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- m.finishCreation(ctx, 3) }()
	select {
	case <-waiting:
	case err := <-done:
		t.Fatalf("completion passed a running stop: %v", err)
	case <-ctx.Done():
		t.Fatal("completion never tried the stop lock")
	}
	if err := os.WriteFile(m.createCancelPath(3), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	stop.Unlock()
	if err := <-done; errs.CodeOf(err) != errs.Canceled || m.creationRecorded(3) != creationCreating {
		t.Fatalf("late cancellation erased by completion: %v, state %q", err, m.creationRecorded(3))
	}
}

func TestDeleteClearsStaleCancelAndLocks(t *testing.T) {
	const index = 3
	m := New(managerTestRoot(t, index), nil)
	staleFiles := []string{
		m.createCancelPath(index),
		m.lockPath(index, "overlaymark"),
		m.lockPath(index, "crash-copy"),
	}
	for _, path := range staleFiles {
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := m.Delete(context.Background(), index); err != nil {
		t.Fatal(err)
	}
	for _, path := range staleFiles {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Errorf("stat %s after deletion: got %v, want not exist", path, err)
		}
	}
}
