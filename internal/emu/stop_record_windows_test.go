package emu

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"modavd/internal/logx"
	"modavd/internal/win"
)

// withBeforeShutdown is f's side effects plus a beforeShutdown that is recorded in f.calls (as "before_shutdown") and
// then runs step (nil: returns at once); budget receives its budget. entered is closed once that record is written.
// With a step (one that may hang and be left behind), HOME first waits for entered: the record is written on the
// step's goroutine, and without that sync the fake's later writes and the test's reads would race with it (go test
// -race). A test that reads f after a stop that sent no HOME waits for entered itself.
func withBeforeShutdown(f *stopFake, budget *time.Duration, step func()) (ops stopOps, entered <-chan struct{}) {
	ops = f.ops()
	in := make(chan struct{})
	ops.beforeShutdown = func(b time.Duration) {
		f.calls = append(f.calls, "before_shutdown")
		if f.at == nil {
			f.at = map[string]time.Time{}
		}
		f.at["before_shutdown"] = time.Now()
		*budget = b
		close(in)
		if step != nil {
			step()
		}
	}
	if step != nil {
		home := ops.home
		ops.home = func(d time.Duration) (bool, string) {
			<-in
			return home(d)
		}
	}
	return ops, in
}

// waitEntered fails the test when the step was not entered within a second.
func waitEntered(t *testing.T, entered <-chan struct{}) {
	t.Helper()
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("beforeShutdown was not called")
	}
}

func runStopOps(ctx context.Context, force bool, ops stopOps) (string, bool, error, []string) {
	c := &logx.Collector{}
	method, synced, err := runStop(ctx, logx.New(c.Sink()), 3, force, time.Now(), ops)
	return method, synced, err, c.Messages()
}

// The normal path records before HOME (the game still in front), with the budget for a prepare that took no time;
// Force, an unusable private adb and the launching path never do.
func TestRunStopBeforeShutdownPaths(t *testing.T) {
	var budget time.Duration
	f := &stopFake{syncOK: true}
	ops, _ := withBeforeShutdown(f, &budget, nil)
	method, synced, err, warns := runStopOps(context.Background(), false, ops)
	if err != nil || method != "graceful" || !synced || len(warns) != 0 {
		t.Fatalf("normal: %s %v %v %q", method, synced, err, warns)
	}
	if got := strings.Join(f.calls, ","); got != "prepare,before_shutdown,home,sync,graceful" {
		t.Fatalf("normal: calls %s", got)
	}
	if budget > beforeShutdownMax || budget < beforeShutdownMax-500*time.Millisecond {
		t.Fatalf("normal: budget %v", budget)
	}

	f = &stopFake{syncOK: true}
	ops, _ = withBeforeShutdown(f, &budget, nil)
	if _, _, err, _ := runStopOps(context.Background(), true, ops); err != nil || slices.Contains(f.calls, "before_shutdown") {
		t.Fatalf("force: %v %v", err, f.calls)
	}

	f = &stopFake{problem: "私有 adb server（端口 20050）4 秒内没起来"}
	ops, _ = withBeforeShutdown(f, &budget, nil)
	if _, _, err, _ := runStopOps(context.Background(), false, ops); err != nil || slices.Contains(f.calls, "before_shutdown") {
		t.Fatalf("console: %v %v", err, f.calls)
	}

	f = &stopFake{}
	ops, _ = withBeforeShutdown(f, &budget, nil)
	if _, _, err := runLaunchingStop(context.Background(), logx.Nop(), 3, 13*time.Second, ops); err != nil ||
		slices.Contains(f.calls, "before_shutdown") {
		t.Fatalf("launching: %v %v", err, f.calls)
	}
}

// A step that hangs costs at most its budget + grace: the stop goes on with HOME, the sync and the shutdown, the same
// method and no warning, and Android's window is shorter only by that.
func TestRunStopBeforeShutdownHangs(t *testing.T) {
	savedMax, savedGrace := beforeShutdownMax, beforeShutdownGrace
	t.Cleanup(func() { beforeShutdownMax, beforeShutdownGrace = savedMax, savedGrace })
	beforeShutdownMax, beforeShutdownGrace = 1100*time.Millisecond, 200*time.Millisecond

	release := make(chan struct{})
	defer close(release)
	var budget time.Duration
	f := &stopFake{syncOK: true}
	ops, _ := withBeforeShutdown(f, &budget, func() { <-release })
	started := time.Now()
	method, synced, err, warns := runStopOps(context.Background(), false, ops)
	if err != nil || method != "graceful" || !synced || len(warns) != 0 {
		t.Fatalf("got %s %v %v %q", method, synced, err, warns)
	}
	if got := strings.Join(f.calls, ","); got != "prepare,before_shutdown,home,sync,graceful" {
		t.Fatalf("calls %s", got)
	}
	if d := f.at["home"].Sub(started); d < 1300*time.Millisecond || d > 2500*time.Millisecond {
		t.Fatalf("HOME %v after the first look", d)
	}
	if f.window > gracefulDeadline-1300*time.Millisecond || f.window < gracefulDeadline-3*time.Second {
		t.Fatalf("graceful window %v", f.window)
	}

	// a cancel while it runs: no HOME, no shutdown
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(50*time.Millisecond, cancel)
	f = &stopFake{syncOK: true}
	ops, entered := withBeforeShutdown(f, &budget, func() { <-release })
	_, _, err, _ = runStopOps(ctx, false, ops)
	waitEntered(t, entered)
	if err == nil || strings.Join(f.calls, ",") != "prepare,before_shutdown" {
		t.Fatalf("canceled: %v %v", err, f.calls)
	}
}

// The real side effects send the two fixed command lines to the instance on the private server.
func TestStopOpsBeforeShutdownCommands(t *testing.T) {
	r, log := portPlanRoot(t)
	m := New(r, logx.Nop())
	six := 6
	if _, err := m.Create(context.Background(), CreateRequest{filesOnly: true, Index: &six}); err != nil {
		t.Fatal(err)
	}
	ops := m.stopOpsFor(context.Background(), 6, win.Process{PID: 0xFFFFFFFC})
	ops.beforeShutdown(3 * time.Second)
	b, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	var cmds []string
	for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		var args []string
		if err := json.Unmarshal([]byte(line), &args); err != nil {
			t.Fatalf("fake adb log line %q: %v", line, err)
		}
		all := strings.Join(args, " ")
		if !strings.Contains(all, "-s emulator-21060 ") || !strings.HasPrefix(all, fmt.Sprintf("-P %d ", r.AdbServerPort())) {
			t.Errorf("adb %q: not instance 6 on the private server", args)
		}
		if i := slices.Index(args, "shell"); i >= 0 {
			cmds = append(cmds, strings.Join(args[i+1:], " "))
		}
	}
	if !slices.Equal(cmds, []string{hgDownloadCommand, clocksourceKernelCommand}) {
		t.Fatalf("shell commands %q", cmds)
	}
}
