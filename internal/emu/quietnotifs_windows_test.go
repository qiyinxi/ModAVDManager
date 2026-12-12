//go:build windows

package emu

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"modavd/internal/adb"
	"modavd/internal/jsonord"
	"modavd/internal/logx"
	"modavd/internal/root"
)

func TestSystemNotificationsQuieted(t *testing.T) {
	for out, want := range map[string]bool{
		"cc: a=-2\ncc wait: rounds=2 seconds=1\npolicy: no data warning or limit\npart data: ok\nresult: ok\n": true,
		"result: ok\r\n": true,
		"cc failed: a=-1 (want -2)\nresult: failed\n": false,
		"result: ok\nsomething\n":                     false,
		"":                                            false,
	} {
		if got := systemNotificationsQuieted(out); got != want {
			t.Errorf("systemNotificationsQuieted(%q) = %v, want %v", out, got, want)
		}
	}
}

func TestQuietPartDone(t *testing.T) {
	out := "cc: a=-2\npart data: ok\r\npart other: failed\nresult: failed\n"
	for part, want := range map[string]bool{"data": true, "other": false} {
		if got := quietPartDone(out, part); got != want {
			t.Errorf("quietPartDone(%q) = %v, want %v", part, got, want)
		}
	}
	if quietPartDone("xpart data: ok\npart data: okay\n", "data") {
		t.Error("a line that only contains the words counts")
	}
}

func TestParseQuietWait(t *testing.T) {
	for out, want := range map[string]quietWait{
		"cc: a=-2\ncc wait: rounds=3 seconds=2\npolicy: no data warning or limit\nresult: ok\n": {3, 2, ""},
		"cc wait: rounds=1 seconds=0\r\nresult: ok\r\n":                                         {1, 0, ""},
		"cc wait: rounds=13 seconds=12 sim=ABSENT\ncc: sim=ABSENT (not LOADED within 12 s)\n":   {13, 12, "ABSENT"},
		"cc: a=-2\nresult: ok\n":        {},
		"cc wait: rounds=x seconds=1\n": {},
		"":                              {},
	} {
		if got := parseQuietWait(out); got != want {
			t.Errorf("parseQuietWait(%q) = %+v, want %+v", out, got, want)
		}
	}
}

// fakeQuietGuest answers the script with out / code and records the parts it was asked to do. A part that is in out
// as "part <name>: ok" is one it did.
type fakeQuietGuest struct {
	mu   sync.Mutex
	out  string
	code int
	runs [][]string
}

func okOut(parts ...string) string {
	var b strings.Builder
	for _, p := range parts {
		b.WriteString("part " + p + ": ok\n")
	}
	return b.String() + "result: ok\n"
}

func (f *fakeQuietGuest) run(_ context.Context, parts []string) adb.Result {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.runs = append(f.runs, slices.Clone(parts))
	return adb.Result{Code: f.code, Out: f.out}
}

func (f *fakeQuietGuest) calls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.runs)
}

func (f *fakeQuietGuest) lastParts() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.runs) == 0 {
		return ""
	}
	return strings.Join(f.runs[len(f.runs)-1], " ")
}

// newQuietTestManager is newSoundTestManager that also keeps the other log lines.
func newQuietTestManager(t *testing.T) (m *Manager, warnings, infos *[]string) {
	t.Helper()
	var mu sync.Mutex
	w, in := []string{}, []string{}
	m = New(managerTestRoot(t, 1), logx.New(func(level logx.Level, message string) {
		mu.Lock()
		defer mu.Unlock()
		if level == logx.Warn {
			w = append(w, message)
		} else {
			in = append(in, message)
		}
	}))
	setInitialized(t, m, 1, true)
	return m, &w, &in
}

func (m *Manager) dataAlertsDone(i int) bool {
	return jsonTruthy(m.Root.InstanceMeta(i).Get(dataAlertsQuietKey))
}

// metaFile is mas-avd.json as it is on disk.
func (m *Manager) metaFile(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(m.Root.Dir, root.MetadataFile))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// Once per instance: the first boot of a new instance runs the script's data part and writes the marker; the later
// boots do not push or run anything, write nothing to mas-avd.json and say nothing.
func TestQuietSystemNotificationsOncePerInstance(t *testing.T) {
	m, warnings, infos := newQuietTestManager(t)
	setInitialized(t, m, 1, false) // the first boot of a new instance
	ctx := context.Background()
	guest := &fakeQuietGuest{out: "cc wait: rounds=2 seconds=1\npart data: ok\nresult: ok\n"}
	m.quietSystemNotifications(ctx, 1, func(ctx context.Context, parts []string) adb.Result {
		if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) > quietNotificationsTimeout {
			t.Errorf("adb has no short deadline: %v", deadline)
		}
		return guest.run(ctx, parts)
	})
	if guest.calls() != 1 || guest.lastParts() != "data" || !m.dataAlertsDone(1) {
		t.Fatalf("first boot: runs %d (%q), data marker %v", guest.calls(), guest.lastParts(), m.dataAlertsDone(1))
	}
	if len(*infos) != 1 || (*infos)[0] != "实例 1 已关掉系统流量提醒和流量上限（应用通知照常；运营商配置第 2 轮读回，等了 1 秒）" || len(*warnings) != 0 {
		t.Errorf("first boot's log lines: %q %q", *infos, *warnings)
	}

	// later boots: nothing is run, nothing written, nothing said
	setInitialized(t, m, 1, true)
	before := m.metaFile(t)
	*infos = (*infos)[:0]
	for boot := 2; boot <= 4; boot++ {
		m.quietSystemNotifications(ctx, 1, guest.run)
		if guest.calls() != 1 {
			t.Fatalf("boot %d: the script ran again (%d runs)", boot, guest.calls())
		}
	}
	if m.metaFile(t) != before {
		t.Errorf("a boot with nothing to do changed mas-avd.json:\n%s\n--- was\n%s", m.metaFile(t), before)
	}
	if len(*infos) != 0 || len(*warnings) != 0 {
		t.Errorf("a boot with nothing to do said something: %q %q", *infos, *warnings)
	}
	if m.dataAlertsDone(0) || m.notificationSoundDone(1) {
		t.Errorf("other instance's marker %v, sound marker %v", m.dataAlertsDone(0), m.notificationSoundDone(1))
	}
}

