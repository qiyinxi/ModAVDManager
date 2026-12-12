// Copyright 2026 jinghero. SPDX-License-Identifier: AGPL-3.0-or-later
package ui

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"modavd/internal/emu"
	"modavd/internal/root"
)

func TestParseShotRotation(t *testing.T) {
	for _, tc := range []struct {
		line string
		want displayRotation
		ok   bool
	}{
		{"    Viewport INTERNAL: displayId=0, uniqueId=local:0, orientation=3, logicalFrame=[0,0,720,1280]", rotation270, true},
		{"    Viewport INTERNAL: displayId=0, uniqueId=local:0, orientation=0, logicalFrame=[0,0,1280,720]", rotation0, true},
		{"Override config changes=80 { winConfig={ mDisplayRotation=ROTATION_90 mRotation=ROTATION_90} } for displayId=0", rotation90, true},
		{"Override config changes=80 { winConfig={ mDisplayRotation=ROTATION_180 mRotation=ROTATION_180} } for displayId=0", rotation180, true},
		{"Override config changes=80 { winConfig={ mDisplayRotation=ROTATION_270 mRotation=ROTATION_270} } for displayId=0", rotation270, true},
		{"Override config changes=80 { winConfig={ mDisplayRotation=ROTATION_0 mRotation=ROTATION_0} } for displayId=0", rotation0, true},
		{"    Viewport INTERNAL: displayId=-1, uniqueId=local:0, orientation=0, logicalFrame=[0,0,1280,720]", rotation0, false},
		{"    Viewport EXTERNAL: displayId=0, uniqueId=local:0, orientation=0, logicalFrame=[0,0,1280,720]", rotation0, false},
		{"Override config changes=80 { winConfig={ mDisplayRotation=ROTATION_180 mRotation=ROTATION_180} } for displayId=6", rotation0, false},
		{"Override config changes=80 { winConfig={ mDisplayRotation=undefined mRotation=ROTATION_180} } for displayId=0", rotation0, false},
	} {
		if got, ok := parseShotRotation(tc.line); got != tc.want || ok != tc.ok {
			t.Errorf("parseShotRotation(%q) = (%v, %t), want (%v, %t)", tc.line, got, ok, tc.want, tc.ok)
		}
	}
}

func TestShotRotationSharesAndExpiresStream(t *testing.T) {
	r, err := root.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		s := &server{root: r, ctx: ctx, mgr: managerBackend{emu.New(r, nil)}}
		e := s.shots.entry(3)
		updates := make(chan displayRotation)
		disconnect := make(chan struct{})
		var calls int
		s.readDisplayRotation = func(ctx context.Context, port int, serial string, publish func(displayRotation)) {
			if port != r.AdbServerPort() || serial != r.Ports().Serial(3) {
				t.Errorf("display reader connects to %d/%s", port, serial)
			}
			calls++
			if calls > 1 {
				publish(rotation180)
				<-ctx.Done()
				return
			}
			publish(rotation270)
			for {
				select {
				case angle := <-updates:
					publish(angle)
				case <-disconnect:
					return
				case <-ctx.Done():
					return
				}
			}
		}
		check := func(want displayRotation) {
			t.Helper()
			s.shotRotationFor(3, e) // starts a watcher when there is none; never waits for it
			synctest.Wait()
			if got, ok := s.shotRotationFor(3, e); !ok || got.angle != want {
				t.Fatalf("shotRotationFor angle = (%v, %t), want %v", got.angle, ok, want)
			}
		}

		check(rotation270)
		updates <- rotation0
		synctest.Wait()
		check(rotation0)
		if calls != 1 {
			t.Fatalf("display readers during first stream: %d", calls)
		}

		close(disconnect)
		synctest.Wait()
		check(rotation180)
		time.Sleep(shotRotationIdle)
		synctest.Wait()
		check(rotation180)
		if calls != 3 {
			t.Fatalf("display readers after idle expiry: %d", calls)
		}
	})
}

// A watcher that never says a rotation does not hold the caller up, is given up after shotRotationStart, and no new
// one starts during the hold-back that follows.
func TestShotRotationNeverWaitsAndBacksOff(t *testing.T) {
	r, err := root.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		s := &server{root: r, ctx: ctx, mgr: managerBackend{emu.New(r, nil)}}
		e := s.shots.entry(3)
		var calls int
		s.readDisplayRotation = func(ctx context.Context, _ int, _ string, _ func(displayRotation)) {
			calls++
			<-ctx.Done()
		}
		started := time.Now()
		if got, ok := s.shotRotationFor(3, e); ok {
			t.Fatalf("shotRotationFor returned %v without a snapshot", got)
		}
		if elapsed := time.Since(started); elapsed != 0 {
			t.Fatalf("shotRotationFor waited %v", elapsed)
		}
		synctest.Wait()
		if calls != 1 {
			t.Fatalf("%d readers after the first call", calls)
		}
		time.Sleep(shotRotationStart)
		synctest.Wait()
		if _, ok := s.shotRotationFor(3, e); ok || calls != 1 {
			t.Fatalf("shotRotationFor restarted a reader during backoff: %d readers", calls)
		}
		time.Sleep(shotRotationRetry)
		s.shotRotationFor(3, e)
		synctest.Wait()
		if calls != 2 {
			t.Fatalf("%d readers after the backoff, want 2", calls)
		}
	})
}
