package ui

import (
	"bytes"
	"context"
	"fmt"
	"image/png"
	"math"
	"net/http"
	"strconv"
	"sync"
	"time"

	"modavd/internal/emu"
	"modavd/internal/errs"
)

const (
	// shotReuse: a capture this young is served again; several views of one instance (list thumbnail, detail) then
	// cost one screencap.
	shotReuse = 300 * time.Millisecond
	// statusMaxAge: how old a polled instance list may be to decide "not booted" without asking adb.
	statusMaxAge = 10 * time.Second
	inputTimeout = 10 * time.Second
)

// shotCache holds at most one capture in flight per instance and its last result.
type shotCache struct {
	mu sync.Mutex
	by map[int]*shotEntry
}

type shotEntry struct {
	data             []byte
	id               string
	at               time.Time
	flight           *shotCall
	failureLogged    time.Time
	rotation         *shotRotation
	rotationRetry    time.Time
	rotationRevision uint64
}

type shotCall struct {
	done chan struct{}
	data []byte
	id   string
	err  error
}

func (c *shotCache) entry(i int) *shotEntry {
	if c.by == nil {
		c.by = map[int]*shotEntry{}
	}
	e := c.by[i]
	if e == nil {
		e = &shotEntry{}
		c.by[i] = e
	}
	return e
}

func (c *shotCache) forget(i int) {
	c.mu.Lock()
	if e := c.by[i]; e != nil && e.rotation != nil {
		e.rotation.cancel()
	}
	delete(c.by, i)
	c.mu.Unlock()
}

