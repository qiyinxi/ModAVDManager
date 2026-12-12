package emu

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"modavd/internal/errs"
	"modavd/internal/host"
	"modavd/internal/root"
)

// The execution bridge's startup task (ModAVD/ModAVD#327): a start that may install or update the bridge is one task
// from its launch to its last boot, however many cold boots the bridge takes in between. Two locks:
//
//   - bridgeTaskLock is held by the start that owns the task for the task's whole life. The task's state on disk
//     (bridgeBootPath) counts only while it is held (the boot screen and status read it), and another start of the
//     instance waits for it. Stop does not look at it: until the task restarts the instance, it is stopped as usual.
//   - bridgeBootLock is held from the task's first restart (bridgeBoot.restart) until the task ends. A stop that is not
//     the task's own is errs.Busy then (it would race the relaunch), and a stop under way holds it, so the task does not
//     restart (and boot again) an instance that is being shut down.
const (
	bridgeTaskLock = "bridge-task"
	bridgeBootLock = "bridge-boot"
)

// The boot task's own stop calls share its context; an independent stop does not.
type bridgeBootContextKey struct{}

type bridgeBootState struct {
	Round string `json:"round"`
	Step  string `json:"step"`
	Done  int    `json:"done"`
	// SetUp: the first boot's setup is done; what is left is the bridge's step (and the restarts it takes). From here
	// on status says starting for the task (the instance must not look online and then start again).
	SetUp      bool `json:"set_up"`
	Restarting bool `json:"restarting"`
}

type bridgeBoot struct {
	m     *Manager
	i     int
	state bridgeBootState
	// from: where the boot after the last restart begins on the task's bar (the bridge's share ends there)
	from    int
	lock    *host.FileLock // bridgeBootLock, from the first restart on
	forward func(Progress)
	overlay *overlayHandle
	// prep: the first boot is known to be followed by the bridge's install and a restart (bridgePrepLaunch), so it gets
	// only bridgePrepShare of the bar and the boots after it have room to go on
	prep bool
}

// bridgePrepShare: the part of the task's bar (per mille) a first boot that only prepares the bridge's install spreads over.
const bridgePrepShare = 500

// ownsBridgeTask: a start with opt has a startup task of its own when it wants the bridge. Not a boot watch, not
// `modavd bridge` (bridgeLocked), not a boot inside a task (bridgeBoot), and not a create's setup: that has its own
// progress plan (createProgress, which needs every boot's own steps) and runs headless, with no boot screen to keep.
func ownsBridgeTask(opt StartOptions) bool {
	return opt.bridgeBoot == nil && opt.watchQemu == nil && !opt.bridgeLocked && !opt.creating
}

func (m *Manager) bridgeBootPath(i int) string {
	return filepath.Join(m.Root.AvdHome(), "."+root.AvdName(i)+".bridge-boot.json")
}

// readBridgeBoot is the task of instance i; ok only while the start that owns it holds bridgeTaskLock.
func (m *Manager) readBridgeBoot(i int) (bridgeBootState, bool) {
	var state bridgeBootState
	data, err := os.ReadFile(m.bridgeBootPath(i))
	if err != nil || json.Unmarshal(data, &state) != nil || state.Round == "" {
		return bridgeBootState{}, false
	}
	return state, m.lockHeld(i, bridgeTaskLock)
}

func (b *bridgeBoot) publish() {
	data, err := json.Marshal(b.state)
	if err == nil {
		err = writeFileReplace(b.m.bridgeBootPath(b.i), data, b.state.Round)
	}
	if err != nil {
		b.m.Log.Debugf("实例 %d 记不下执行桥开机进度: %v", b.i, err)
	}
}

