//go:build windows

package emu

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"modavd/internal/errs"
	"modavd/internal/testutil"
	"modavd/internal/win"
)

// holdBridgeTask takes the task lock the way the start that owns a task does, and gives back that task.
func holdBridgeTask(t *testing.T, m *Manager, i int, state bridgeBootState) (*bridgeBoot, func()) {
	t.Helper()
	l, err := m.tryInstanceLock(i, bridgeTaskLock, "正在启动")
	if err != nil {
		t.Fatal(err)
	}
	if state.Round == "" {
		state.Round = newRound()
	}
	task := &bridgeBoot{m: m, i: i, state: state}
	task.publish()
	released := false
	release := func() {
		if !released {
			released = true
			task.finish(nil, nil)
			l.Unlock()
		}
	}
	t.Cleanup(release)
	return task, release
}

// In the gap between the task's shutdown and its next launch (no qemu), the instance is a stop target, an external
// stop is busy, the task's own stop goes through, and a delete is busy; once the task ends, nothing is left.
func TestDeleteAndStopDuringBridgeBootGap(t *testing.T) {
	const index = 3
	m := New(managerTestRoot(t, index), nil)
	running := true
	withVar(t, &qemuScan, func([]int) map[int]win.Process {
		if running {
			return map[int]win.Process{index: {PID: 4242}}
		}
		return nil
	})
	boot, release := holdBridgeTask(t, m, index, bridgeBootState{Step: "bridge", SetUp: true})
	if err := boot.restart(); err != nil {
		t.Fatalf("restart with the old boot still running: %v", err)
	}
	running = false // the old boot is down, the next not launched yet

	if targets, err := m.StopTargets(context.Background()); err != nil || !slices.Equal(targets, []int{index}) {
		t.Errorf("stop targets during the restart gap: %v, err=%v", targets, err)
	}
	if _, err := m.Stop(context.Background(), index, StopOptions{}); errs.CodeOf(err) != errs.Busy {
		t.Errorf("stop returned %v during the restart gap, want busy", err)
	}
	ctx := context.WithValue(context.Background(), bridgeBootContextKey{}, boot)
	if res, err := m.Stop(ctx, index, StopOptions{}); err != nil || res.Method != "already_offline" {
		t.Fatalf("internal bridge restart stop: result=%+v err=%v", res, err)
	}
	if _, err := m.Delete(context.Background(), index); errs.CodeOf(err) != errs.Busy {
		t.Fatalf("delete returned %v during the restart gap, want busy", err)
	}
	if _, ok := m.readBridgeBoot(index); !ok {
		t.Fatal("active bridge boot state was lost")
	}

	release()
	if targets, err := m.StopTargets(context.Background()); err != nil || len(targets) != 0 {
		t.Errorf("stop targets after the task ended: %v, err=%v", targets, err)
	}
	if _, err := m.Delete(context.Background(), index); err != nil {
		t.Fatalf("delete after the task ended: %v", err)
	}
	for _, path := range []string{m.bridgeBootPath(index), m.lockPath(index, bridgeBootLock), m.lockPath(index, bridgeTaskLock)} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Errorf("stat %s after deletion: got %v, want not exist", path, err)
		}
	}
}

