//go:build windows

package ui

import (
	"bytes"
	"context"
	"errors"
	"io"
	"sync/atomic"
	"testing"
	"time"

	"modavd/internal/avd"
	"modavd/internal/emu"
	"modavd/internal/errs"
)

func TestScreenshotSharedMemory(t *testing.T) {
	h := newHarness(t, nil)
	h.f.put(3, emu.StatusOnline)
	frame := sharedFrame{pixels: []byte{12, 34, 56, 0}, width: 1, height: 1, stride: 4, number: 1}
	shm, err := frame.png(rotation0)
	if err != nil {
		t.Fatal(err)
	}

	var calls atomic.Int32
	var skipped atomic.Int32
	var serial, dir atomic.Value
	fail := atomic.Bool{}
	h.s.readDisplayRotation = func(ctx context.Context, _ int, _ string, _ func(displayRotation)) {
		<-ctx.Done()
	}
	h.s.frame = func(rootDir, ser string, _ uint32, reuse func(sharedFrame) bool) (sharedFrame, error) {
		calls.Add(1)
		dir.Store(rootDir)
		serial.Store(ser)
		if fail.Load() {
			return sharedFrame{}, errors.New("sharing is off")
		}
		metadata := frame
		metadata.pixels = nil
		if reuse != nil && reuse(metadata) {
			skipped.Add(1)
			return metadata, nil
		}
		return frame, nil
	}
	resp := h.do("GET", "/api/instances/3/screenshot", nil)
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	id := resp.Header.Get("X-Shot-Frame")
	if resp.StatusCode != 200 || id == "" || !bytes.Equal(body, shm) {
		t.Fatalf("shared memory capture: status %d, frame %q", resp.StatusCode, id)
	}
	if serial.Load() != "emulator-21030" || dir.Load() != h.s.root.Dir {
		t.Fatalf("asked for %v in %v", serial.Load(), dir.Load())
	}
	expect(t, h.do("GET", "/api/instances/3/screenshot?after="+id, nil), 204, nil)
	if skipped.Load() != 1 {
		t.Fatal("unchanged frame still copied its pixels")
	}

	// A failed read returns an error. A later request can read shared memory again immediately.
	fail.Store(true)
	expectError(t, h.do("GET", "/api/instances/3/screenshot?after="+id, nil), 500, errs.Internal)
	tried := calls.Load()
	fail.Store(false)
	expect(t, h.do("GET", "/api/instances/3/screenshot", nil), 200, nil)
	if calls.Load() <= tried {
		t.Fatal("shared memory was not retried")
	}
}

func TestScreenshotRawFrame(t *testing.T) {
	h := newHarness(t, nil)
	h.f.put(3, emu.StatusOnline)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	h.s.shots.mu.Lock()
	e := h.s.shots.entry(3)
	e.rotation = &shotRotation{ctx: ctx, cancel: cancel, known: true, angle: rotation90}
	h.s.shots.mu.Unlock()
	frame := sharedFrame{pixels: []byte{1, 2, 3, 0, 4, 5, 6, 0, 0, 0, 0, 0},
		width: 2, height: 1, stride: 12, number: 1}
	var copies atomic.Int32
	h.s.frame = func(_, _ string, format uint32, skip func(sharedFrame) bool) (sharedFrame, error) {
		if format != mxFmtRGBA {
			return sharedFrame{}, errors.New("expected the library's RGBA format")
		}
		if skip != nil && skip(frame) {
			metadata := frame
			metadata.pixels = nil
			return metadata, nil
		}
		copies.Add(1)
		return frame, nil
	}
	const path = "/api/instances/3/screenshot?format=rgba&after="
	first := h.do("GET", path, nil)
	body, err := io.ReadAll(first.Body)
	first.Body.Close()
	id := first.Header.Get("X-Shot-Frame")
	if err != nil || first.StatusCode != 200 || id == "" || !bytes.Equal(body, frame.pixels) {
		t.Fatalf("raw capture: status=%d id=%q body=%v err=%v", first.StatusCode, id, body, err)
	}
	for key, value := range map[string]string{
		"Content-Type": "application/octet-stream", "Content-Length": "12", "Cache-Control": "no-store",
		"X-Shot-Width": "2", "X-Shot-Height": "1", "X-Shot-Stride": "12", "X-Shot-Rotation": "90",
	} {
		if got := first.Header.Get(key); got != value {
			t.Errorf("%s = %q, want %q", key, got, value)
		}
	}
	expect(t, h.do("GET", path+id, nil), 204, nil)
	if copies.Load() != 1 {
		t.Fatalf("copied %d raw frames before rotation, want 1", copies.Load())
	}
	h.s.shots.mu.Lock()
	e.rotation.angle = rotation270
	e.invalidateShotRotation()
	h.s.shots.mu.Unlock()
	rotated := h.do("GET", path+id, nil)
	expect(t, rotated, 200, nil)
	if rotated.Header.Get("X-Shot-Rotation") != "270" || rotated.Header.Get("X-Shot-Frame") == id || copies.Load() != 2 {
		t.Fatal("rotation must return new raw pixels and rotation metadata even when the frame number stays the same")
	}
}

