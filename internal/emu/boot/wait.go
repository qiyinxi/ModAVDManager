// Package bootwait watches a single adopted or launched Android boot.
package boot

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"modavd/internal/emu/diag"
	"modavd/internal/errs"
	"modavd/internal/host"
)

type Request struct {
	Index                                                                int
	Timeout, Tick, Report, Poll, ReportPoll, RegisterEvery, AdbAfterBoot time.Duration
	Emulator, Adopted                                                    *host.Process
	LogsDir, LogPath                                                     string
	PackagedLauncher                                                     bool
}

// UseRegistrationHint limits the private ADB notification to a new packaged launch.
func (r Request) UseRegistrationHint() bool {
	return bootRegistrationHint && r.Emulator != nil && r.Adopted == nil && r.PackagedLauncher
}

type Processes struct {
	Find             func() (host.Process, bool, error)
	Stopped, Closing func(host.Process) bool
	StopHeld         func() bool
}

type Device struct {
	// Any notification wakes probing. Only a new transport may need a
	// one-time restore if it subsequently disappears.
	Registration <-chan bool
	// Restore distinguishes refusing preflight from entering the send path.
	Restore    func(context.Context, host.Process) (attempted, sent bool)
	Probe      func(context.Context, bool) (bool, bool)
	Register   func(context.Context) bool
	Authorized func()
	Recover    func(context.Context) (bool, error)
	Unusable   func(time.Time) error
}

type Reporting struct {
	ClassicReported   func(host.Process) bool
	OnClassicReported func()
	// PackagedReported reports only a complete engine marker appended by this launch.
	PackagedReported func() bool
	FirstAnswer      func()
	// Crashed is the error of a guest that cannot finish this boot, nil while it still may. Asked while adb does not answer.
	Crashed  func() error
	Progress func(time.Duration, bool) bool
}

var ErrClosing = errs.Wrap(errs.Canceled, context.Canceled, "已取消")
var ErrStopped = errs.WithDetail(errs.New(errs.Canceled, "开机被关机打断"), errs.Reason, "stopped")

var ErrAdoptedGone = errors.New("adopted qemu exited before boot completed")

const registrationProbeInterval = 5 * time.Second
const restoreBudget = time.Second

