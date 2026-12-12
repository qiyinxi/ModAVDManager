package ui

import (
	"testing"
	"time"

	"modavd/internal/logx"
)

func TestRememberWindowKeepsTheCurrentChild(t *testing.T) {
	s := &server{}
	a := make(chan struct{})
	s.rememberWindow(&Window{Wails: true, PID: 11, Done: a})
	if got := s.managerWindowDone(); got != (<-chan struct{})(a) {
		t.Fatal("the child behind the window was not recorded")
	}
	b := make(chan struct{})
	s.rememberWindow(&Window{Wails: true, PID: 22, Done: b})
	close(a) // the child of a window that was closed before it was reopened from the tray
	time.Sleep(50 * time.Millisecond)
	s.windowMu.Lock()
	pid, done := s.windowPID, s.windowDone
	s.windowMu.Unlock()
	if pid != 22 || done != (<-chan struct{})(b) {
		t.Fatalf("the exited old child cleared the current one: pid %d", pid)
	}
	close(b)
	deadline := time.Now().Add(3 * time.Second)
	for {
		s.windowMu.Lock()
		pid = s.windowPID
		s.windowMu.Unlock()
		if pid == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the exited child was not forgotten")
		}
		time.Sleep(5 * time.Millisecond)
	}
	// An Edge window leaves nothing to wait for.
	s.rememberWindow(&Window{Edge: true})
	if s.managerWindowDone() != nil {
		t.Fatal("an Edge window was recorded as a Wails child")
	}
}

func TestExitWaitsForInFlightWindowLaunch(t *testing.T) {
	s := &server{}
	s.log = logx.Nop()
	done := make(chan struct{})
	launching, registered, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
	go func() {
		// A tray launch holds toggleMu while it confirms the child, then registers it.
		s.toggleMu.Lock()
		close(launching)
		<-release
		s.rememberWindow(&Window{Wails: true, PID: 7, Done: done})
		close(registered)
		s.toggleMu.Unlock()
	}()
	<-launching
	closed := make(chan struct{}, 1)
	s.closeWindow = func() error { closed <- struct{}{}; return nil }
	exited := make(chan struct{})
	go func() { s.closeManagerWindowForExit(); close(exited) }()
	select {
	case <-closed:
		t.Fatal("closed before the in-flight launch registered its child")
	case <-time.After(50 * time.Millisecond):
	}
	close(release)
	<-registered
	select {
	case <-closed:
	case <-time.After(2 * time.Second):
		t.Fatal("the registered window was not closed")
	}
	close(done)
	select {
	case <-exited:
	case <-time.After(2 * time.Second):
		t.Fatal("exit did not finish after the child exited")
	}
}