// ModAVD/ModAVD#327 review P1: a task that has not restarted yet (its first boot, the bridge check or script) does not
// hold up a stop, forced or not. The stop holds the restart lock throughout, and the task does not boot the instance
// again afterwards: not while the stop runs (the lock), not after it (no qemu).
func TestStopDuringBridgeTaskBeforeRestart(t *testing.T) {
	const index = 3
	for _, force := range []bool{false, true} {
		m := New(managerTestRoot(t, index), nil)
		running := true
		withVar(t, &qemuScan, func([]int) map[int]win.Process {
			if running {
				return map[int]win.Process{index: {PID: 4242}}
			}
			return nil
		})
		task, release := holdBridgeTask(t, m, index, bridgeBootState{Step: "tune", Done: progressTune})
		var duringStop error
		fake := &stopFake{adbState: "device", syncOK: true}
		fake.onSync = func() {
			if !m.lockHeld(index, bridgeBootLock) {
				t.Errorf("force=%v: the stop does not hold the restart lock", force)
			}
			if duringStop == nil {
				duringStop = task.restart()
			}
		}
		withVar(t, &stopOpsOf, func(*Manager, context.Context, int, win.Process) stopOps { return fake.ops() })

		prepared := false
		res, err := m.Stop(context.Background(), index, StopOptions{Force: force, BeforeShutdown: func() {
			if prepared || !m.lockHeld(index, "stop") || !m.lockHeld(index, bridgeBootLock) {
				t.Fatal("prepare must run once under both locks")
			}
			prepared = true
		}})
		if !prepared || err != nil || res.Method == "already_offline" || len(fake.calls) == 0 {
			t.Fatalf("force=%v: stop during the task's first boot: result=%+v err=%v calls=%v", force, res, err, fake.calls)
		}
		if errs.CodeOf(duringStop) != errs.Canceled || task.state.Restarting {
			t.Errorf("force=%v: restart while the stop runs: %v, restarting %v", force, duringStop, task.state.Restarting)
		}
		running = false
		if err := task.restart(); errs.CodeOf(err) != errs.Canceled || task.state.Restarting {
			t.Errorf("force=%v: restart after the stop: %v, restarting %v", force, err, task.state.Restarting)
		}
		if state, ok := m.readBridgeBoot(index); !ok || state.Restarting {
			t.Errorf("force=%v: task state after the refused restart: %+v %v", force, state, ok)
		}
		// the refused restart keeps no lock, and a task that is not restarting is no stop target without qemu (a manager
		// update does not wait on it)
		if m.lockHeld(index, bridgeBootLock) {
			t.Errorf("force=%v: the refused restart kept the restart lock", force)
		}
		if targets, err := m.StopTargets(context.Background()); err != nil || len(targets) != 0 {
			t.Errorf("force=%v: stop targets with the task's first boot stopped: %v, err=%v", force, targets, err)
		}
		release()
		if m.lockHeld(index, bridgeBootLock) || m.lockHeld(index, bridgeTaskLock) {
			t.Errorf("force=%v: a lock outlived the task", force)
		}
	}
}