// Wait does not acquire instance locks or change which boot the caller owns.
func Wait(ctx context.Context, in Request, p Processes, d Device, b Reporting, onQemu func(host.Process), stopSeen *bool, early func() bool) (host.Process, error) {
	started := time.Now()
	deadline := started.Add(in.Timeout)
	probeUntil := deadline
	if parentDeadline, ok := ctx.Deadline(); ok && parentDeadline.Before(probeUntil) {
		probeUntil = parentDeadline
	}
	nextTick, nextReport := started.Add(in.Tick), started.Add(in.Report)
	// booted: when the emulator was first seen to report Android booted; lastRegister: the last RegisterBooted try
	var booted, lastRegister time.Time
	var lastProbe time.Time
	var registered host.Process
	var retryAt time.Time
	var reportAt time.Time
	var reportOwner host.Process
	report := b.PackagedReported
	if !in.UseRegistrationHint() || d.Restore == nil {
		report = nil
	}
	registrationAttempted := false
	restore := func(q host.Process) bool {
		if registrationAttempted || time.Until(probeUntil) <= restoreBudget || p.Stopped(q) || p.Closing(q) {
			return false
		}
		attempt, cancel := context.WithTimeout(ctx, restoreBudget)
		defer cancel()
		attempted, sent := d.Restore(attempt, q)
		registrationAttempted = attempted
		return sent
	}
	sawADB := false
	wokeOnReport := false // the wait was cut short by bootcompleted.ini (see the sleep below)
	for {
		if err := contextError(ctx); err != nil {
			return host.Process{}, err
		}
		q, found, err := p.Find()
		if err != nil {
			return host.Process{}, err
		}
		if registered.PID != 0 && (!found || q.PID != registered.PID || q.Created != registered.Created) {
			registered = host.Process{}
		}
		replaced := found && in.Adopted != nil && DifferentProcess(*in.Adopted, q)
		if replaced {
			found = false // neither register nor probe the replacement on the old boot's behalf
		}
		// A log marker is for this launch, not for a replacement qemu.
		if report != nil {
			if reportOwner.PID != 0 && (!found || DifferentProcess(reportOwner, q) || q.Created == 0) {
				report = nil
			} else if found && q.PID != 0 && q.Created != 0 {
				reportOwner = q
			}
		}
		if found && onQemu != nil {
			// before the getprop, which may take seconds: a cancel then must find qemu already recorded
			onQemu(q)
			if err := contextError(ctx); err != nil {
				return host.Process{}, err
			}
		}
		answered := false
		if found {
			if p.Stopped(q) {
				return host.Process{}, ErrStopped
			}
			if p.Closing(q) {
				return host.Process{}, ErrClosing
			}
			var done bool
			// Thin out only getprop before registration. Keep the first probe,
			// a periodic fallback and full polling near either deadline.
			if d.Registration == nil || time.Since(lastProbe) >= registrationProbeInterval || time.Until(probeUntil) <= registrationProbeInterval {
				lastProbe = time.Now()
				done, answered = d.Probe(ctx, in.Emulator == nil)
				if answered {
					registered = host.Process{}
					d.Registration = nil
				}
			}
			if !sawADB && (done || answered) {
				sawADB = true
				if b.FirstAnswer != nil {
					b.FirstAnswer()
				}
			}
			if context.Cause(ctx) == ErrStopped || p.Stopped(q) {
				return host.Process{}, ErrStopped
			}
			if done {
				return q, nil
			}
			if !answered && b.Crashed != nil {
				if err := b.Crashed(); err != nil {
					return host.Process{}, err
				}
			}
			if in.PackagedLauncher && answered && d.Authorized != nil {
				d.Authorized()
			}
			if answered && early != nil && early() {
				early = nil
				continue
			}
			if in.PackagedLauncher && !answered && d.Recover != nil {
				again, err := d.Recover(ctx)
				if err != nil {
					return host.Process{}, err
				}
				if again {
					registered = host.Process{}
					d.Registration = nil
					report = nil // authorization recovery owns this path
					continue
				}
			}
		}
		if err := contextError(ctx); err != nil {
			return host.Process{}, err
		}
		// The guest may restart adbd just after it appeared. Give the transport
		// a full poll to settle first. Only the same launch gets one attempt.
		if registered.PID != 0 && !time.Now().Before(retryAt) {
			registered = host.Process{}
			// Preserve the old notification's single opportunity. If it comes
			// first, a later engine report does not start another preflight.
			report = nil
			if restore(q) {
				continue
			}
		}
		// The packaged engine can finish even when track-devices never saw an
		// authorizing/device transport. Give ADB two polls to settle, then use
		// the same single, identity-checked restore. Only an actual send attempt
		// uses the registration budget; preflight refusal leaves a later
		// ordinary notification usable. A marker is not ADB readiness.
		if report != nil && !registrationAttempted && !sawADB && found && reportOwner.PID != 0 {
			if report() {
				if reportAt.IsZero() {
					reportAt = time.Now()
				}
				if time.Since(reportAt) >= 2*in.Poll {
					report = nil
					if restore(q) {
						d.Registration = nil
						continue // confirm with the normal boot probe immediately
					}
				}
			} else {
				reportAt = time.Time{}
			}
		}
		// Android is up but adb does not answer: register the instance with a private server that came up (or was
		// restarted) after the emulator's own registration, and stop waiting once that has not helped for a while.
		if found {
			// (adb answering, only not booted yet, is the moment between the guest's report and the emulator's file)
			if booted.IsZero() && !answered && !in.PackagedLauncher && b.ClassicReported(q) {
				booted = time.Now()
				b.OnClassicReported()
			}
			if !booted.IsZero() {
				if time.Since(lastRegister) >= in.RegisterEvery {
					lastRegister = time.Now()
					if d.Register(ctx) {
						continue // ask getprop again right away
					}
				}
				if time.Since(booted) >= in.AdbAfterBoot {
					return host.Process{}, d.Unusable(booted)
				}
			}
		}
		if in.Adopted != nil && stopSeen != nil && !*stopSeen && p.StopHeld() {
			*stopSeen = true
		}
		if in.Adopted != nil && (replaced || !found && !in.Adopted.Alive()) {
			return host.Process{}, errs.WithBootResult(errs.Wrap(errs.LaunchFailed, ErrAdoptedGone,
				fmt.Sprintf("ModAVD 实例 %d 的模拟器启动后意外退出，没能识别原因", in.Index)).WithOutput(fmt.Sprintf("pid %d", in.Adopted.PID)),
				errs.BootResultEmulatorExitedBeforeBoot)
		}
		if !time.Now().Before(deadline) {
			if !booted.IsZero() {
				return host.Process{}, d.Unusable(booted)
			}
			return host.Process{}, diag.BootTimeoutError(in.Index, in.Timeout, in.LogsDir, in.LogPath)
		}
		if !found && in.Emulator != nil && !in.Emulator.Alive() {
			code := "未知"
			if c, ok := in.Emulator.ExitCode(); ok {
				code = strconv.FormatUint(uint64(c), 10)
			}
			return host.Process{}, diag.EmulatorExitedError(in.Index, code, in.LogPath)
		}
		if now := time.Now(); !now.Before(nextTick) && b.Progress != nil {
			elapsed := now.Sub(started)
			if b.Progress(elapsed, !now.Before(nextReport)) {
				nextReport = now.Add(in.Report)
			}
			nextTick = now.Add(in.Tick)
		}
		if d.Registration != nil {
			select {
			case <-ctx.Done():
				return host.Process{}, contextError(ctx)
			case seen := <-d.Registration:
				if seen && !registrationAttempted && found && q.PID != 0 && q.Created != 0 && in.UseRegistrationHint() && d.Restore != nil {
					registered = q
					retryAt = time.Now().Add(in.Poll)
				}
				d.Registration = nil
			case <-time.After(in.Poll):
			}
			continue
		}
		// the emulator writes bootcompleted.ini when the guest reports the boot done: asked again at once then, not up to
		// a poll later (half a second of every boot on average)
		// (once per boot: should getprop still say no, the polls go on at their pace)
		watch := !in.PackagedLauncher && found && booted.IsZero() && !wokeOnReport
		if !SleepUntilReported(ctx, in.Poll, in.ReportPoll, func() bool {
			if watch && b.ClassicReported(q) {
				wokeOnReport = true
			}
			return wokeOnReport && watch
		}) {
			return host.Process{}, contextError(ctx)
		}
	}
}

func contextError(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return errs.Wrap(errs.Canceled, err, "已取消")
	}
	return nil
}
func sleep(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}
func DifferentProcess(old, now host.Process) bool {
	return old.PID != 0 && (old.PID != now.PID || old.Created != 0 && now.Created != 0 && old.Created != now.Created)
}
func SleepUntilReported(ctx context.Context, d, poll time.Duration, reported func() bool) bool {
	end := time.Now().Add(d)
	for {
		left := time.Until(end)
		if left <= 0 {
			return true
		}
		if !sleep(ctx, min(left, poll)) {
			return false
		}
		if reported() {
			return true
		}
	}
}
