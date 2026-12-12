// Copyright 2026 jinghero

package ui

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"modavd/internal/avd"
	"modavd/internal/emu"
	"modavd/internal/errs"
	"modavd/internal/logx"
	"modavd/internal/win"
)

// Use the real lock files and HTTP handlers with no QEMU. Even a second
// boot that has moved past the bridge-restart step is still protected.
func TestStopBridgeRestart(t *testing.T) {
	h := newHarness(t, func(opt *Options) {
		r := opt.Root
		if _, err := r.EnsureMetadata(); err != nil {
			t.Fatal(err)
		}
		if _, err := avd.Create(r, 3, avd.CreateOptions{MemoryMB: 3072, CPU: 4, DataPartitionGB: 64, FPS: 60}); err != nil {
			t.Fatal(err)
		}
		opt.newBackend = func(log *logx.Logger) backend { return managerBackend{emu.New(r, log)} }
	})
	dir := h.s.root.AvdHome()
	for _, name := range []string{"bridge-task", "bridge-boot"} {
		lock, ok, err := win.TryLock(filepath.Join(dir, ".mas_3."+name+".lock"))
		if err != nil || !ok {
			t.Fatalf("%s: %v %v", name, ok, err)
		}
		t.Cleanup(lock.Unlock)
	}
	gate := make(chan struct{})
	start, err := h.s.startJob(kindStart, 3, func(ctx context.Context, _ *job, _ backend) (any, error) {
		select {
		case <-ctx.Done():
			return nil, canceledErr(ctx)
		case <-gate:
			return nil, nil
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, ".mas_3.bridge-boot.json")
	if err := os.WriteFile(path, []byte(`{"round":"one","step":"tune","restarting":true}`), 0600); err != nil {
		t.Fatal(err)
	}
	// The bridge owns the stop lock while shutting down the first boot.
	// The API must not queue behind that shutdown.
	own, ok, err := win.TryLock(filepath.Join(dir, ".mas_3.stop.lock"))
	if err != nil || !ok {
		t.Fatalf("stop lock: %v %v", ok, err)
	}
	t.Cleanup(own.Unlock)
	for _, body := range []string{`{}`, `{"force":true}`, `{"cancel_create":true}`} {
		e := expectError(t, h.do("POST", "/api/instances/3/stop", body), http.StatusConflict, errs.Busy)
		if e.Details[errs.Reason] != "starting" {
			t.Fatalf("details: %+v", e)
		}
	}
	own.Unlock()
	if got := h.s.listJobs(); len(got) != 1 || got[0].State != stateRunning {
		t.Fatalf("unexpected jobs %+v", got)
	}
	// Without progress metadata the authoritative check in Stop must still
	// precede cancellation, just as if restart won after the HTTP check.
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	var stop jobView
	expect(t, h.do("POST", "/api/instances/3/stop", `{"force":true}`), http.StatusAccepted, &stop)
	failed := h.waitJob(stop.ID, func(v jobView) bool { return v.State != stateRunning })
	if failed.State != stateFailed || failed.Error == nil || failed.Error.Code != errs.Busy || failed.Error.Details[errs.Reason] != "starting" {
		t.Fatalf("stop %+v", failed)
	}
	close(gate)
	h.waitJob(start.ID, stateIs(stateDone))
}
