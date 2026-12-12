//go:build windows

// Copyright 2026 jinghero
// SPDX-License-Identifier: AGPL-3.0-or-later

package ui

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"modavd/internal/logx"
	"modavd/internal/root"
	"modavd/internal/testutil"
	"modavd/internal/win"
)

// TestTrayManagerEdgeProbe is opt-in because it opens real Edge windows. Use an isolated LOCALAPPDATA and set
// MODAVD_INTERACTIVE_LOCK to the shared desktop-test lock path. No emulator or existing browser profile is used.
func TestTrayManagerEdgeProbe(t *testing.T) {
	if os.Getenv("MODAVD_TRAY_EDGE_PROBE") != "1" {
		t.Skip("MODAVD_TRAY_EDGE_PROBE=1 opens real Edge windows")
	}
	lockPath := os.Getenv("MODAVD_INTERACTIVE_LOCK")
	if lockPath == "" {
		t.Fatal("MODAVD_INTERACTIVE_LOCK is required")
	}
	lockName, err := syscall.UTF16PtrFromString(lockPath)
	if err != nil {
		t.Fatal(err)
	}
	var lock syscall.Handle
	deadline := time.Now().Add(3 * time.Minute)
	for {
		lock, err = syscall.CreateFile(lockName, syscall.GENERIC_READ|syscall.GENERIC_WRITE, 0, nil, syscall.OPEN_ALWAYS, 0, 0)
		if err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("interactive lock: %v", err)
		}
		time.Sleep(200 * time.Millisecond)
	}
	defer syscall.CloseHandle(lock)
	t.Log("exclusive interactive lock acquired")
	if FindEdge() == "" {
		t.Fatal("Edge is required for this probe")
	}
	t.Setenv("LOCALAPPDATA", testutil.TempDir(t))
	f := newFake()
	newManager := func(f *fake) *server {
		t.Helper()
		r, err := root.New(testutil.TempDir(t))
		if err != nil {
			t.Fatal(err)
		}
		s, err := newServer(Options{Root: r, newBackend: func(l *logx.Logger) backend { return fakeBackend{f, l} }})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(s.cancel)
		t.Cleanup(s.jobCancel)
		return s
	}
	s, other := newManager(f), newManager(newFake())
	profile, foreign := edgeProfileDir(s.root.Dir), edgeProfileDir(other.root.Dir)
	user32 := syscall.NewLazyDLL("user32.dll")
	post := user32.NewProc("PostMessageW")
	foreground := user32.NewProc("GetForegroundWindow")
	getWindows := func(profile string) []win.EdgeWindow {
		t.Helper()
		w, e := win.EdgeProfileWindows(profile)
		if e != nil {
			t.Fatal(e)
		}
		return w
	}
	wait := func(what string, condition func() bool) {
		t.Helper()
		end := time.Now().Add(15 * time.Second)
		for !condition() {
			if time.Now().After(end) {
				t.Fatalf("timed out waiting for %s", what)
			}
			time.Sleep(50 * time.Millisecond)
		}
	}
	// Restore before closing, and only ever touch the two profiles created by this test.
	defer func() {
		for _, p := range []string{profile, foreign} {
			ws, e := win.EdgeProfileWindows(p)
			if e != nil {
				t.Error(e)
				continue
			}
			for _, w := range ws {
				_ = w.SetVisible(true)
				post.Call(w.HWND(), 0x0010, 0, 0)
			} // WM_CLOSE
			// Keep the interactive lock until the test windows have actually gone, not just until WM_CLOSE was posted.
			until := time.Now().Add(5 * time.Second)
			for {
				left, e := win.EdgeProfileWindows(p)
				if e != nil {
					t.Error(e)
					break
				}
				if len(left) == 0 {
					break
				}
				if time.Now().After(until) {
					t.Errorf("test profile still has %d windows during cleanup", len(left))
					break
				}
				time.Sleep(50 * time.Millisecond)
			}
		}
	}()
	var pages atomic.Int32
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		pages.Add(1)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, "<!doctype html><title>ModAVD tray probe</title><input value='page state retained'>")
	})
	srv, otherSrv := httptest.NewServer(handler), httptest.NewServer(handler)
	defer srv.Close()
	defer otherSrv.Close()
	s.base, other.base = srv.URL+"/", otherSrv.URL+"/"
	var events trayEvents
	s.startTray(func(tip string, ev trayEvents) (trayHost, error) { events = ev; return realNewTray(tip, ev) })
	if s.tray == nil {
		t.Fatal("real tray did not start")
	}
	defer s.stopTray()
	tray := s.tray.(winTray)
	var launches atomic.Int32
	launch := s.launch
	s.launch = func(url string) (*Window, error) { launches.Add(1); return launch(url) }
	first, err := launch(s.base + "?one")
	if err != nil || !first.Edge {
		t.Fatalf("first launch: %v", err)
	}
	wait("first Edge window", func() bool { return len(getWindows(profile)) == 1 })
	second, err := LaunchWindow(s.root.Dir, s.base+"?two")
	if err != nil || !second.Edge {
		t.Fatalf("second launch: %v", err)
	}
	wait("two Edge windows", func() bool { return len(getWindows(profile)) == 2 })
	select {
	case <-second.Done:
		t.Log("second launch exited after handing window to existing profile process")
	case <-time.After(5 * time.Second):
		t.Fatal("second launch did not exercise process handoff")
	}
	otherWindow, err := other.launch(other.base + "?other")
	if err != nil || !otherWindow.Edge {
		t.Fatalf("second root launch: %v", err)
	}
	wait("second root's Edge window", func() bool { return len(getWindows(foreign)) == 1 })
	handles := func(ws []win.EdgeWindow) []uintptr {
		out := []uintptr{}
		for _, w := range ws {
			out = append(out, w.HWND())
		}
		slices.Sort(out)
		return out
	}
	owned := handles(getWindows(profile))
	// Posted messages are not real input. Windows may leave focus with another app even when visibility changed.
	// Set MODAVD_TRAY_REQUIRE_FOREGROUND=1 for a controlled interactive acceptance run.
	checkForeground := func() {
		t.Helper()
		until := time.Now().Add(time.Second)
		var h uintptr
		for {
			h, _, _ = foreground.Call()
			if slices.Contains(owned, h) {
				t.Logf("foreground observed on owned HWND %d", h)
				return
			}
			if time.Now().After(until) {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		if os.Getenv("MODAVD_TRAY_REQUIRE_FOREGROUND") == "1" {
			t.Fatalf("foreground not observed; current HWND %d", h)
		}
		t.Logf("foreground not observed after posted messages; current HWND %d; visibility assertions remain required", h)
	}
	unrelated := handles(getWindows(foreign))
	t.Logf("root A HWNDs %v; root B HWNDs %v", owned, unrelated)
	checkOther := func(visible bool) {
		t.Helper()
		ws := getWindows(foreign)
		if !slices.Equal(handles(ws), unrelated) || ws[0].Visible() != visible {
			t.Fatalf("root B window changed; expected visible=%v", visible)
		}
	}
	wait("all pages loaded", func() bool { return pages.Load() >= 3 })
	loads := pages.Load()
	double := func() {
		for _, msg := range []uintptr{0x0202, 0x0203, 0x0202} {
			post.Call(tray.HWND(), 0x8001, 1, msg)
		}
	}
	check := func(visible bool) bool {
		ws := getWindows(profile)
		if len(ws) != 2 {
			return false
		}
		for _, w := range ws {
			if w.Visible() != visible {
				return false
			}
		}
		return true
	}
	for round := 1; round <= 3; round++ {
		double()
		wait("both manager windows hidden", func() bool { return check(false) })
		checkOther(true)
		if round == 2 {
			events.open()
		} else {
			double()
		}
		wait("both manager windows restored", func() bool { return check(true) })
		if !slices.Equal(handles(getWindows(profile)), owned) {
			t.Fatal("toggle replaced manager HWNDs")
		}
		checkOther(true)
		checkForeground()
		t.Logf("round %d: hidden/restored both root A windows; root B unchanged", round)
	}
	// IsWindowVisible is true even while minimized. Wait for SW_RESTORE itself before foreground activation.
	minimized := getWindows(profile)[0]
	user32.NewProc("ShowWindowAsync").Call(minimized.HWND(), 6) // SW_MINIMIZE
	wait("minimized manager window", minimized.Minimized)
	events.open()
	wait("minimized window restored", func() bool { return minimized.Visible() && !minimized.Minimized() })
	checkForeground()
	t.Log("right-click open restored minimized window")
	user32.NewProc("ShowWindowAsync").Call(minimized.HWND(), 3) // SW_MAXIMIZE
	zoomed := func() bool { r, _, _ := user32.NewProc("IsZoomed").Call(minimized.HWND()); return r != 0 }
	wait("maximized manager window", zoomed)
	double()
	wait("maximized window hidden", func() bool { return check(false) })
	double()
	wait("maximized window restored", func() bool { return check(true) && zoomed() })
	t.Log("hide/show retained maximized placement")
	if launches.Load() != 0 {
		t.Fatal("restore opened an extra manager")
	}
	if pages.Load() != loads {
		t.Fatalf("toggle reloaded page: %d -> %d", loads, pages.Load())
	}
	f.mu.Lock()
	single := f.showHidden
	f.mu.Unlock()
	if single != 0 {
		t.Fatal("double click leaked instance restore")
	}
	// A single click really traverses the native timer to the server backend.
	post.Call(tray.HWND(), 0x8001, 1, 0x0202)
	wait("single-click instance restore", func() bool { f.mu.Lock(); defer f.mu.Unlock(); return f.showHidden == 1 })
	for i, reopen := range []func(){events.open, double} {
		for _, w := range getWindows(profile) {
			post.Call(w.HWND(), 0x0010, 0, 0)
		}
		wait("root A windows closed", func() bool { return len(getWindows(profile)) == 0 })
		reopen()
		wait("root A window reopened", func() bool { return launches.Load() == int32(i+1) && len(getWindows(profile)) == 1 })
		checkOther(true)
	}
	t.Log("tray menu and double click each reopened root A while root B stayed open")
	double()
	wait("new manager window hidden", func() bool { ws := getWindows(profile); return len(ws) == 1 && !ws[0].Visible() })
	other.onTrayDoubleClick()
	checkOther(false)
	events.exit()
	s.waitForExit(t.Context(), nil)
	s.stopTray()
	wait("exit closed manager window", func() bool { return len(getWindows(profile)) == 0 })
	checkOther(false)
	events.doubleClick()
	events.open()
	if launches.Load() != 2 || len(getWindows(profile)) != 0 {
		t.Fatal("late callback opened window after exit")
	}
	t.Logf("exit closed root A window; root B remained hidden; page requests before close %d", loads)
	// Record only process identities belonging to our profiles; no unrelated command line is logged.
	ps, _ := win.ListProcesses()
	for _, p := range ps {
		if strings.EqualFold(p.Name, "msedge.exe") {
			args, e := p.CommandLine()
			if e == nil {
				for _, a := range args {
					if a == "--user-data-dir="+profile {
						t.Logf("profile process PID %d created %d", p.PID, p.Created)
					}
				}
			}
		}
	}
}
