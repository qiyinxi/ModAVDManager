//go:build windows

// Copyright 2026 jinghero
// SPDX-License-Identifier: AGPL-3.0-or-later

package ui

import (
	"errors"
	"fmt"
	"time"

	"modavd/internal/win"
)

func changeManagerWindows(rootDir string, toggle bool) (bool, error) {
	return changeEdgeWindows(edgeProfileDir(rootDir), toggle)
}

func changeWailsWindows(pid uint32, toggle bool) (bool, error) {
	return changeChromiumWindows(func() ([]win.EdgeWindow, error) { return win.ProcessWindows(pid, wailsWindowClass) }, toggle)
}

func closeManagerWindows(rootDir string) error {
	windows, err := win.EdgeProfileWindows(edgeProfileDir(rootDir))
	if err != nil {
		return err
	}
	var failures []error
	for _, w := range windows {
		if err := w.Close(); err != nil {
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}

func closeWailsWindows(pid uint32) error {
	windows, err := win.ProcessWindows(pid, wailsWindowClass)
	if err != nil {
		return err
	}
	var failures []error
	for _, w := range windows {
		if err := w.Close(); err != nil {
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}

// changeEdgeWindows runs under server.toggleMu. Each action re-reads the actual profile windows: a launch PID or a
// cached HWND is not their owner. Wait briefly for the asynchronous changes so the next action sees the new state.
func changeEdgeWindows(profile string, toggle bool) (bool, error) {
	return changeChromiumWindows(func() ([]win.EdgeWindow, error) { return win.EdgeProfileWindows(profile) }, toggle)
}

func changeChromiumWindows(find func() ([]win.EdgeWindow, error), toggle bool) (bool, error) {
	windows, err := find()
	if err != nil || len(windows) == 0 {
		return false, err
	}
	visible := true
	if toggle {
		for _, w := range windows {
			if w.Visible() {
				visible = false
				break
			}
		}
	}
	var failures []error
	for _, w := range windows {
		if err := w.SetVisible(visible); err != nil {
			failures = append(failures, err)
		}
	}
	deadline := time.Now().Add(time.Second)
	for {
		settled := true
		for _, w := range windows {
			if w.Visible() != visible || (visible && w.Minimized()) {
				settled = false
				break
			}
		}
		if settled {
			break
		}
		if time.Now().After(deadline) {
			failures = append(failures, fmt.Errorf("管理器窗口未在一秒内响应显示切换"))
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if visible {
		windows[0].Foreground()
	}
	return true, errors.Join(failures...)
}
