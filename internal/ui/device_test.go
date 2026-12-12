//go:build windows

package ui

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"modavd/internal/emu"
	"modavd/internal/errs"
	"modavd/internal/root"
	"modavd/internal/testutil"
)

// TestManagerBackendSerial: the real backend counts the serial of the screenshot from the root's port plan.
func TestManagerBackendSerial(t *testing.T) {
	dir := testutil.TempDir(t)
	meta := `{"portBase": 21000, "adbServerPort": 21099, "scriptAdbServerPort": 21098}`
	if err := os.WriteFile(filepath.Join(dir, root.MetadataFile), []byte(meta), 0o644); err != nil {
		t.Fatal(err)
	}
	r, err := root.New(dir)
	if err != nil {
		t.Fatal(err)
	}
	b := managerBackend{emu.New(r, nil)}
	if got := b.Serial(6); got != "emulator-21060" {
		t.Errorf("Serial(6) = %s", got)
	}
	if got := b.RootInfo().PortBase; got != 21000 {
		t.Errorf("RootInfo().PortBase = %d", got)
	}
}

func TestScreenshot(t *testing.T) {
	h := newHarness(t, nil)
	h.f.put(3, emu.StatusOnline)
	frame := sharedFrame{pixels: []byte{12, 34, 56, 0}, width: 1, height: 1, stride: 4}
	want, err := frame.png(rotation0)
	if err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	h.s.frame = func(_, serial string, _ uint32, _ func(sharedFrame) bool) (sharedFrame, error) {
		if serial != "emulator-21030" {
			return sharedFrame{}, errors.New("no frame for " + serial)
		}
		frame := frame
		frame.number = uint32(calls.Add(1))
		time.Sleep(150 * time.Millisecond)
		return frame, nil
	}

	// five viewers at once share one capture
	var wg sync.WaitGroup
	bodies := make([][]byte, 5)
	for k := range bodies {
		wg.Go(func() {
			resp := h.do("GET", "/api/instances/3/screenshot", nil)
			defer resp.Body.Close()
			if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "image/png" ||
				resp.Header.Get("Cache-Control") != "no-store" {
				t.Errorf("screenshot: %d %v", resp.StatusCode, resp.Header)
			}
			bodies[k], _ = io.ReadAll(resp.Body)
		})
	}
	wg.Wait()
	for _, b := range bodies {
		if !bytes.Equal(b, want) {
			t.Fatalf("screenshot body %q", b)
		}
	}
	if n := calls.Load(); n != 1 {
		t.Fatalf("%d captures for five concurrent requests", n)
	}
	// Cards reuse a recent capture. Live requests sample shared memory again immediately.
	resp := h.do("GET", "/api/instances/3/screenshot", nil)
	before := resp.Header.Get("X-Shot-Frame")
	expect(t, resp, 200, nil)
	resp = h.do("GET", "/api/instances/3/screenshot?after="+before, nil)
	if id := resp.Header.Get("X-Shot-Frame"); id == "" || id == before || calls.Load() != 2 {
		t.Fatalf("live screenshot: old ID=%q, new ID=%q, captures=%d", before, id, calls.Load())
	}
	expect(t, resp, 200, nil)
	expectError(t, h.do("GET", "/api/instances/4/screenshot", nil), http.StatusConflict, errs.Busy)
	expectError(t, h.do("GET", "/api/instances/8/screenshot", nil), http.StatusNotFound, errs.NotFound)
}

func setFrameSize(s *server, width, height int) {
	frame := sharedFrame{pixels: make([]byte, width*height*4), width: width, height: height, stride: width * 4}
	s.frame = func(string, string, uint32, func(sharedFrame) bool) (sharedFrame, error) { return frame, nil }
	s.readDisplayRotation = func(_ context.Context, _ int, _ string, publish func(displayRotation)) {
		publish(rotation0)
	}
}