func TestScreenshotWithoutSharedFrameStartsNoRotationWatcher(t *testing.T) {
	h := newHarness(t, nil)
	h.f.put(3, emu.StatusOnline)
	var watchers atomic.Int32
	h.s.readDisplayRotation = func(context.Context, int, string, func(displayRotation)) { watchers.Add(1) }
	h.s.frame = func(string, string, uint32, func(sharedFrame) bool) (sharedFrame, error) {
		return sharedFrame{}, errors.New("sharing is off")
	}

	if _, src, err := h.s.screenshot(t.Context(), 3, false); errs.CodeOf(err) != errs.Internal {
		t.Fatalf("screenshot from %q: %v", src, err)
	}
	h.s.shots.mu.Lock()
	e := h.s.shots.entry(3)
	started := e.rotation != nil || !e.rotationRetry.IsZero()
	h.s.shots.mu.Unlock()
	if time.Sleep(50 * time.Millisecond); started || watchers.Load() != 0 {
		t.Fatalf("a rotation watcher started without a shared frame (%d calls)", watchers.Load())
	}
}

// TestShmFrameWithoutLibrary: a root without extras\modavd_extras.dll just answers an error.
func TestShmFrameWithoutLibrary(t *testing.T) {
	if _, err := shmFrame(t.TempDir(), "emulator-21030", mxFmtBGRA, nil); err == nil {
		t.Fatal("no error without the library")
	}
}

func TestScreenshotReusesFirstFrameAndRetriesAfterRotation(t *testing.T) {
	h := newHarness(t, nil)
	h.f.put(3, emu.StatusOnline)
	before := sharedFrame{pixels: []byte{1, 2, 3, 0, 4, 5, 6, 0}, width: 2, height: 1, stride: 8}
	after := sharedFrame{pixels: []byte{7, 8, 9, 0, 10, 11, 12, 0}, width: 2, height: 1, stride: 8}
	var publishAngle atomic.Value
	allow := make(chan struct{})
	h.s.readDisplayRotation = func(ctx context.Context, _ int, _ string, publish func(displayRotation)) {
		publishAngle.Store(publish)
		select {
		case <-allow:
		case <-ctx.Done():
			return
		}
		publish(rotation0)
		<-ctx.Done()
	}
	var readFrames atomic.Int32
	var rotateOnRead, rotated atomic.Bool
	h.s.frame = func(string, string, uint32, func(sharedFrame) bool) (sharedFrame, error) {
		readFrames.Add(1)
		if rotateOnRead.CompareAndSwap(true, false) {
			publishAngle.Load().(func(displayRotation))(rotation270)
			rotated.Store(true)
			return before, nil
		}
		if rotated.Load() {
			return after, nil
		}
		return before, nil
	}

	// the watcher has no rotation yet: the first frame does not wait for it
	first, src, err := h.s.screenshot(t.Context(), 3, false)
	if err != nil {
		t.Fatalf("initial screenshot from %q: %v", src, err)
	}
	reads := readFrames.Load()
	reused, src, err := h.s.screenshot(t.Context(), 3, false)
	if err != nil || !bytes.Equal(first, reused) || readFrames.Load() != reads {
		t.Fatalf("second request from %q, err=%v, read %d more raw frames", src, err, readFrames.Load()-reads)
	}

	close(allow)
	h.s.shots.mu.Lock()
	e := h.s.shots.entry(3)
	h.s.shots.mu.Unlock()
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		if got, ok := h.s.currentShotRotation(e); ok && got.angle == rotation0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the watcher never published its rotation")
		}
	}

	// the rotation changes while a frame is read: that frame is dropped and a fresh one is turned the new way
	h.s.shots.mu.Lock()
	e.at = time.Time{}
	h.s.shots.mu.Unlock()
	rotateOnRead.Store(true)
	got, src, err := h.s.screenshot(t.Context(), 3, false)
	want, encodeErr := after.png(rotation270)
	if err != nil || encodeErr != nil || !bytes.Equal(got, want) {
		t.Fatalf("expected a fresh rotated frame, got %q (screenshot error %v, encoding error %v)", src, err, encodeErr)
	}
}

// ModAVD/ModAVD#391: while the guest's rotation is unknown (the watcher gets nothing), a frame is still read from
// shared memory and turned by the instance's setting, as before the watcher: a portrait instance on the wide canvas
// clockwise, a landscape one as is. Nothing goes to adb screencap.
func TestScreenshotUnknownRotationUsesInstanceSetting(t *testing.T) {
	h := newHarness(t, nil)
	r := h.s.root
	for i, orientation := range map[int]string{3: avd.OrientationPortrait, 4: avd.OrientationLandscape} {
		if _, err := avd.Create(r, i, avd.CreateOptions{MemoryMB: 3072, CPU: 4, DataPartitionGB: 64, FPS: 60, Orientation: orientation}); err != nil {
			t.Fatal(err)
		}
		h.f.put(i, emu.StatusOnline)
	}
	var watchers atomic.Int32
	h.s.readDisplayRotation = func(ctx context.Context, _ int, _ string, _ func(displayRotation)) {
		watchers.Add(1)
		<-ctx.Done()
	}
	wide := sharedFrame{pixels: []byte{1, 2, 3, 0, 4, 5, 6, 0}, width: 2, height: 1, stride: 8}
	h.s.frame = func(string, string, uint32, func(sharedFrame) bool) (sharedFrame, error) { return wide, nil }

	for i, angle := range map[int]displayRotation{3: rotation270, 4: rotation0} {
		started := time.Now()
		got, src, err := h.s.screenshot(t.Context(), i, false)
		if err != nil {
			t.Fatalf("instance %d: %q, %v", i, src, err)
		}
		if waited := time.Since(started); waited > time.Second {
			t.Fatalf("instance %d: the frame waited %v for the rotation", i, waited)
		}
		want, err := wide.png(angle)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, want) {
			t.Errorf("instance %d: frame not turned by rotation %d", i, angle)
		}
	}
	for deadline := time.Now().Add(5 * time.Second); watchers.Load() < 2; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("%d rotation watchers started, want one per instance", watchers.Load())
		}
	}
}