func (s *server) handleScreenshot(w http.ResponseWriter, r *http.Request) {
	i, ok := pathIndex(w, r)
	if !ok {
		return
	}
	query := r.URL.Query()
	if query.Get("format") == "rgba" {
		s.handleRawScreenshot(w, r, i, query.Get("after"))
		return
	}
	data, id, err := s.screenshot(r.Context(), i, query.Has("after"))
	if err != nil {
		writeError(w, err)
		return
	}
	h := w.Header()
	h.Set("Cache-Control", "no-store")
	if id != "" && id == query.Get("after") {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	h.Set("Content-Type", "image/png")
	if id != "" {
		h.Set("X-Shot-Frame", id)
	}
	h.Set("Content-Length", strconv.Itoa(len(data)))
	w.WriteHeader(http.StatusOK)
	w.Write(data)
}

func (s *server) handleRawScreenshot(w http.ResponseWriter, r *http.Request, i int, after string) {
	if !sharedMemoryScreenshots {
		s.handleNoAPI(w, r)
		return
	}
	if in, ok := s.hub.cachedInstance(i, statusMaxAge); ok && !in.Running {
		writeError(w, notBooted(i))
		return
	}
	s.shots.mu.Lock()
	e := s.shots.entry(i)
	s.shots.mu.Unlock()
	ctx := r.Context()
	frame, rotation, id, err := s.readSharedFrame(i, e, mxFmtRGBA, func(id string) bool { return id == after })
	if ctx.Err() != nil {
		return
	}
	if err != nil {
		writeError(w, s.screenshotError(ctx, i, e, err))
		return
	}
	h := w.Header()
	h.Set("Cache-Control", "no-store")
	if id != "" && id == after {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	h.Set("Content-Type", "application/octet-stream")
	h.Set("Content-Length", strconv.Itoa(len(frame.pixels)))
	h.Set("X-Shot-Width", strconv.Itoa(frame.width))
	h.Set("X-Shot-Height", strconv.Itoa(frame.height))
	h.Set("X-Shot-Stride", strconv.Itoa(frame.stride))
	h.Set("X-Shot-Rotation", strconv.Itoa(int(rotation)*90))
	if id != "" {
		h.Set("X-Shot-Frame", id)
	}
	w.Write(frame.pixels)
}

// Thumbnails and input validation can reuse a recent PNG and share its capture in flight.
func (s *server) screenshot(ctx context.Context, i int, live bool) ([]byte, string, error) {
	s.shots.mu.Lock()
	e := s.shots.entry(i)
	if !live && e.data != nil && time.Since(e.at) < shotReuse {
		data, id := e.data, e.id
		s.shots.mu.Unlock()
		return data, id, nil
	}
	call := e.flight
	if call == nil {
		call = &shotCall{done: make(chan struct{})}
		e.flight = call
		go s.capture(i, e, call)
	}
	s.shots.mu.Unlock()
	select {
	case <-call.done:
		return call.data, call.id, call.err
	case <-ctx.Done():
		return nil, "", errs.Wrap(errs.Canceled, ctx.Err(), "已取消")
	}
}

func (s *server) capture(i int, e *shotEntry, call *shotCall) {
	s.shots.mu.Lock()
	revision := e.rotationRevision
	s.shots.mu.Unlock()
	data, id, err := s.captureOnce(i, e)
	s.shots.mu.Lock()
	e.flight = nil
	if err != nil {
		e.data = nil
	} else if revision == e.rotationRevision {
		e.data, e.id, e.at = data, id, time.Now()
		e.failureLogged = time.Time{}
	}
	s.shots.mu.Unlock()
	call.data, call.id, call.err = data, id, err
	close(call.done)
}

func notBooted(i int) error {
	// 409 per API.md; busy is the code of the 409 group that fits "not now" best
	return errs.Newf(errs.Busy, "实例 %d 没有开机", i).WithAdvice("开机后再看画面")
}

func (s *server) captureOnce(i int, e *shotEntry) ([]byte, string, error) {
	if in, ok := s.hub.cachedInstance(i, statusMaxAge); ok && !in.Running {
		return nil, "", notBooted(i)
	}
	data, id, err := s.capturePlatformFrame(i, e)
	if err != nil {
		return nil, "", s.screenshotError(s.ctx, i, e, err)
	}
	return data, id, nil
}

func (s *server) screenshotError(ctx context.Context, i int, e *shotEntry, err error) error {
	s.shots.mu.Lock()
	logFailure := time.Since(e.failureLogged) >= 30*time.Second
	if logFailure {
		e.failureLogged = time.Now()
	}
	s.shots.mu.Unlock()
	if logFailure {
		if sharedMemoryScreenshots {
			s.log.Warnf("实例 %d 共享内存截图失败: %v", i, err)
		} else {
			s.log.Warnf("实例 %d ADB 截图失败: %v", i, err)
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	in, statusErr := s.instanceNow(ctx, i)
	if statusErr != nil {
		return statusErr
	}
	if !in.Booted {
		return notBooted(i)
	}
	if !sharedMemoryScreenshots {
		return err
	}
	return errs.New(errs.Internal, "取不到画面").WithAdvice("到顶栏「组件」检查共享内存截图组件和设置")
}

func (s *server) captureSharedFrame(i int, e *shotEntry) ([]byte, string, error) {
	var cached []byte
	frame, angle, id, err := s.readSharedFrame(i, e, mxFmtBGRA, func(id string) bool {
		cached = s.cachedSharedFrame(e, id)
		return cached != nil
	})
	if err != nil {
		return nil, "", err
	}
	if cached != nil {
		return cached, id, nil
	}
	data, err := frame.png(angle)
	return data, id, err
}

// readSharedFrame shares the rotation watcher between raw frames and thumbnails. If a
// metadata-only read can no longer be reused, or rotation changed, read again with pixels.
func (s *server) readSharedFrame(i int, e *shotEntry, format uint32, reusable func(string) bool) (sharedFrame, displayRotation, string, error) {
	for attempt := 0; ; attempt++ {
		before, knownBefore := s.currentShotRotation(e)
		var skipPixels func(sharedFrame) bool
		if attempt == 0 {
			skipPixels = func(frame sharedFrame) bool {
				angle := before.angle
				if !knownBefore {
					angle = s.fallbackShotRotation(i, frame)
				}
				id := frame.id(angle)
				return id != "" && reusable(id)
			}
		}
		frame, err := s.frame(s.root.Dir, s.mgr.Serial(i), format, skipPixels)
		if err != nil {
			return frame, rotation0, "", err
		}
		rotation, known := s.shotRotationFor(i, e)
		if known && (!knownBefore || before != rotation) && attempt == 0 {
			continue
		}
		angle := rotation.angle
		if !known {
			angle = s.fallbackShotRotation(i, frame)
		}
		id := frame.id(angle)
		if reuse := reusable(id); !reuse && frame.pixels == nil && attempt == 0 {
			continue
		}
		return frame, angle, id, nil
	}
}

func (s *server) cachedSharedFrame(e *shotEntry, id string) []byte {
	s.shots.mu.Lock()
	defer s.shots.mu.Unlock()
	if id != "" && e.id == id {
		return e.data
	}
	return nil
}

// clip keeps the first n bytes of s on a rune boundary.
func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && s[n]&0xC0 == 0x80 {
		n--
	}
	return s[:n] + "…"
}

var keyCodes = map[string]string{
	"back":    "KEYCODE_BACK",
	"home":    "KEYCODE_HOME",
	"recents": "KEYCODE_APP_SWITCH",
}

// instanceNow is instance i from a recent poll, else from emu (one getprop).
func (s *server) instanceNow(ctx context.Context, i int) (emu.InstanceInfo, error) {
	if in, ok := s.hub.cachedInstance(i, statusMaxAge); ok {
		return in, nil
	}
	in, err := s.mgr.Info(ctx, i)
	if err != nil {
		return emu.InstanceInfo{}, err
	}
	return *in, nil
}

// handleInput is POST /api/instances/{i}/input: a tap in display pixels, or back / home / recents.
func (s *server) handleInput(w http.ResponseWriter, r *http.Request) {
	i, ok := pathIndex(w, r)
	if !ok {
		return
	}
	var body struct {
		Type string   `json:"type"`
		X    *float64 `json:"x"`
		Y    *float64 `json:"y"`
		Key  string   `json:"key"`
	}
	if !decode(w, r, &body) {
		return
	}
	var command string
	switch body.Type {
	case "tap":
		if body.X == nil || body.Y == nil {
			writeError(w, errs.New(errs.Usage, "点击要给 x 和 y"))
			return
		}
	case "key":
		code, ok := keyCodes[body.Key]
		if !ok {
			writeError(w, errs.Newf(errs.InvalidArgument, "key 只能是 back、home 或 recents（给的是 %q）", body.Key))
			return
		}
		command = "input keyevent " + code
	default:
		writeError(w, errs.Newf(errs.InvalidArgument, "type 只能是 tap 或 key（给的是 %q）", body.Type))
		return
	}

	release, err := s.beginInstanceAction(kindInput, i)
	if err != nil {
		writeError(w, err)
		return
	}
	defer release()
	in, err := s.instanceNow(r.Context(), i)
	if err != nil {
		writeError(w, err)
		return
	}
	if !in.Booted {
		writeError(w, notBooted(i))
		return
	}
	if body.Type == "tap" {
		// Config describes the next boot. A running guest may still use the previous
		// preset, so validate against the current screenshot dimensions.
		data, _, err := s.screenshot(r.Context(), i, false)
		if err != nil {
			writeError(w, err)
			return
		}
		display, err := png.DecodeConfig(bytes.NewReader(data))
		if err != nil {
			writeError(w, errs.New(errs.Internal, "截图的显示尺寸读不出"))
			return
		}
		wd, ht := display.Width, display.Height
		x, y := *body.X, *body.Y
		if math.IsNaN(x) || math.IsNaN(y) || x < 0 || y < 0 || x >= float64(wd) || y >= float64(ht) {
			writeError(w, errs.Newf(errs.InvalidArgument, "点击位置 (%g, %g) 不在 %d×%d 的画面里", x, y, wd, ht))
			return
		}
		command = fmt.Sprintf("input tap %d %d", int(x), int(y))
	}
	res, err := s.mgr.Shell(detached(r), i, command, inputTimeout)
	if err != nil {
		writeError(w, err)
		return
	}
	if res.ExitCode != 0 {
		writeError(w, errs.Newf(errs.Internal, "实例 %d 发送 %s 失败: %s", i, command, clip(res.Output, 300)))
		return
	}
	writeJSON(w, http.StatusOK, struct{}{})
}