func TestInputValidation(t *testing.T) {
	h := newHarness(t, nil)
	h.f.put(3, emu.StatusOnline)
	setFrameSize(h.s, 1280, 720)

	ok := map[string]string{
		`{"type":"tap","x":100,"y":200}`:      "input tap 100 200",
		`{"type":"tap","x":1279.6,"y":719.2}`: "input tap 1279 719",
		`{"type":"tap","x":0,"y":0}`:          "input tap 0 0",
		`{"type":"key","key":"back"}`:         "input keyevent KEYCODE_BACK",
		`{"type":"key","key":"home"}`:         "input keyevent KEYCODE_HOME",
		`{"type":"key","key":"recents"}`:      "input keyevent KEYCODE_APP_SWITCH",
	}
	for body, want := range ok {
		var out map[string]any
		expect(t, h.do("POST", "/api/instances/3/input", body), 200, &out)
		if len(out) != 0 {
			t.Errorf("%s answered %v", body, out)
		}
		h.f.mu.Lock()
		got := h.f.shells[len(h.f.shells)-1]
		h.f.mu.Unlock()
		if got != want {
			t.Errorf("%s ran %q, want %q", body, got, want)
		}
	}
	bad := map[string]string{
		`{"type":"tap","x":1280,"y":10}`:    errs.InvalidArgument,
		`{"type":"tap","x":10,"y":720}`:     errs.InvalidArgument,
		`{"type":"tap","x":-1,"y":10}`:      errs.InvalidArgument,
		`{"type":"tap","x":10}`:             errs.Usage,
		`{"type":"tap","x":"1","y":2}`:      errs.InvalidArgument,
		`{"type":"swipe","x":1,"y":2}`:      errs.InvalidArgument,
		`{"type":"key","key":"menu"}`:       errs.InvalidArgument,
		`{"type":"key"}`:                    errs.InvalidArgument,
		`{"type":"key","key":"back","z":1}`: errs.Usage,
		``:                                  errs.InvalidArgument,
	}
	h.f.mu.Lock()
	before := len(h.f.shells)
	h.f.mu.Unlock()
	for body, code := range bad {
		expectError(t, h.do("POST", "/api/instances/3/input", body), 400, code)
	}
	h.f.mu.Lock()
	after := len(h.f.shells)
	h.f.mu.Unlock()
	if after != before {
		t.Fatalf("invalid input reached the guest (%d commands)", after-before)
	}

	expectError(t, h.do("POST", "/api/instances/4/input", `{"type":"key","key":"back"}`), http.StatusConflict, errs.Busy)
	expectError(t, h.do("POST", "/api/instances/8/input", `{"type":"key","key":"back"}`), http.StatusNotFound, errs.NotFound)
	h.f.mu.Lock()
	h.f.shellCode = 1
	h.f.mu.Unlock()
	expectError(t, h.do("POST", "/api/instances/3/input", `{"type":"key","key":"back"}`), 500, errs.Internal)
}

