// Copyright 2026 jinghero. SPDX-License-Identifier: AGPL-3.0-or-later
package ui

import (
	"bufio"
	"context"
	"regexp"
	"strings"
	"time"

	"modavd/internal/adb"
	"modavd/internal/avd"
)

type displayRotation uint8

const (
	rotation0 displayRotation = iota
	rotation90
	rotation180
	rotation270
)

// A shared frame is the emulator's canvas as is; the guest's current display rotation says how to turn it upright.
// A watcher (one adb shell per instance: a dumpsys snapshot, then logcat events) follows the rotation. Until it knows
// one, a thumbnail is turned by the instance's setting (fallbackShotRotation), as before ModAVD/ModAVD#391, and is never
// held back or sent to adb for it: once the watcher knows the rotation, the frames turned by the setting are dropped.
const (
	// shotRotationStart: how long a new watcher may take for its first rotation (adb connection plus dumpsys input,
	// slow while a game keeps the guest busy) before it is given up; nothing waits for it meanwhile.
	shotRotationStart = 5 * time.Second
	shotRotationIdle  = 12 * time.Second
	// shotRotationRetry: no new watcher this long after one ended without a rotation (adb not up yet, an image whose
	// dumpsys says something else); thumbnails keep the instance's setting meanwhile.
	shotRotationRetry = 15 * time.Second
)

type shotRotation struct {
	ctx      context.Context
	cancel   context.CancelFunc
	expiry   *time.Timer
	lastUsed time.Time
	angle    displayRotation
	known    bool
}

type shotRotationSample struct {
	angle    displayRotation
	revision uint64
}

func (s *server) currentShotRotation(e *shotEntry) (shotRotationSample, bool) {
	s.shots.mu.Lock()
	defer s.shots.mu.Unlock()
	r := e.rotation
	if r == nil || !r.known || r.ctx.Err() != nil {
		return shotRotationSample{}, false
	}
	r.lastUsed = time.Now()
	return shotRotationSample{angle: r.angle, revision: e.rotationRevision}, true
}

// shotRotationFor is the guest's display rotation when the watcher knows it. Otherwise it starts the watcher (outside
// the hold-back after a failed one) and returns at once: the caller turns the frame by the instance's setting.
func (s *server) shotRotationFor(i int, e *shotEntry) (shotRotationSample, bool) {
	if s.readDisplayRotation == nil {
		return shotRotationSample{}, false
	}
	s.shots.mu.Lock()
	defer s.shots.mu.Unlock()
	now := time.Now()
	if s.shots.by[i] != e || s.ctx.Err() != nil {
		return shotRotationSample{}, false
	}
	r := e.rotation
	if r == nil {
		if now.Before(e.rotationRetry) {
			return shotRotationSample{}, false
		}
		watchCtx, cancel := context.WithCancel(s.ctx)
		r = &shotRotation{ctx: watchCtx, cancel: cancel, lastUsed: now}
		e.rotation = r
		r.expiry = time.AfterFunc(shotRotationStart, func() { s.expireShotRotation(i, e, r) })
		go s.runShotRotation(i, e, r)
	}
	r.lastUsed = now
	if !r.known || r.ctx.Err() != nil {
		return shotRotationSample{}, false
	}
	return shotRotationSample{angle: r.angle, revision: e.rotationRevision}, true
}

// fallbackShotRotation turns a frame by the instance's setting while the guest's rotation is unknown: the rotation the
// manager sets at boot (emu's userRotationFor): a portrait instance on the wide canvas is ROTATION_270, a landscape one
// on an old tall canvas ROTATION_90, anything else as is.
func (s *server) fallbackShotRotation(i int, frame sharedFrame) displayRotation {
	in, err := avd.Get(s.root, i)
	if err != nil {
		return rotation0
	}
	switch o := in.Orientation(); {
	case o == avd.OrientationPortrait && frame.width > frame.height:
		return rotation270
	case o == avd.OrientationLandscape && frame.height > frame.width:
		return rotation90
	}
	return rotation0
}

func (s *server) expireShotRotation(i int, e *shotEntry, r *shotRotation) {
	s.shots.mu.Lock()
	defer s.shots.mu.Unlock()
	if s.shots.by[i] != e || e.rotation != r || r.ctx.Err() != nil {
		return
	}
	if remaining := time.Until(r.lastUsed.Add(shotRotationIdle)); r.known && remaining > 0 {
		r.expiry.Reset(remaining)
		return
	}
	r.cancel()
}

func (s *server) runShotRotation(i int, e *shotEntry, r *shotRotation) {
	defer func() {
		s.shots.mu.Lock()
		defer s.shots.mu.Unlock()
		r.expiry.Stop()
		r.cancel()
		if s.shots.by[i] != e || e.rotation != r {
			return
		}
		e.rotation = nil
		if !r.known {
			e.rotationRetry = time.Now().Add(shotRotationRetry)
		}
		if r.known {
			e.invalidateShotRotation()
		}
	}()

	s.readDisplayRotation(r.ctx, s.root.AdbServerPort(), s.mgr.Serial(i), func(angle displayRotation) {
		s.shots.mu.Lock()
		defer s.shots.mu.Unlock()
		if s.shots.by[i] != e || e.rotation != r || r.ctx.Err() != nil {
			return
		}
		// the first rotation too: frames until now were turned by the instance's setting
		if !r.known || r.angle != angle {
			e.invalidateShotRotation()
		}
		r.angle, r.known = angle, true
	})
}

func (e *shotEntry) invalidateShotRotation() {
	e.rotationRevision++
	e.data = nil
}

// Read events beginning just before the snapshot so a switch during dumpsys is visible.
const shotRotationCommand = `since=$(date +%s.%N) || exit 1; ` +
	`dumpsys input | sed -n '/^[[:space:]]*Viewport INTERNAL: displayId=0,/p'; ` +
	`exec logcat -b system --uid=1000 -v raw -T "$since" ` +
	`-e '^Override config changes=.* for displayId=0$' WindowManager:I '*:S'`

var (
	shotRotationSnapshot = regexp.MustCompile(`^Viewport INTERNAL: displayId=0, .* orientation=([0-3]),`)
	shotRotationEvent    = regexp.MustCompile(`^Override config changes=.* mDisplayRotation=ROTATION_(0|90|180|270) .* for displayId=0$`)
)

func watchDisplayRotation(ctx context.Context, port int, serial string, publish func(displayRotation)) {
	shell, err := adb.OpenBinaryShell(ctx, port, serial, shotRotationCommand)
	if err != nil {
		return
	}
	defer shell.Close()
	lines := bufio.NewScanner(shell)
	for lines.Scan() {
		if angle, ok := parseShotRotation(lines.Text()); ok {
			publish(angle)
		}
	}
}

func parseShotRotation(line string) (displayRotation, bool) {
	line = strings.TrimSpace(line)
	if match := shotRotationSnapshot.FindStringSubmatch(line); match != nil {
		return displayRotation(match[1][0] - '0'), true
	}
	if match := shotRotationEvent.FindStringSubmatch(line); match != nil {
		switch match[1] {
		case "0":
			return rotation0, true
		case "90":
			return rotation90, true
		case "180":
			return rotation180, true
		case "270":
			return rotation270, true
		}
	}
	return rotation0, false
}
