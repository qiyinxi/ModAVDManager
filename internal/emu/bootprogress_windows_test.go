//go:build windows

package emu

import (
	"context"
	"os"
	"testing"
	"time"
)

// ModAVD/ModAVD#383, through the real Start (fake adb, fake qemu, temporary root): what status shows of a start (the
// viewer's boot screen, a card whose start this page did not run) is the very bar the caller gets, and nothing is left
// of it once the start is over.
func TestStartPublishesItsBar(t *testing.T) {
	s := newStartRun(t)
	setCap(t, time.Hour)
	s.owedMarker()
	type look struct {
		step       string
		done, info int
		round      string
	}
	var seen []look
	_, err := s.m.Start(context.Background(), s.i, StartOptions{NoBridge: true, Timeout: time.Minute, Progress: func(p Progress) {
		l := look{step: p.Step, done: p.Done, info: -1}
		if bar, ok := s.m.readBootProgress(s.i); ok {
			l.round = bar.Round
			if bar.Done != p.Done || bar.Step != p.Step {
				t.Errorf("%s: published %+v, sent %d", p.Step, bar, p.Done)
			}
		} else {
			t.Errorf("%s: nothing published", p.Step)
		}
		if p.Step == "vulkan_fix" || p.Step == "tune" {
			if in, err := s.m.Info(context.Background(), s.i); err == nil {
				l.info = in.BootProgress
			}
		}
		seen = append(seen, l)
	}})
	if err != nil {
		t.Fatal(err)
	}
	checked := 0
	for _, l := range seen {
		if l.info >= 0 {
			checked++
			if l.info != l.done {
				t.Errorf("status at %s: bar %d, the caller's %d", l.step, l.info, l.done)
			}
		}
		if l.round == "" || l.round != seen[0].round {
			t.Errorf("%s published under round %q (first %q)", l.step, l.round, seen[0].round)
		}
	}
	if checked == 0 {
		t.Fatalf("no setup step seen: %+v", seen)
	}
	if _, err := os.Stat(s.m.bootProgressPath(s.i)); !os.IsNotExist(err) {
		t.Errorf("the bar is left after the start: %v", err)
	}
	if in := infoOf(t, s.m, s.i, &s.q); in.Status != StatusOnline || in.BootProgress != 0 {
		t.Errorf("after the start: %s %d", in.Status, in.BootProgress)
	}
}

// The execution bridge's task speaks for the instance while its start holds it (its bar, not the boot's); a task nobody
// holds is not believed.
func TestStartBarOfTheBridgeTask(t *testing.T) {
	m := markerTestManager(t)
	m.publishBootProgress(2, "r1", "boot", 345)
	task := &bridgeBoot{m: m, i: 2, state: bridgeBootState{Round: "task", Step: "bridge-restart", Done: 700, Restarting: true}}
	task.publish()
	if bar := m.startBar(2, true); bar != 345 {
		t.Errorf("a task nobody holds: %d, want the start's 345", bar)
	}
	_, release := holdBridgeTask(t, m, 2, task.state)
	if bar := m.startBar(2, false); bar != 700 {
		t.Errorf("task: %d, want 700", bar)
	}
	release()
	if bar := m.startBar(2, true); bar != 345 {
		t.Errorf("after the task: %d, want 345", bar)
	}
}

// The boot wait moves the bar by the instance's recent boot times, not by the timeout: with an estimate of a few seconds
// it is well on after a few seconds (by the timeout of a minute it would barely have moved), every value is published,
// and the bar stays in the boot wait's span.
func TestWaitBootBarFollowsTheEstimate(t *testing.T) {
	m, _ := opsTestManager(t)
	q, _ := startSleeper(t)
	bootAdbFakes(t, q, false)
	n := 0
	withVar(t, &waitBootProbe, func(_ *Manager, _ context.Context, _ int, _ time.Duration, _ bool) (bool, bool) {
		n++
		return n > 4, true
	})
	var sent []Progress
	var pub []int
	prog := &progressor{fn: func(p Progress) { sent = append(sent, p) }, pub: func(_ string, done int) { pub = append(pub, done) },
		bootExpect: 4 * time.Second}
	if _, err := m.waitBoot(context.Background(), 3, time.Minute, &q, nil, "", prog, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	if len(sent) < 2 || len(pub) != len(sent) {
		t.Fatalf("sent %+v, published %v", sent, pub)
	}
	for k, p := range sent {
		if p.Step != "boot" || p.Done < bootProgressFrom || p.Done >= bootProgressTo || k > 0 && p.Done <= sent[k-1].Done ||
			pub[k] != p.Done {
			t.Errorf("event %d %+v of %+v (published %v)", k, p, sent, pub)
		}
	}
	// about 3 s of a 4 s estimate; by the old rule (3 s of the 60 s timeout) it would be near 125
	if last := sent[len(sent)-1].Done; last < bootWaitDone(2*time.Second, 4*time.Second) {
		t.Errorf("the bar after the wait: %d, want at least %d", last, bootWaitDone(2*time.Second, 4*time.Second))
	}
}