func TestLogTail(t *testing.T) {
	h := newHarness(t, nil)
	logs := h.s.root.LogsDir()

	expectError(t, h.do("GET", "/api/instances/3/log", nil), 404, errs.NotFound) // no logs folder yet
	if err := os.MkdirAll(logs, 0o755); err != nil {
		t.Fatal(err)
	}
	write := func(name, text string, age time.Duration) {
		t.Helper()
		p := filepath.Join(logs, name)
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		ts := time.Now().Add(-age)
		if err := os.Chtimes(p, ts, ts); err != nil {
			t.Fatal(err)
		}
	}
	var b strings.Builder
	for k := 1; k <= 500; k++ {
		b.WriteString("line " + strconv.Itoa(k) + "\r\n")
	}
	write("mas_3-20261028-100000.log", "old log\n", time.Hour)
	write("mas_3-20261028-110000.log", b.String(), time.Minute)
	write("mas_30-20261028-120000.log", "not instance 3\n", 0) // no such instance, but a prefix trap
	write("mas_4-20261028-120000.log", "instance 4\n", 0)
	write("logcat-mas_3-20261028-110000.txt", "10-28 11:00:00 I tag: hello\n10-28 11:00:01 I tag: 世界\n", 0)

	get := func(query string) (int, string, http.Header) {
		resp := h.do("GET", "/api/instances/3/log"+query, nil)
		defer resp.Body.Close()
		data, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(data), resp.Header
	}
	status, text, hd := get("?kind=emulator&lines=3")
	if status != 200 || text != "line 498\r\nline 499\r\nline 500\r\n" {
		t.Fatalf("tail: %d %q", status, text)
	}
	if hd.Get("Content-Type") != "text/plain; charset=utf-8" {
		t.Errorf("Content-Type %q", hd.Get("Content-Type"))
	}
	if _, text, _ = get(""); strings.Count(text, "\n") != defaultLogLines || !strings.HasPrefix(text, "line 201\r\n") {
		t.Fatalf("default tail starts %q (%d lines)", text[:20], strings.Count(text, "\n"))
	}
	if _, text, _ = get("?lines=10000"); !strings.HasPrefix(text, "line 1\r\n") {
		t.Fatalf("whole file starts %q", text[:20])
	}
	if status, text, _ = get("?kind=logcat&lines=1"); status != 200 || text != "10-28 11:00:01 I tag: 世界\n" {
		t.Fatalf("logcat: %d %q", status, text)
	}
	for _, q := range []string{"?kind=kernel", "?lines=0", "?lines=x", "?lines=10001"} {
		expectError(t, h.do("GET", "/api/instances/3/log"+q, nil), 400, errs.InvalidArgument)
	}
	expectError(t, h.do("GET", "/api/instances/6/log", nil), 404, errs.NotFound)
	expectError(t, h.do("GET", "/api/instances/4/log?kind=logcat", nil), 404, errs.NotFound)
}

