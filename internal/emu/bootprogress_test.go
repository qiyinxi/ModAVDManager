package emu

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"modavd/internal/adb"
	"modavd/internal/logx"
	"modavd/internal/root"
	"modavd/internal/testutil"
)

// bootTestManager is a manager on a temporary root (nothing of it is ever started).
func bootTestManager(t *testing.T) *Manager {
	t.Helper()
	r, err := root.New(testutil.TempDir(t))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(r.AvdHome(), 0o755); err != nil {
		t.Fatal(err)
	}
	return &Manager{Root: r, Log: logx.Nop(), ADB: adb.New(r, logx.Nop())}
}

// TestBootWaitDone: the boot wait's bar goes evenly to bootEstimateShare of its span while the estimate lasts, then on
// towards its end without ever reaching it; it never goes back, and an estimate of zero is the default one.
func TestBootWaitDone(t *testing.T) {
	span := float64(bootProgressTo - bootProgressFrom)
	expect := 20 * time.Second
	if got := bootWaitDone(0, expect); got != bootProgressFrom {
		t.Errorf("at the start: %d, want %d", got, bootProgressFrom)
	}
	if got, want := bootWaitDone(10*time.Second, expect), bootProgressFrom+int(span*bootEstimateShare/2); got != want {
		t.Errorf("half the estimate: %d, want %d", got, want)
	}
	if got, want := bootWaitDone(expect, expect), bootProgressFrom+int(span*bootEstimateShare); got != want {
		t.Errorf("the estimate used up: %d, want %d", got, want)
	}
	// past the estimate: closer and closer to the end, never at it
	past := bootWaitDone(2*expect, expect)
	if past <= bootWaitDone(expect, expect) || past >= bootProgressTo {
		t.Errorf("one estimate over: %d", past)
	}
	if got := bootWaitDone(100*expect, expect); got != bootProgressTo-1 {
		t.Errorf("far over the estimate: %d, want %d", got, bootProgressTo-1)
	}
	last := -1
	for s := 0; s <= 600; s++ {
		got := bootWaitDone(time.Duration(s)*time.Second, expect)
		if got < last || got < bootProgressFrom || got >= bootProgressTo {
			t.Fatalf("at %d s: %d after %d", s, got, last)
		}
		last = got
	}
	// no estimate: the default one
	if bootWaitDone(defaultBootEstimate, 0) != bootWaitDone(defaultBootEstimate, defaultBootEstimate) {
		t.Error("an estimate of zero is not the default")
	}
	// a negative elapsed time (a clock step) is the start
	if got := bootWaitDone(-time.Second, expect); got != bootProgressFrom {
		t.Errorf("negative elapsed: %d", got)
	}
}

// TestBootEstimateOf: the median of the last boots; no history (or nothing usable in it) is the default.
func TestBootEstimateOf(t *testing.T) {
	cases := []struct {
		in   []float64
		want time.Duration
	}{
		{nil, defaultBootEstimate},
		{[]float64{0, -3}, defaultBootEstimate},
		{[]float64{25}, 25 * time.Second},
		{[]float64{40, 20, 22}, 22 * time.Second},        // one slow boot does not pull it
		{[]float64{20, 30, 22, 26}, 24 * time.Second},    // even: the middle two
		{[]float64{18, 0, 21, -1, 19}, 19 * time.Second}, // the unusable ones are left out
	}
	for _, c := range cases {
		if got := bootEstimateOf(c.in); got != c.want {
			t.Errorf("bootEstimateOf(%v) = %v, want %v", c.in, got, c.want)
		}
	}
}

