//go:build windows

package emu

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"modavd/internal/host"
	"modavd/internal/root"
)

// adbLogCommands is the fake adb log as one string per command (its args joined).
func adbLogCommands(t *testing.T) []string {
	t.Helper()
	b, err := os.ReadFile(os.Getenv(fakeAdbLogEnv))
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		var args []string
		if json.Unmarshal([]byte(line), &args) == nil {
			out = append(out, strings.Join(args, " "))
		}
	}
	return out
}

// adbPortArg is the private adb server port of a command (another root, another port).
var adbPortArg = regexp.MustCompile(`-P [0-9]+ `)

// firstIndex is the index of the first command containing sub, -1 when none.
func firstIndex(cmds []string, sub string) int {
	return slices.IndexFunc(cmds, func(c string) bool { return strings.Contains(c, sub) })
}

// The tuning of an initialized instance runs in lanes: the merged guest shells are sent, the clock source is still
// read after every other step, /sdcard is waited for alongside (and not once more after the setup), and the result is
// the serial one's.
func TestStartLanesKeepOrderAndWaitSDCardAlongside(t *testing.T) {
	s := newStartRun(t)
	setCap(t, time.Hour)
	res, err := s.start(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	cmds := adbLogCommands(t)
	clock := firstIndex(cmds, "current_clocksource")
	if clock < 0 {
		t.Fatalf("clock source never read: %q", cmds)
	}
	for _, sub := range []string{"svc wifi enable", "hide_error_dialogs", "REQUEST_INSTALL_PACKAGES", "SurfaceFlinger 1004",
		"dirty_expire_centisecs", "page_reporting_order"} {
		if k := firstIndex(cmds, sub); k < 0 || k > clock {
			t.Errorf("%q at %d, clock source at %d", sub, k, clock)
		}
	}
	// the download disk after the data file system is grown (its first round judges the free space), before the
	// resource watch and the display mode preset
	dl := firstIndex(cmds, "modavd-dldisk.sh daemon")
	if grow := firstIndex(cmds, "stat -f -c"); grow < 0 || dl < grow {
		t.Errorf("download disk at %d, data space read at %d", dl, grow)
	}
	for _, sub := range []string{"modavd-reswatch.sh daemon", "modavd-vkmode.sh daemon"} {
		if k := firstIndex(cmds, sub); dl < 0 || k < dl {
			t.Errorf("%q at %d, download disk at %d", sub, k, dl)
		}
	}
	// merged shells
	net := firstIndex(cmds, "svc wifi enable")
	if net < 0 || !strings.Contains(cmds[net], " daemon") || !strings.Contains(cmds[net], statusMarker) {
		t.Errorf("network shell: %q", cmds[max(net, 0)])
	}
	if k := firstIndex(cmds, "hide_error_dialogs"); k < 0 || !strings.Contains(cmds[k], "network_watchlist_enabled 0") {
		t.Errorf("settings shell not merged: %q", cmds)
	}
	// /sdcard: probed before the clock source, never after it
	probes := 0
	for k, c := range cmds {
		if strings.Contains(c, sdcardProbeMarker) {
			probes++
			if k > clock {
				t.Errorf("/sdcard probed after the setup (%d > %d)", k, clock)
			}
		}
	}
	if probes == 0 {
		t.Error("/sdcard never probed")
	}
	if res.FirstBoot {
		t.Errorf("result: %+v", res)
	}
}

// The serial order (a new instance, or afterBootParallel off) sends the same guest commands as the lanes, /sdcard
// after the setup.
func TestStartSerialSendsTheSameCommands(t *testing.T) {
	run := func(parallel bool) (kept []string, res *StartResult) {
		// a subtest each: the fake qemu of one run is gone before the other (it would count against the host's spare)
		t.Run(fmt.Sprintf("parallel=%t", parallel), func(t *testing.T) { kept, res = startCommands(t, parallel) })
		return kept, res
	}
	serial, rs := run(false)
	lanes, rl := run(true)
	if rs == nil || rl == nil {
		t.FailNow()
	}
	if !slices.Equal(serial, lanes) {
		t.Errorf("serial and lanes differ:\nonly serial %q\nonly lanes  %q", minusAll(serial, lanes), minusAll(lanes, serial))
	}
	if rs.HostIME != rl.HostIME || rs.FirstBoot != rl.FirstBoot || (rs.LogcatFile == "") != (rl.LogcatFile == "") {
		t.Errorf("results differ: %+v / %+v", rs, rl)
	}
}

// startCommands runs a start with the lanes on or off and returns the guest commands it sent, sorted, without the
// /sdcard probes.
func startCommands(t *testing.T, parallel bool) ([]string, *StartResult) {
	withVar(t, &afterBootParallel, parallel)
	s := newStartRun(t)
	setCap(t, time.Hour)
	res, err := s.start(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	cmds := adbLogCommands(t)
	if !parallel {
		clock := firstIndex(cmds, "current_clocksource")
		if probe := firstIndex(cmds, sdcardProbeMarker); probe < clock {
			t.Errorf("serial: /sdcard probed at %d, before the setup ended (%d)", probe, clock)
		}
	}
	var kept []string
	for _, c := range cmds {
		if !strings.Contains(c, sdcardProbeMarker) {
			kept = append(kept, adbPortArg.ReplaceAllString(c, "-P N "))
		}
	}
	slices.Sort(kept)
	return kept, res
}

// A stop seen by one lane ends the others at their next step, and the /sdcard wait with them.
func TestWaitSDCardUntilHalts(t *testing.T) {
	s := newStartRun(t)
	t.Setenv(fakeAdbSdcardFailEnv, "1")
	t0 := time.Now()
	calls := 0
	ok := s.m.waitSDCardUntil(context.Background(), s.i, func() bool { calls++; return calls > 2 })
	if ok || time.Since(t0) > 10*time.Second {
		t.Errorf("ok %t after %v", ok, time.Since(t0))
	}
	t.Setenv(fakeAdbSdcardFailEnv, "")
	if !s.m.waitSDCardUntil(context.Background(), s.i, func() bool { return false }) {
		t.Error("a writable /sdcard not seen")
	}
}

func TestCutStatus(t *testing.T) {
	before, status := cutStatus("started 12\n" + statusMarker + "\nwatchers: 34\n")
	if before != "started 12\n" || status != "watchers: 34\n" {
		t.Errorf("%q / %q", before, status)
	}
	if before, status := cutStatus("adb: device offline"); before != "adb: device offline" || status != "" {
		t.Errorf("no marker: %q / %q", before, status)
	}
	if got := withStatus("su 0 sh /x daemon 4", "/x"); got != "su 0 sh /x daemon 4; echo "+statusMarker+"; su 0 sh /x status" {
		t.Errorf("withStatus %q", got)
	}
}

func TestSleepUntilReported(t *testing.T) {
	withVar(t, &bootReportPoll, 10*time.Millisecond)
	t0 := time.Now()
	n := 0
	if !sleepUntilReported(context.Background(), 5*time.Second, func() bool { n++; return n >= 3 }) {
		t.Fatal("false")
	}
	if d := time.Since(t0); d > 2*time.Second {
		t.Errorf("not cut short: %v", d)
	}
	t0 = time.Now()
	if !sleepUntilReported(context.Background(), 200*time.Millisecond, func() bool { return false }) {
		t.Fatal("false")
	}
	if d := time.Since(t0); d < 180*time.Millisecond {
		t.Errorf("woke early: %v", d)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if sleepUntilReported(ctx, time.Second, func() bool { return false }) {
		t.Error("true after cancel")
	}
}

// The sdcard lane's yes is not taken on trust: /sdcard asked once more after the lanes; when that says no (Android
// restarted under the same QEMU meanwhile), start waits for it again.
func TestStartRechecksSDCardAfterLanes(t *testing.T) {
	s := newStartRun(t)
	setCap(t, time.Hour)
	var probes atomic.Int32
	s.m.ADB.Exec = func(c context.Context, args []string, stdout, stderr io.Writer) int {
		code := fakeAdbInProcess(c, args, stdout, stderr)
		if strings.Contains(strings.Join(args, " "), sdcardProbeMarker) && probes.Add(1) == 2 {
			return 1 // the lane's probe said yes, the one after the lanes says no
		}
		return code
	}
	if _, err := s.start(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	cmds := adbLogCommands(t)
	clock := firstIndex(cmds, "current_clocksource")
	last := -1
	for k, c := range cmds {
		if strings.Contains(c, sdcardProbeMarker) {
			last = k
		}
	}
	if n := probes.Load(); n < 3 || last < clock {
		t.Errorf("%d probes, the last at %d, clock source at %d: the stale yes was taken", n, last, clock)
	}
}

// A stop request one lane saw ends the setup even when it is taken back before the lanes are joined (a stop that
// was canceled, QEMU still alive): the skipped steps are not passed off as done.
func TestAfterBootLanesKeepAWithdrawnStop(t *testing.T) {
	s := newStartRun(t)
	setCap(t, time.Hour)
	withVar(t, &afterBootFindQemu, func(*Manager, int) (host.Process, bool, error) { return s.q, true, nil })
	locked, unlocked := make(chan struct{}), make(chan struct{})
	var once sync.Once
	var unlock func()
	s.m.ADB.Exec = func(c context.Context, args []string, stdout, stderr io.Writer) int {
		cmd := strings.Join(args, " ")
		switch {
		case strings.Contains(cmd, "modavd-dldisk.sh daemon"):
			once.Do(func() {
				if !s.m.recordStoppedQemu(s.i, s.q) {
					t.Error("could not record the stop")
				}
				l, err := s.m.lock(context.Background(), s.i, "stop", time.Second, "正在关机")
				if err != nil {
					t.Error(err)
				}
				unlock = func() {
					if l != nil {
						l.Unlock()
					}
				}
				close(locked)
			})
		case strings.Contains(cmd, "hide_error_dialogs"):
			// the settings lane ends this step with the stop requested: its next halt sees it. The request is taken
			// back right after, well before the start's own 250 ms watch is sure to look.
			<-locked
			defer time.AfterFunc(30*time.Millisecond, func() { unlock(); close(unlocked) })
		case strings.Contains(cmd, "SurfaceFlinger 1004"):
			// the screenshot lane is mid-step through the whole stop and finishes it after the take-back: the stop
			// its neighbour saw still holds it
			<-unlocked
		}
		return fakeAdbInProcess(c, args, stdout, stderr)
	}
	// an error, not online: the end of a start that writes the setup done is not reached
	if _, err := s.start(context.Background(), nil); err == nil {
		t.Fatal("started as if never stopped")
	}
	cmds := adbLogCommands(t)
	for _, sub := range []string{"current_clocksource", "write_cache"} {
		if k := firstIndex(cmds, sub); k >= 0 {
			t.Errorf("setup went on after the stop: %q sent (%d)", sub, k)
		}
	}
}

// minusAll is a with one occurrence of each item of b taken away.
func minusAll(a, b []string) []string {
	left := slices.Clone(a)
	for _, s := range b {
		if k := slices.Index(left, s); k >= 0 {
			left = slices.Delete(left, k, k+1)
		}
	}
	return left
}

// The boot wait asks again as soon as the emulator writes bootcompleted.ini, not a poll later; only once: should
// getprop still say no, the polls go on at their pace.
func TestWaitBootWakesOnBootReport(t *testing.T) {
	withVar(t, &bootPollInterval, 5*time.Second)
	withVar(t, &bootReportPoll, 20*time.Millisecond)
	m, _ := opsTestManager(t)
	q, _ := startSleeper(t)
	bootAdbFakes(t, q, false)
	var reportedAt atomic.Int64 // unix ms the emulator "wrote" the file; 0 before
	emulatorReportedBoot = func(*root.Root, int, host.Process) bool { return reportedAt.Load() != 0 }
	var probes atomic.Int32
	saved := waitBootProbe
	t.Cleanup(func() { waitBootProbe = saved })
	waitBootProbe = func(_ *Manager, _ context.Context, _ int, _ time.Duration, _ bool) (bool, bool) {
		probes.Add(1)
		return reportedAt.Load() != 0, true
	}
	time.AfterFunc(700*time.Millisecond, func() { reportedAt.Store(time.Now().UnixMilli()) })
	if _, err := m.waitBoot(context.Background(), 3, time.Minute, &q, nil, "", &progressor{}, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(time.UnixMilli(reportedAt.Load())); d > time.Second {
		t.Errorf("returned %v after the report", d)
	}
	if n := probes.Load(); n != 2 {
		t.Errorf("%d probes", n)
	}
}

// Once woken by the report, a getprop that still says no waits a whole poll: the file is not looked at again, and an
// adb that answers is not re-registered.
func TestWaitBootWakesOnBootReportOnce(t *testing.T) {
	withVar(t, &bootPollInterval, 600*time.Millisecond)
	withVar(t, &bootReportPoll, 20*time.Millisecond)
	m, _ := opsTestManager(t)
	q, _ := startSleeper(t)
	tries := bootAdbFakes(t, q, true)
	var probes atomic.Int32
	saved := waitBootProbe
	t.Cleanup(func() { waitBootProbe = saved })
	waitBootProbe = func(_ *Manager, _ context.Context, _ int, _ time.Duration, _ bool) (bool, bool) {
		return probes.Add(1) >= 4, true
	}
	t0 := time.Now()
	if _, err := m.waitBoot(context.Background(), 3, time.Minute, &q, nil, "", &progressor{}, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	// probe 1, woken after ~20 ms, probe 2, two whole polls (probes 3, 4): about 1.2 s
	if d := time.Since(t0); d < time.Second || d > 3*time.Second {
		t.Errorf("waited %v", d)
	}
	// adb answered all along: not the case of an Android up behind an adb that does not answer
	if n := tries.Load(); n != 0 {
		t.Errorf("%d register tries", n)
	}
}

// A cancel seen by a lane ends it at its next step, and the others with it; nothing after the lanes runs.
func TestAfterBootLanesStopOnCancel(t *testing.T) {
	s := newStartRun(t)
	setCap(t, time.Hour)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s.m.ADB.Exec = func(c context.Context, args []string, stdout, stderr io.Writer) int {
		if strings.Contains(strings.Join(args, " "), "modavd-dldisk.sh daemon") {
			cancel()
		}
		return fakeAdbInProcess(c, args, stdout, stderr)
	}
	if _, err := s.start(ctx, nil); err == nil {
		t.Fatal("no error")
	}
	cmds := adbLogCommands(t)
	for _, sub := range []string{"modavd-reswatch.sh", "modavd-vkmode.sh daemon", "current_clocksource"} {
		if k := firstIndex(cmds, sub); k >= 0 {
			t.Errorf("%q sent after the cancel (%d)", sub, k)
		}
	}
	// a step run on the canceled context sends nothing (adb returns at once) but logs its failure
	for _, msg := range s.logs.Messages() {
		if strings.Contains(msg, "modavd-reswatch.sh") || strings.Contains(msg, "时钟源") {
			t.Errorf("a step ran after the cancel: %s", msg)
		}
	}
}