func TestTailLinesLimits(t *testing.T) {
	dir := testutil.TempDir(t)
	p := filepath.Join(dir, "big.log")
	var b bytes.Buffer
	// ~180-byte lines: 1 MB holds fewer than maxLogLines of them, so the byte cap is what cuts
	line := "0123456789 一行日志 " + strings.Repeat("abcdefghij", 15) + "\n"
	for b.Len() < 3<<20 {
		b.WriteString(line)
	}
	b.Write([]byte{0xff, 0xfe, 'x', '\n'}) // not UTF-8 (an ANSI code page line)
	if err := os.WriteFile(p, b.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	text, err := tailLines(p, maxLogLines, maxLogTail)
	if err != nil {
		t.Fatal(err)
	}
	if len(text) > maxLogTail+16 || len(text) < maxLogTail-len(line)-16 || !utf8.ValidString(text) ||
		!strings.HasPrefix(text, "0123456789 ") || !strings.HasSuffix(text, "\ufffd\ufffdx\n") {
		t.Fatalf("tail of a big file: %d bytes, starts %q, ends %q", len(text), text[:16], text[len(text)-8:])
	}
	// a file without a line end, and an empty one
	os.WriteFile(p, []byte("no newline"), 0o644)
	if text, _ := tailLines(p, 5, maxLogTail); text != "no newline" {
		t.Fatalf("%q", text)
	}
	os.WriteFile(p, nil, 0o644)
	if text, _ := tailLines(p, 5, maxLogTail); text != "" {
		t.Fatalf("%q", text)
	}
}

func TestOpenFolders(t *testing.T) {
	h := newHarness(t, nil)
	r := h.s.root
	expect(t, h.do("POST", "/api/open", `{"what":"root"}`), 200, nil)
	expect(t, h.do("POST", "/api/open", `{"what":"logs"}`), 200, nil)
	if st, err := os.Stat(r.LogsDir()); err != nil || !st.IsDir() {
		t.Fatalf("logs folder not created: %v", err)
	}
	expectError(t, h.do("POST", "/api/open", `{"what":"instance","index":3}`), 404, errs.NotFound)
	inst := filepath.Join(r.AvdHome(), "mas_3.avd")
	if err := os.MkdirAll(inst, 0o755); err != nil {
		t.Fatal(err)
	}
	expect(t, h.do("POST", "/api/open", `{"what":"instance","index":3}`), 200, nil)
	expectError(t, h.do("POST", "/api/open", `{"what":"instance"}`), 400, errs.Usage)
	expectError(t, h.do("POST", "/api/open", `{"what":"instance","index":5}`), 400, errs.InvalidArgument)
	expectError(t, h.do("POST", "/api/open", `{"what":"desktop"}`), 400, errs.InvalidArgument)
	// the project page: a fixed address, never one the page names
	expectError(t, h.do("POST", "/api/open", `{"what":"homepage","url":"https://example.invalid/"}`), 400, errs.Usage)
	expect(t, h.do("POST", "/api/open", `{"what":"homepage"}`), 200, nil)
	h.mu.Lock()
	defer h.mu.Unlock()
	want := []string{r.Dir, r.LogsDir(), inst, "https://github.com/ModAVD/ModAVD"}
	if strings.Join(h.opened, "|") != strings.Join(want, "|") {
		t.Fatalf("opened %v, want %v", h.opened, want)
	}
}

func TestOpenFolderHostErrors(t *testing.T) {
	for _, tc := range []struct {
		name   string
		err    error
		status int
		code   string
	}{
		{"ordinary", errors.New("test open failed"), http.StatusInternalServerError, errs.Internal},
		{"unsupported", errs.New(errs.Unsupported, "test open unsupported"), http.StatusUnprocessableEntity, errs.Unsupported},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, func(opt *Options) { opt.openPath = func(string) error { return tc.err } })
			expectError(t, h.do("POST", "/api/open", `{"what":"root"}`), tc.status, tc.code)
		})
	}
}

func multipartBody(t *testing.T, field, name, content string) ([]byte, string) {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	mw.WriteField("note", "ignored")
	fw, err := mw.CreateFormFile(field, name)
	if err != nil {
		t.Fatal(err)
	}
	io.WriteString(fw, content)
	mw.Close()
	return buf.Bytes(), mw.FormDataContentType()
}

