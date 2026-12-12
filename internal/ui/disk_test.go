//go:build windows

package ui

import (
	"net/http"
	"slices"
	"strconv"
	"testing"

	"modavd/internal/emu"
	"modavd/internal/errs"
)

// diskJob runs POST /api/instances/{i}/{kind} to the end and returns the finished job with its result decoded into out.
func diskJob(t *testing.T, h *harness, i int, kind string, out any) jobView {
	t.Helper()
	var j jobView
	expect(t, h.do("POST", "/api/instances/"+strconv.Itoa(i)+"/"+kind, `{}`), http.StatusAccepted, &j)
	if j.Kind != kind || j.Index != i || j.State != stateRunning {
		t.Fatalf("%s job %+v", kind, j)
	}
	h.waitJob(j.ID, func(v jobView) bool { return v.State != stateRunning })
	done := struct {
		jobView
		Result any `json:"result"`
	}{Result: out}
	expect(t, h.do("GET", "/api/jobs/"+j.ID, nil), http.StatusOK, &done)
	return done.jobView
}

func TestDiskCompactJob(t *testing.T) {
	h := newHarness(t, nil)
	var compact emu.DiskCompactResult
	v := diskJob(t, h, 3, kindDiskCompact, &compact)
	if v.State != stateDone || compact.FreedBytes != 2<<30 || compact.BeforeOnDiskBytes != 12<<30 || compact.AfterOnDiskBytes != 10<<30 {
		t.Fatalf("compact job %+v (%+v)", v, compact)
	}
	if v.Progress == nil || v.Progress.Message != "实例 3 已整理磁盘，释放 2.0 GB" {
		t.Fatalf("compact progress %+v", v.Progress)
	}

	h.f.mu.Lock()
	calls := slices.Clone(h.f.disk)
	h.f.mu.Unlock()
	if !slices.Equal(calls, []string{"compact 3"}) {
		t.Fatalf("backend calls %v", calls)
	}
}

// emu refuses a compact of an instance that runs; the job fails with its error.
func TestDiskCompactJobError(t *testing.T) {
	h := newHarness(t, nil)
	h.f.diskErr = errs.New(errs.Busy, "实例没有关机").WithAdvice("先关机")

	v := diskJob(t, h, 3, kindDiskCompact, nil)
	if v.State != stateFailed || v.Error == nil || v.Error.Code != errs.Busy || v.Error.Message != "实例没有关机" ||
		v.Error.Advice != "先关机" {
		t.Fatalf("failed compact job %+v (error %+v)", v, v.Error)
	}
}

func TestDiskCompactBusy(t *testing.T) {
	h := newHarness(t, nil)
	gate := make(chan struct{})
	h.f.diskGate = gate

	var j jobView
	expect(t, h.do("POST", "/api/instances/3/disk-compact", `{}`), http.StatusAccepted, &j)
	expectError(t, h.do("POST", "/api/instances/3/disk-compact", `{}`), http.StatusConflict, errs.Busy)
	expectError(t, h.do("POST", "/api/instances/3/start", `{}`), http.StatusConflict, errs.Busy)
	expectError(t, h.do("DELETE", "/api/instances/3?confirm=1", nil), http.StatusConflict, errs.Busy)
	// another instance is not affected
	var other jobView
	expect(t, h.do("POST", "/api/instances/4/disk-compact", `{}`), http.StatusAccepted, &other)
	close(gate)
	h.waitJob(j.ID, stateIs(stateDone))
	h.waitJob(other.ID, stateIs(stateDone))
}

func TestDiskBadRequests(t *testing.T) {
	h := newHarness(t, nil)
	expectError(t, h.do("POST", "/api/instances/3/disk-compact", `{"force":true}`), 400, errs.Usage)
	expectError(t, h.do("POST", "/api/instances/5/disk-compact", `{}`), 400, errs.InvalidArgument)
	h.f.mu.Lock()
	n := len(h.f.disk)
	h.f.mu.Unlock()
	if n != 0 {
		t.Fatalf("refused requests still called the backend %d times", n)
	}
}

func TestHumanBytes(t *testing.T) {
	cases := map[int64]string{0: "0 B", 1023: "1023 B", 2048: "2 KB", 5 << 20: "5 MB", 3 << 30: "3.0 GB", 3<<30 + 512<<20: "3.5 GB"}
	for in, want := range cases {
		if got := humanBytes(in); got != want {
			t.Errorf("humanBytes(%d) = %q, want %q", in, got, want)
		}
	}
}