// Each place that restarts for the bridge (an update, an install round, the last boot with the window) gives up when
// the instance was stopped meanwhile: the start ends canceled, and the instance is not booted again (no bridgeStart).
// Fake adb, fake hooks, temporary root.
func TestBridgeRestartsGiveUpAfterAStop(t *testing.T) {
	m, i := opsTestInstance(t)
	copyTestExe(t, m.Root.AdbExe())
	startFake(t, m.Root.AdbExe(), "server", m.Root.AdbServerPort())
	t.Setenv(fakeAdbEnv, "client")
	t.Setenv(fakeAdbLogEnv, filepath.Join(testutil.TempDir(t), "adb.log"))
	t.Setenv(fakeAdbForegroundEnv, "top: topResumedActivity=null\nhome: de.jrpie.android.launcher/de.jrpie.android.launcher.ui.HomeActivity")
	if err := writeBridgeMarker(m.Root, i); err != nil {
		t.Fatal(err)
	}
	restarts := 0
	withVar(t, &bridgeStart, func(*Manager, context.Context, int, StartOptions) (*StartResult, error) {
		restarts++
		return &StartResult{Launched: true}, nil
	})
	withVar(t, &bridgeScript, func(*Manager, context.Context, int, string, bool) (bridgeRun, error) {
		return bridgeRun{Code: 0, Last: "updated"}, nil
	})
	withVar(t, &bridgeOutdatedHook, func(*Manager, context.Context, int) bool { return true })
	withVar(t, &installerXOutdatedHook, func(*Manager, context.Context, int) bool { return false })
	withVar(t, &installerXInstallHook, func(*Manager, context.Context, int) (bool, error) { return false, nil })
	withVar(t, &bridgeGuest, func(*Manager, context.Context, int) string { return "libndk_translation.so" })
	running := true
	withVar(t, &qemuScan, func([]int) map[int]win.Process {
		if running {
			return map[int]win.Process{i: {PID: 4242}}
		}
		return nil
	})
	// the task's own shutdowns (no emulator behind PID 4242)
	withVar(t, &stopOpsOf, func(*Manager, context.Context, int, win.Process) stopOps {
		return (&stopFake{adbState: "device", syncOK: true}).ops()
	})
	paths := map[string]func(context.Context, StartOptions) (*StartResult, error){
		"update": func(ctx context.Context, opt StartOptions) (*StartResult, error) {
			return m.updateBridgeLocked(ctx, i, opt, &StartResult{Launched: true})
		},
		"install": func(ctx context.Context, opt StartOptions) (*StartResult, error) {
			return m.installBridge(ctx, i, opt, &StartResult{Launched: true}, bridgeInstallRounds)
		},
		"window": func(ctx context.Context, opt StartOptions) (*StartResult, error) {
			opt.Window = true
			return m.afterStartBridge(ctx, i, opt, false, &StartResult{Launched: true})
		},
	}
	for name, run := range paths {
		for _, stop := range []string{"under way", "over"} {
			task, release := holdBridgeTask(t, m, i, bridgeBootState{Step: readyStepBoot, SetUp: true})
			running = true
			var stopLock interface{ Unlock() }
			if stop == "under way" {
				l, ok, err := m.tryOperationLock(i, bridgeBootLock)
				if err != nil || !ok {
					t.Fatalf("%s: the stop's lock: %v %v", name, ok, err)
				}
				stopLock = l
			} else {
				running = false
			}
			restarts = 0
			ctx := context.WithValue(context.Background(), bridgeBootContextKey{}, task)
			res, err := run(ctx, StartOptions{bridgeBoot: task})
			if errs.CodeOf(err) != errs.Canceled || res != nil || restarts != 0 || task.state.Restarting {
				t.Errorf("%s, stop %s: %+v %v, %d restarts, restarting %v", name, stop, res, err, restarts, task.state.Restarting)
			}
			if stopLock != nil {
				stopLock.Unlock()
			}
			release()
		}
	}
	// the same with nobody stopping it: each restarts
	running = true
	for name, run := range paths {
		task, release := holdBridgeTask(t, m, i, bridgeBootState{Step: readyStepBoot, SetUp: true})
		restarts = 0
		ctx := context.WithValue(context.Background(), bridgeBootContextKey{}, task)
		if _, err := run(ctx, StartOptions{bridgeBoot: task}); err != nil || restarts == 0 || !task.state.Restarting {
			t.Errorf("%s without a stop: %v, %d restarts", name, err, restarts)
		}
		release()
	}
}

// From the task's restart until it ends, an external stop is busy, forced or not, and does not reach the emulator; the
// task's own stop goes through. Once the task ends, a stop holds the restart lock through its whole shutdown again.
func TestStopBusyWhileBridgeTaskRestarts(t *testing.T) {
	const index = 3
	m := New(managerTestRoot(t, index), nil)
	withVar(t, &qemuScan, func([]int) map[int]win.Process {
		return map[int]win.Process{index: {PID: 4242}}
	})
	fake := &stopFake{adbState: "device", syncOK: true}
	withVar(t, &stopOpsOf, func(*Manager, context.Context, int, win.Process) stopOps {
		return fake.ops()
	})
	boot, release := holdBridgeTask(t, m, index, bridgeBootState{Step: readyStepBoot, Done: progressIme, SetUp: true})
	if err := boot.restart(); err != nil {
		t.Fatal(err)
	}

	for _, force := range []bool{false, true} {
		opt := StopOptions{Force: force, BeforeShutdown: func() { t.Fatal("busy stop canceled the start") }}
		if _, err := m.Stop(context.Background(), index, opt); errs.CodeOf(err) != errs.Busy {
			t.Errorf("external stop with force=%v returned %v, want busy", force, err)
		}
	}
	if len(fake.calls) != 0 {
		t.Errorf("external stop reached the emulator: %v", fake.calls)
	}
	ctx := context.WithValue(context.Background(), bridgeBootContextKey{}, boot)
	if res, err := m.Stop(ctx, index, StopOptions{}); err != nil || res.Method != "graceful" {
		t.Fatalf("internal bridge restart stop: result=%+v err=%v", res, err)
	}
	// a second round of the install restarts again with the lock it has
	if err := boot.restart(); err != nil {
		t.Fatalf("second restart of the same task: %v", err)
	}
	release()
	fake.onGraceful = func() {
		if !m.lockHeld(index, bridgeBootLock) {
			t.Error("startup can acquire the bridge boot lock before shutdown finishes")
		}
	}
	if res, err := m.Stop(context.Background(), index, StopOptions{}); err != nil || res.Method != "graceful" {
		t.Fatalf("stop after the task released its lock: result=%+v err=%v", res, err)
	}
}