func TestInstallUpload(t *testing.T) {
	tmp := testutil.TempDir(t)
	t.Setenv("TMP", tmp)
	t.Setenv("TEMP", tmp)
	h := newHarness(t, nil)
	h.f.put(3, emu.StatusOnline)

	body, ct := multipartBody(t, "apk", "游戏 1.2.apk", "PK\x03\x04 fake apk")
	var j jobView
	expect(t, h.do("POST", "/api/instances/3/install", body, withHeader("Content-Type", ct)), http.StatusAccepted, &j)
	if j.Kind != kindInstall || j.Index != 3 {
		t.Fatalf("install job %+v", j)
	}
	var done struct {
		jobView
		Result *emu.InstallResult `json:"result"`
	}
	h.waitJob(j.ID, stateIs(stateDone))
	expect(t, h.do("GET", "/api/jobs/"+j.ID, nil), 200, &done)
	if done.Result == nil || done.Result.APK != "游戏 1.2.apk" || done.Result.Package != "com.example" {
		t.Fatalf("install result %+v", done.Result)
	}
	h.f.mu.Lock()
	inst := h.f.installs[0]
	h.f.mu.Unlock()
	if inst.content != "PK\x03\x04 fake apk" || filepath.Base(inst.path) != "游戏 1.2.apk" ||
		!strings.HasPrefix(inst.path, filepath.Join(tmp, "modavd-ui")+`\`) {
		t.Fatalf("installed %+v", inst)
	}
	if _, err := os.Stat(filepath.Dir(inst.path)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("upload folder left behind: %v", err)
	}

	body, ct = multipartBody(t, "apk", "game.xapk", "x")
	expectError(t, h.do("POST", "/api/instances/3/install", body, withHeader("Content-Type", ct)), 400, errs.InvalidArgument)
	body, ct = multipartBody(t, "file", "game.apk", "x")
	expectError(t, h.do("POST", "/api/instances/3/install", body, withHeader("Content-Type", ct)), 400, errs.Usage)
	body, ct = multipartBody(t, "apk", "empty.apk", "")
	expectError(t, h.do("POST", "/api/instances/3/install", body, withHeader("Content-Type", ct)), 400, errs.InvalidArgument)
	expectError(t, h.do("POST", "/api/instances/3/install", `{"apk":"C:\\x.apk"}`), 400, errs.Usage)
	entries, _ := os.ReadDir(filepath.Join(tmp, "modavd-ui"))
	if len(entries) != 0 {
		t.Fatalf("refused uploads left %d entries", len(entries))
	}
}

func TestSafeFileName(t *testing.T) {
	cases := map[string]string{
		"game.apk":                 "game.apk",
		`..\..\evil.apk`:           "evil.apk",
		"a:b?.apk":                 "a_b_.apk",
		"":                         "upload.apk",
		"name.apk. ":               "name.apk",
		"游戏/v2/包.apk":              "包.apk",
		"tab\there.apk":            "tab_here.apk",
		`C:\Users\<user>\game.apk`: "game.apk",
	}
	for in, want := range cases {
		if got := safeFileName(in); got != want {
			t.Errorf("safeFileName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestCheckCached(t *testing.T) {
	h := newHarness(t, nil)
	var res emu.CheckResult
	expect(t, h.do("GET", "/api/check", nil), 200, &res)
	expect(t, h.do("GET", "/api/check", nil), 200, &res)
	if n := h.f.checks.Load(); n != 1 || !res.Ready {
		t.Fatalf("%d checks, result %+v", n, res)
	}
	expect(t, h.do("GET", "/api/check?refresh=1", nil), 200, &res)
	if n := h.f.checks.Load(); n != 2 {
		t.Fatalf("refresh=1 did not check again (%d)", n)
	}
}

// Next-boot settings must neither scale nor reject taps in the still-running guest.
func TestInputUsesLiveDisplayAfterPresetChange(t *testing.T) {
	for _, dimensions := range [][2]int{{1920, 1080}, {1280, 720}, {1080, 1920}, {720, 1280}} {
		t.Run(fmt.Sprint(dimensions), func(t *testing.T) {
			h := newHarness(t, nil)
			h.f.put(3, emu.StatusOnline)
			h.f.mu.Lock()
			in := h.f.instances[3]
			in.Config.Width, in.Config.Height = 720, 1280
			if dimensions[0] <= 1280 && dimensions[1] <= 1280 {
				in.Config.Width, in.Config.Height = 1920, 1080
			}
			h.f.instances[3] = in
			setFrameSize(h.s, dimensions[0], dimensions[1])
			h.f.mu.Unlock()
			x, y := dimensions[0]-1, dimensions[1]-1
			expect(t, h.do("POST", "/api/instances/3/input", fmt.Sprintf(`{"type":"tap","x":%d,"y":%d}`, x, y)), 200, nil)
			h.f.mu.Lock()
			got := h.f.shells[len(h.f.shells)-1]
			h.f.mu.Unlock()
			if want := fmt.Sprintf("input tap %d %d", x, y); got != want {
				t.Fatalf("%s, want %s", got, want)
			}
			expectError(t, h.do("POST", "/api/instances/3/input", fmt.Sprintf(`{"type":"tap","x":%d,"y":0}`, dimensions[0])), 400, errs.InvalidArgument)
		})
	}
}