// progress is the Progress of the task's boots, put on one bar for the whole task (the boot screen, status and the
// caller read it; ModAVD/ModAVD#383). The first boot keeps its own values, or spreads over the first bridgePrepShare
// when it is known to be followed by a restart (prep). The bridge's step holds the bar where it is (the script says
// nothing about how far it is). A boot after a restart spreads over the rest of the bar from where the restart put it.
// A boot's "done" is not the task's: the bar stays below 100 % until finish.
func (b *bridgeBoot) progress(p Progress) {
	step, msg, done := p.Step, p.Message, min(max(p.Done, 0), progressTotal)
	switch {
	case b.state.Restarting:
		done = b.from + (progressTotal-1-b.from)*done/progressTotal
	case b.prep:
		done = done * bridgePrepShare / progressTotal
	}
	switch {
	case step == "bridge":
		done = b.state.Done
	case step == "done":
		step, msg, done = readyStepBoot, "正在完成开机设置", b.state.Done
		b.state.SetUp = true
	case b.state.Restarting && (step == "launch" || step == "boot"):
		step = "bridge-restart"
	}
	b.emit(step, msg, min(done, progressTotal-1))
}

// setUp is called right before a boot of the task is recorded as set up (from then on status reads that boot as online):
// the task speaks for the instance from here, so status goes on saying starting, with no online between the setup's
// end and the task's own "done". A nil task has nothing to do.
func (b *bridgeBoot) setUp() {
	if b == nil || b.state.SetUp {
		return
	}
	b.state.SetUp = true
	b.publish()
}

// restart is called right before each bridgeRestart of the task. From the first one until the task ends, a stop that is
// not the task's own is errs.Busy. errs.Canceled when a stop got there first: one under way holds bridgeBootLock, one
// that is over has left no qemu. Either way the instance was shut down on purpose (modavd stop, AUTO-MAS stopping its
// task, the window's ×) and is not booted again. A nil task (a create's setup, `modavd bridge`) has nothing to do.
func (b *bridgeBoot) restart() error {
	if b == nil {
		return nil
	}
	l := b.lock
	if l == nil {
		var ok bool
		var err error
		if l, ok, err = b.m.tryOperationLock(b.i, bridgeBootLock); err != nil {
			return err
		} else if !ok {
			return b.stopped()
		}
	}
	if _, running, err := b.m.qemuOf(b.i); err != nil || !running {
		if b.lock == nil {
			l.Unlock() // taken just now: a task that does not restart does not keep it (a stop is not busy meanwhile)
		}
		if err != nil {
			return err
		}
		return b.stopped()
	}
	b.lock = l
	b.state.SetUp, b.state.Restarting = true, true
	// the first quarter of what is left is the bridge's (its script and the shutdown), the rest the next boot's
	b.from = b.state.Done + (progressTotal-1-b.state.Done)/4
	b.emit("bridge-restart", "正在为执行桥重新开机…", b.from)
	return nil
}

func (b *bridgeBoot) stopped() error {
	return errs.WithDetail(errs.Newf(errs.Canceled, "实例 %d 开机途中被关机，不再为执行桥重启", b.i), errs.Reason, "stopped")
}

func (b *bridgeBoot) emit(step, message string, done int) {
	b.state.Step = step
	b.state.Done = max(b.state.Done, done)
	b.publish()
	if b.forward != nil {
		b.forward(Progress{Step: step, Message: message, Done: b.state.Done, Total: progressTotal})
	}
}

func (m *Manager) clearBridgeBoot(i int) {
	if err := os.Remove(m.bridgeBootPath(i)); err != nil && !os.IsNotExist(err) {
		m.Log.Debugf("实例 %d 删不掉执行桥开机进度: %v", i, err)
	}
}

// finish ends the task (the start that owns it returns res, err): the boot screen gives the windows back now, and a
// stop is no longer busy.
func (b *bridgeBoot) finish(res *StartResult, err error) {
	b.m.clearBridgeBoot(b.i)
	defer func() {
		b.overlay.release()
		if b.lock != nil {
			b.lock.Unlock()
			b.lock = nil
		}
	}()
	if err == nil && res != nil {
		b.overlay.confirm(overlayConfirmWait)
		if b.forward != nil {
			b.forward(Progress{Step: "done", Message: fmt.Sprintf("实例 %d 已就绪（共 %.1f 秒）", b.i, res.TotalSeconds), Done: progressTotal, Total: progressTotal})
		}
	}
}