// ModAVD/ModAVD#327 review P1: the task's one bar. The first boot keeps its own values (no squeeze into the first
// half); its "done" only holds the bar; the bridge's step holds it too; a restart moves on and the boot after it
// spreads over what is left; 100 % only at the end, and the bar never goes back.
func TestBridgeTaskProgressIsOneBar(t *testing.T) {
	const index = 3
	m := New(managerTestRoot(t, index), nil)
	withVar(t, &qemuScan, func([]int) map[int]win.Process {
		return map[int]win.Process{index: {PID: 4242}}
	})
	// what one boot reports (start.go), in order
	boot := []Progress{
		{Step: "launch", Done: progressLaunch}, {Step: "boot", Done: bootProgressFrom}, {Step: "boot", Done: 350},
		{Step: "boot", Done: progressBooted}, {Step: "vulkan_fix", Done: progressVulkanFix},
		{Step: "tune", Done: progressTune}, {Step: "ime", Done: progressIme}, {Step: "done", Done: progressTotal},
	}
	check := func(t *testing.T, seen []Progress) {
		t.Helper()
		for k, p := range seen {
			if p.Total != progressTotal || k > 0 && p.Done < seen[k-1].Done {
				t.Errorf("event %d %+v after %+v: the bar went back", k, p, seen[max(k-1, 0)])
			}
			if p.Done >= progressTotal && (k != len(seen)-1 || p.Step != "done") {
				t.Errorf("event %d %+v: 100 %% before the task is done", k, p)
			}
		}
		if last := seen[len(seen)-1]; last.Step != "done" || last.Done != progressTotal {
			t.Errorf("last event %+v, want done at 100 %%", last)
		}
	}

	t.Run("no restart", func(t *testing.T) {
		var seen []Progress
		task, release := holdBridgeTask(t, m, index, bridgeBootState{Step: "launch"})
		task.forward = func(p Progress) { seen = append(seen, p) }
		for _, p := range boot {
			p.Total = progressTotal
			task.progress(p)
		}
		want := []Progress{
			{Step: "launch", Done: progressLaunch}, {Step: "boot", Done: bootProgressFrom}, {Step: "boot", Done: 350},
			{Step: "boot", Done: progressBooted}, {Step: "vulkan_fix", Done: progressVulkanFix},
			{Step: "tune", Done: progressTune}, {Step: "ime", Done: progressIme}, {Step: readyStepBoot, Done: progressIme},
		}
		if len(seen) != len(want) {
			t.Fatalf("events %+v", seen)
		}
		for k := range want {
			if seen[k].Step != want[k].Step || seen[k].Done != want[k].Done {
				t.Errorf("event %d: %+v, want step %s at %d", k, seen[k], want[k].Step, want[k].Done)
			}
		}
		if state, ok := m.readBridgeBoot(index); !ok || !state.SetUp || state.Restarting || state.Done != progressIme {
			t.Errorf("state after the first boot: %+v %v", state, ok)
		}
		task.finish(&StartResult{TotalSeconds: 1}, nil)
		check(t, seen)
		release()
	})

	t.Run("restarts", func(t *testing.T) {
		var seen []Progress
		task, release := holdBridgeTask(t, m, index, bridgeBootState{Step: "launch"})
		task.forward = func(p Progress) { seen = append(seen, p) }
		for _, p := range boot {
			p.Total = progressTotal
			task.progress(p)
		}
		task.progress(Progress{Step: "bridge", Done: 0, Total: progressTotal})
		if last := seen[len(seen)-1]; last.Step != "bridge" || last.Done != progressIme {
			t.Errorf("the bridge's step: %+v, want the bar held at %d", last, progressIme)
		}
		for round := 1; round <= 2; round++ {
			before := seen[len(seen)-1].Done
			if err := task.restart(); err != nil {
				t.Fatal(err)
			}
			from := seen[len(seen)-1]
			if from.Step != "bridge-restart" || from.Done <= before {
				t.Errorf("round %d: restart %+v after %d", round, from, before)
			}
			for _, p := range boot {
				p.Total = progressTotal
				task.progress(p)
				if got := seen[len(seen)-1]; (p.Step == "launch" || p.Step == "boot") && got.Step != "bridge-restart" {
					t.Errorf("round %d: %s of the boot after the restart reads %q", round, p.Step, got.Step)
				}
			}
			if got := seen[len(seen)-1]; got.Step != readyStepBoot || got.Done <= from.Done || got.Done >= progressTotal {
				t.Errorf("round %d: the boot after the restart ended at %+v (from %d)", round, got, from.Done)
			}
		}
		state, ok := m.readBridgeBoot(index)
		if !ok || !state.Restarting || state.Done != seen[len(seen)-1].Done {
			t.Errorf("state after the restarts: %+v %v", state, ok)
		}
		task.finish(&StartResult{TotalSeconds: 1}, nil)
		check(t, seen)
		release()
	})

	// ModAVD/ModAVD#383: a first boot known to be followed by the bridge's install and a restart (a headless prep boot)
	// spreads over the first half only, so the boot after the restart has room; the bar still never goes back.
	t.Run("a prep boot leaves room for the restart", func(t *testing.T) {
		var seen []Progress
		task, release := holdBridgeTask(t, m, index, bridgeBootState{Step: "launch"})
		task.prep = true
		task.forward = func(p Progress) { seen = append(seen, p) }
		for _, p := range boot {
			p.Total = progressTotal
			task.progress(p)
		}
		if last := seen[len(seen)-1]; last.Step != readyStepBoot || last.Done != progressIme*bridgePrepShare/progressTotal {
			t.Errorf("the prep boot ended at %+v, want %d", last, progressIme*bridgePrepShare/progressTotal)
		}
		for _, p := range seen {
			if p.Done >= bridgePrepShare {
				t.Errorf("prep boot event %+v past its share %d", p, bridgePrepShare)
			}
		}
		task.progress(Progress{Step: "bridge", Total: progressTotal})
		if err := task.restart(); err != nil {
			t.Fatal(err)
		}
		from := seen[len(seen)-1].Done
		for _, p := range boot {
			p.Total = progressTotal
			task.progress(p)
		}
		if end := seen[len(seen)-1].Done; end-from < 300 {
			t.Errorf("the boot after the restart moved the bar from %d to %d only", from, end)
		}
		task.finish(&StartResult{TotalSeconds: 1}, nil)
		check(t, seen)
		release()
	})

	t.Run("a step that says 100 is not the task's end", func(t *testing.T) {
		var seen []Progress
		task, release := holdBridgeTask(t, m, index, bridgeBootState{Step: "launch"})
		task.forward = func(p Progress) { seen = append(seen, p) }
		task.progress(Progress{Step: readyStepSDCard, Done: progressTotal, Total: progressTotal})
		if len(seen) != 1 || seen[0].Done != progressTotal-1 || seen[0].Step != readyStepSDCard {
			t.Errorf("events %+v, want %s held at %d", seen, readyStepSDCard, progressTotal-1)
		}
		release()
	})

	t.Run("a failed task never reaches 100", func(t *testing.T) {
		var seen []Progress
		task, release := holdBridgeTask(t, m, index, bridgeBootState{Step: "launch"})
		task.forward = func(p Progress) { seen = append(seen, p) }
		task.progress(Progress{Step: "launch", Done: progressLaunch, Total: progressTotal})
		task.finish(nil, errs.New(errs.Canceled, "已取消"))
		if len(seen) != 1 || seen[0].Done >= progressTotal {
			t.Errorf("events %+v", seen)
		}
		release()
	})
}