// TestBootHistory: the instance's last bootHistoryMax boot times are kept, and they give the estimate; a value that is
// no boot time is not recorded.
func TestBootHistory(t *testing.T) {
	m := bootTestManager(t)
	if got := m.bootEstimate(3); got != defaultBootEstimate {
		t.Fatalf("no history: %v", got)
	}
	if filepath.Dir(m.bootHistoryPath(3)) != m.Root.AvdHome() || filepath.Base(m.bootHistoryPath(3)) != ".mas_3.boot-times.json" {
		t.Fatalf("history path = %s", m.bootHistoryPath(3))
	}
	for _, s := range []float64{90, 91, 92, 20.04, 21, 0, -1, 22, 23, 24} {
		m.recordBootSeconds(3, s)
	}
	h := m.readBootHistory(3)
	if len(h.Seconds) != bootHistoryMax {
		t.Fatalf("history %v, want the last %d boots", h.Seconds, bootHistoryMax)
	}
	want := []float64{20, 21, 22, 23, 24}
	for k := range want {
		if h.Seconds[k] != want[k] {
			t.Fatalf("history %v, want %v", h.Seconds, want)
		}
	}
	if got := m.bootEstimate(3); got != 22*time.Second {
		t.Errorf("estimate %v, want 22s", got)
	}
	// another instance has its own
	if got := m.bootEstimate(4); got != defaultBootEstimate {
		t.Errorf("instance 4: %v", got)
	}
	// a file that cannot be read is no history
	if err := os.WriteFile(m.bootHistoryPath(4), []byte("{"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := m.bootEstimate(4); got != defaultBootEstimate {
		t.Errorf("broken history: %v", got)
	}
	m.removeLockFiles(3)
	if _, err := os.Stat(m.bootHistoryPath(3)); !os.IsNotExist(err) {
		t.Errorf("history left after delete: %v", err)
	}
}

// TestProgressorPublishes: what a start sends is what it publishes for the boot screen and status, the same values in
// the same order, also with no caller listening; the published bar only grows and is below the total until done.
func TestProgressorPublishes(t *testing.T) {
	type ev struct {
		step string
		done int
	}
	var sent, pub []ev
	p := &progressor{fn: func(pr Progress) { sent = append(sent, ev{pr.Step, pr.Done}) },
		pub: func(step string, done int) { pub = append(pub, ev{step, done}) }}
	p.emit("launch", "a", progressLaunch)
	p.emit("boot", "b", bootWaitDone(5*time.Second, 20*time.Second))
	p.emit("boot", "c", 10) // lower than before
	p.emit("boot", "d", progressBooted)
	p.emit("tune", "e", progressTotal+3)
	p.emit("done", "f", progressTotal)
	if len(pub) != len(sent) || len(pub) != 6 {
		t.Fatalf("published %v, sent %v", pub, sent)
	}
	for k := range pub {
		if pub[k] != sent[k] {
			t.Errorf("#%d published %v, sent %v", k, pub[k], sent[k])
		}
		if k > 0 && pub[k].done <= pub[k-1].done {
			t.Errorf("#%d went back: %v", k, pub)
		}
		if k < len(pub)-1 && pub[k].done >= progressTotal {
			t.Errorf("#%d at the total before done: %v", k, pub)
		}
	}

	// no caller (the CLI's start): published all the same
	pub = nil
	q := &progressor{pub: func(step string, done int) { pub = append(pub, ev{step, done}) }}
	q.emit("launch", "a", progressLaunch)
	q.emit("boot", "b", progressLaunch)
	if len(pub) != 2 || pub[0].done != progressLaunch || pub[1].done != progressLaunch+1 {
		t.Errorf("published without a caller: %v", pub)
	}
}

// TestBootProgressFile: the bar a start published is read back with its round; status believes it only while a start
// holds the instance, and the execution bridge's task speaks for it while it runs.
func TestBootProgressFile(t *testing.T) {
	m := bootTestManager(t)
	if _, ok := m.readBootProgress(2); ok {
		t.Fatal("a missing bar was read")
	}
	if got := m.startBar(2, true); got != 0 {
		t.Fatalf("no bar: %d", got)
	}
	m.publishBootProgress(2, "r1", "boot", 345)
	got, ok := m.readBootProgress(2)
	if !ok || got != (bootProgressState{Round: "r1", Step: "boot", Done: 345}) {
		t.Fatalf("read %+v %v", got, ok)
	}
	if bar := m.startBar(2, true); bar != 345 {
		t.Errorf("held: %d, want 345", bar)
	}
	if bar := m.startBar(2, false); bar != 0 {
		t.Errorf("no start holds it (a killed start left it): %d, want 0", bar)
	}
	m.clearBootProgress(2)
	if _, ok := m.readBootProgress(2); ok {
		t.Error("cleared bar still read")
	}
	m.clearBootProgress(2) // nothing to clear: no error
}
