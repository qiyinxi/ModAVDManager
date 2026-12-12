//go:build darwin && arm64

package ui

import (
	"time"

	"modavd/internal/host"
	"modavd/internal/logx"
)

type Window struct {
	// Edge is the historical name of the owned app-window flag; macOS uses Chrome.
	Edge    bool
	Wails   bool
	PID     uint32
	Started time.Time
	Done    <-chan struct{}
}

func LaunchWindow(_, url string) (*Window, error)                       { return launchChromeWindow(url, false) }
func LaunchWindowLogged(_, url string, _ *logx.Logger) (*Window, error) { return LaunchWindow("", url) }

func launchChromeWindow(url string, chrome bool) (*Window, error) {
	w, err := host.LaunchManagerWindow(url, chrome)
	if err != nil {
		return nil, err
	}
	return &Window{Edge: w.App, Started: w.Started, Done: w.Done}, nil
}

func AppDataDir() string { return host.ManagerDataDir() }

func removeOldEdgeProfiles(string, string, *logx.Logger) {}
func FindEdge() string                                   { return "" }
func shellOpen(target string) error                      { return host.OpenDesktop(target) }