// status during a task: its first boot reads as without one (the setup's own step and percentage, ModAVD/ModAVD#327
// review); once that boot is set up it is starting until the task ends, on the task's bar, with or without qemu.
func TestStatusOfBridgeTask(t *testing.T) {
	setCap(t, time.Hour)
	fakeClock(t, 3_000_000)
	m, i := opsTestInstance(t)
	q := win.Process{PID: 4242, Created: 1_000_500}
	withVar(t, &guestBootRead, func(int, bool) (bool, string, bool) { return true, testBootA, false })
	putRecord(t, m, i, q, func(r *readyRecord) { r.BootID, r.Step, r.Percent = testBootA, "tune", 40 })
	unlock := lockStart(t, m, i)
	task, release := holdBridgeTask(t, m, i, bridgeBootState{Step: "tune", Done: progressTune})

	if in := infoOf(t, m, i, &q); in.Status != StatusStarting || in.SetupStep != "tune" || in.SetupProgress != 40 {
		t.Errorf("the task's first boot: %s %q %d, want the setup's own tune at 40", in.Status, in.SetupStep, in.SetupProgress)
	}

	// the first boot is set up (its record done, its start lock gone); the task checks the bridge
	putRecord(t, m, i, q, func(r *readyRecord) { r.BootID, r.Done, r.Step, r.Percent = testBootA, true, "sdcard", 100 })
	unlock()
	task.progress(Progress{Step: "done", Done: progressTotal, Total: progressTotal})
	if in := infoOf(t, m, i, &q); in.Status != StatusStarting || in.Busy != "starting" || in.SetupStep != readyStepBoot ||
		in.SetupProgress != progressTune*100/progressTotal {
		t.Errorf("the first boot set up, the task goes on: %+v", in)
	}
	task.progress(Progress{Step: "bridge", Total: progressTotal})
	if in := infoOf(t, m, i, &q); in.Status != StatusStarting || in.SetupStep != "bridge" {
		t.Errorf("the bridge's step: %s %q", in.Status, in.SetupStep)
	}
	withVar(t, &qemuScan, func([]int) map[int]win.Process { return map[int]win.Process{i: q} })
	if err := task.restart(); err != nil {
		t.Fatal(err)
	}
	if in := infoOf(t, m, i, nil); in.Status != StatusStarting || in.Busy != "starting" || in.SetupStep != "bridge-restart" ||
		in.SetupProgress != task.state.Done*100/progressTotal || in.Running || in.BootProgress != task.state.Done {
		t.Errorf("between the boots: %+v", in)
	}
	release()
	if in := infoOf(t, m, i, nil); in.Status != StatusOffline || in.SetupStep != "" || in.Busy != "" || in.BootProgress != 0 {
		t.Errorf("after the task: %+v", in)
	}
}