// An instance that has its data marker (set up before, or a boot ago) is not asked for anything, new or not; one that
// has not is asked for the data part, whatever it did before.
func TestQuietSystemNotificationsAskedOnlyWithoutMarker(t *testing.T) {
	for name, c := range map[string]struct {
		initialized, data bool
		want              string
	}{
		"new instance, first boot":    {false, false, "data"},
		"new instance, data marker":   {false, true, ""},
		"older instance, no marker":   {true, false, "data"},
		"older instance, data marker": {true, true, ""},
	} {
		t.Run(name, func(t *testing.T) {
			m, _, _ := newQuietTestManager(t)
			setInitialized(t, m, 1, c.initialized)
			if c.data {
				if err := m.Root.EditInstanceMeta(1, func(meta *jsonord.Obj) error {
					meta.Set(dataAlertsQuietKey, jsonord.NewBool(true))
					return nil
				}); err != nil {
					t.Fatal(err)
				}
			}
			guest := &fakeQuietGuest{out: okOut("data")}
			m.quietSystemNotifications(context.Background(), 1, guest.run)
			wantCalls := 0
			if c.want != "" {
				wantCalls = 1
			}
			if guest.calls() != wantCalls || guest.lastParts() != c.want {
				t.Fatalf("runs %d (%q), want %q", guest.calls(), guest.lastParts(), c.want)
			}
			if !m.dataAlertsDone(1) {
				t.Error("no data marker")
			}
		})
	}
}

// A failed run (a check that did not read back, a non-zero exit, a push that failed, a cancelled start) leaves no
// data marker, so the next boot tries again; a cancelled one writes nothing at all.
func TestQuietSystemNotificationsRetries(t *testing.T) {
	for name, c := range map[string]struct {
		out    string
		code   int
		cancel bool
		warn   string
	}{
		"policy stuck": {out: "cc: x=-2\npolicy failed: warningBytes=2147483648 limitBytes=-1\npart data: failed\nresult: failed\n", code: 1, warn: "policy failed"},
		"exit 0 no ok": {out: "cc: x=-2\n", warn: "cc: x=-2"},
		"push failed":  {out: "推送 modavd-quietnotifs.sh 失败", code: -1, warn: "modavd-quietnotifs.sh"},
		"no output":    {code: 255, warn: "退出码 255"},
		"canceled":     {out: okOut("data"), cancel: true, warn: context.Canceled.Error()},
	} {
		t.Run(name, func(t *testing.T) {
			m, warnings, infos := newQuietTestManager(t)
			before := m.metaFile(t)
			guest := &fakeQuietGuest{out: c.out, code: c.code}
			runCtx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if c.cancel {
				cancel()
			}
			m.quietSystemNotifications(runCtx, 1, guest.run)
			if m.dataAlertsDone(1) {
				t.Fatal("data marker set after a failure")
			}
			if len(*warnings) != 1 || !strings.Contains((*warnings)[0], c.warn) || !strings.Contains((*warnings)[0], "没关掉系统流量提醒和流量上限") {
				t.Fatalf("warnings %q, want one with %q", *warnings, c.warn)
			}
			if len(*infos) != 0 {
				t.Errorf("a failed run said it was done: %q", *infos)
			}
			if c.cancel && m.metaFile(t) != before {
				t.Fatalf("a cancelled run wrote something:\n%s", m.metaFile(t))
			}
			before2 := guest.calls()
			guest.out, guest.code = okOut("data"), 0
			m.quietSystemNotifications(context.Background(), 1, guest.run)
			if !m.dataAlertsDone(1) || guest.calls() != before2+1 || guest.lastParts() != "data" {
				t.Fatalf("the next boot did not do it: done %v, runs %d (%q)", m.dataAlertsDone(1), guest.calls(), guest.lastParts())
			}
		})
	}
}

func TestQuietSystemNotificationsDeadline(t *testing.T) {
	m, warnings := newSoundTestManager(t)
	started := make(chan struct{})
	release := make(chan struct{})
	defer close(release)
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		m.quietSystemNotifications(ctx, 1, func(context.Context, []string) adb.Result {
			close(started)
			<-release // adb cleanup still waiting on its pipes when the deadline expires
			return adb.Result{Out: okOut("data")}
		})
	}()
	select {
	case <-started:
	case <-done:
		t.Fatal("returned before running the script")
	}
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("waited for adb past the deadline")
	}
	if m.dataAlertsDone(1) || len(*warnings) != 1 || !strings.Contains((*warnings)[0], context.DeadlineExceeded.Error()) {
		t.Fatalf("after timeout: data marker %v, warnings %q", m.dataAlertsDone(1), *warnings)
	}
}