// ModAVD/ModAVD#327 review P1, through the real Start (fake adb, fake qemu, temporary root): a start that wants the
// execution bridge (x86_64, the default) is one task, but its boot keeps its own progress values (not squeezed into the
// first half of the bar); the boot's end only holds the bar, and 100 % comes once, when the task is over. Meanwhile
// status says what the setup says, and nothing is left afterwards.
func TestStartBridgeTaskKeepsBootProgress(t *testing.T) {
	s := newStartRun(t)
	setCap(t, time.Hour)
	s.owedMarker()
	var seen []Progress
	var atTune InstanceInfo
	taskAtTune, restartLockAtTune := false, false
	// the moment the boot is recorded as set up (status reads online from then on without a task): the task must already
	// speak for the instance, or status reads online for a moment before the task goes on (the bridge's check, a restart)
	doneWrites, taskSetUpAtDone := 0, false
	savedWrite := readyWrite
	t.Cleanup(func() { readyWrite = savedWrite })
	readyWrite = func(path string, data []byte, tag string) error {
		var rec readyRecord
		if json.Unmarshal(data, &rec) == nil && rec.Done {
			doneWrites++
			task, ok := s.m.readBridgeBoot(s.i)
			taskSetUpAtDone = ok && task.SetUp
		}
		return savedWrite(path, data, tag)
	}
	res, err := s.m.Start(context.Background(), s.i, StartOptions{Timeout: time.Minute, Progress: func(p Progress) {
		seen = append(seen, p)
		if p.Step == "tune" {
			if in, err := s.m.Info(context.Background(), s.i); err == nil {
				atTune = *in
			}
			_, taskAtTune = s.m.readBridgeBoot(s.i)
			// what a stop now finds: nothing that makes it busy
			restartLockAtTune = s.m.lockHeld(s.i, bridgeBootLock)
		}
	}})
	if err != nil {
		t.Fatal(err)
	}
	if !taskAtTune {
		t.Fatal("the start had no bridge task (does the test instance want the bridge?)")
	}
	if restartLockAtTune {
		t.Error("the restart lock is held during the first boot: a stop would be busy for the whole start")
	}
	if doneWrites == 0 || !taskSetUpAtDone {
		t.Errorf("the setup was recorded done (%d writes) before the task said starting (set up %v): status reads online in between",
			doneWrites, taskSetUpAtDone)
	}
	tune := slices.IndexFunc(seen, func(p Progress) bool { return p.Step == "tune" })
	if tune < 0 || seen[tune].Done != progressTune {
		t.Errorf("tune: %+v, want the boot's own %d", seen, progressTune)
	}
	n := len(seen)
	if n < 3 || seen[n-1].Step != "done" || seen[n-1].Done != progressTotal ||
		seen[n-2].Step != readyStepBoot || seen[n-2].Done != seen[n-3].Done {
		t.Errorf("the end: %+v, want the boot's end held, then done at 100 %%", seen)
	}
	for k, p := range seen {
		if k > 0 && p.Done < seen[k-1].Done || p.Done >= progressTotal && k != n-1 {
			t.Errorf("event %d %+v of %+v", k, p, seen)
		}
	}
	if atTune.Status != StatusStarting || atTune.SetupStep != "tune" || atTune.SetupProgress <= 0 ||
		atTune.SetupProgress > readyAfterBootMax {
		t.Errorf("status at tune: %+v", atTune)
	}
	// ModAVD/ModAVD#383: status (the viewer's boot screen) shows the very bar the caller got
	if atTune.BootProgress != seen[tune].Done {
		t.Errorf("status bar at tune %d, the caller's %d", atTune.BootProgress, seen[tune].Done)
	}
	if res.Instance.Status != StatusOnline {
		t.Errorf("result: %+v", res.Instance)
	}
	if _, err := os.Stat(s.m.bridgeBootPath(s.i)); !os.IsNotExist(err) || s.m.lockHeld(s.i, bridgeTaskLock) ||
		s.m.lockHeld(s.i, bridgeBootLock) {
		t.Errorf("the task left something behind: %v", err)
	}
	if in := infoOf(t, s.m, s.i, &s.q); in.Status != StatusOnline || in.Busy != "" || in.SetupStep != "" {
		t.Errorf("after the start: %+v", in)
	}
}

// A task outlives nothing: a start finds the state of a task whose lock nobody holds as no task, and status reads
// the instance as it is.
func TestBridgeTaskStateNeedsItsLock(t *testing.T) {
	const index = 3
	m := New(managerTestRoot(t, index), nil)
	task := &bridgeBoot{m: m, i: index, state: bridgeBootState{Round: newRound(), Step: "bridge", SetUp: true}}
	task.publish()
	if _, ok := m.readBridgeBoot(index); ok {
		t.Error("a task nobody holds counts")
	}
	withVar(t, &qemuScan, func([]int) map[int]win.Process { return nil })
	if info, err := m.Info(context.Background(), index); err != nil || info.Status != StatusOffline || info.SetupStep != "" {
		t.Errorf("status with a task left behind: %+v %v", info, err)
	}
}
