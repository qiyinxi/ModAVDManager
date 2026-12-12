//go:build windows

// Package uiwindow contains the Windows-only Wails window child process. It
// deliberately lives outside internal/ui so the Wails dependency is absent
// from the command-line binary and from non-Windows builds.
package uiwindow

import (
	_ "embed"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/events"

	"modavd/internal/host"
)

//go:embed modavd.ico
var icon []byte

const (
	// StartupFailureExitCode tells the manager to use its Edge fallback when
	// WebView2 cannot create the native window.
	StartupFailureExitCode = 73
	minWidth               = 900
	minHeight              = 560
)

// Run starts the one-window child. args are URL, root key, parent PID and the
// effective light/dark theme. The parent PID is watched by a kernel wait, so a
// crashed manager cannot leave a WebView2 process behind.
func Run(args []string) int {
	if len(args) != 4 {
		return StartupFailureExitCode
	}
	pageURL, rootKey, parentText, theme := args[0], args[1], args[2], args[3]
	parentPID, err := strconv.ParseUint(parentText, 10, 32)
	if err != nil || rootKey == "" || !validTheme(theme) {
		return StartupFailureExitCode
	}
	parsed, err := url.Parse(pageURL)
	if err != nil || parsed.Scheme != "http" || parsed.Hostname() != "127.0.0.1" || parsed.Port() == "" {
		return StartupFailureExitCode
	}

	var window *application.WebviewWindow
	var app *application.App
	app = application.New(application.Options{
		Name:                        "ModAVD",
		Icon:                        icon,
		DisableDefaultSignalHandler: true,
		Windows: application.WindowsOptions{
			WebviewUserDataPath: webviewDataDir(rootKey),
		},
		ErrorHandler: func(error) {},
		RawMessageHandler: func(_ application.Window, message string, origin *application.OriginInfo) {
			if window != nil {
				handleMessage(app, window, message, origin, parsed.Scheme+"://"+parsed.Host)
			}
		},
	})
	window = app.Window.NewWithOptions(application.WebviewWindowOptions{
		Name:             "ModAVDManager",
		Title:            "ModAVD",
		URL:              pageURL,
		Width:            1180,
		Height:           760,
		MinWidth:         minWidth,
		MinHeight:        minHeight,
		Frameless:        true,
		BackgroundColour: background(theme),
		Windows: application.WindowsWindow{
			Theme:                      windowTheme(theme),
			NonClientRegionSupport:     true,
			WebView2CompositionHosting: true,
		},
	})
	window.OnWindowEvent(events.Common.WindowMaximise, func(_ *application.WindowEvent) {
		window.ExecJS("window.dispatchEvent(new CustomEvent('modavd-window-maximized',{detail:{maximized:true}}))")
	})
	window.OnWindowEvent(events.Common.WindowUnMaximise, func(_ *application.WindowEvent) {
		window.ExecJS("window.dispatchEvent(new CustomEvent('modavd-window-maximized',{detail:{maximized:false}}))")
	})

	go waitForParent(uint32(parentPID), window)
	if err := app.Run(); err != nil {
		return StartupFailureExitCode
	}
	return 0
}

func validTheme(theme string) bool { return theme == "light" || theme == "dark" }

func background(theme string) application.RGBA {
	if theme == "dark" {
		return application.NewRGB(22, 17, 15)
	}
	return application.NewRGB(246, 241, 235)
}

func windowTheme(theme string) application.Theme {
	if theme == "dark" {
		return application.Dark
	}
	return application.Light
}

func webviewDataDir(rootKey string) string {
	base := os.Getenv("LOCALAPPDATA")
	if base == "" {
		base, _ = os.UserCacheDir()
	}
	if base == "" {
		base = os.TempDir()
	}
	return filepath.Join(base, "ModAVD", host.WebviewProfilePrefix+rootKey)
}

func waitForParent(pid uint32, window *application.WebviewWindow) {
	if pid == 0 {
		return
	}
	h, err := syscall.OpenProcess(syscall.SYNCHRONIZE, false, pid)
	if err != nil {
		window.Close()
		return
	}
	defer syscall.CloseHandle(h)
	if _, err := syscall.WaitForSingleObject(h, syscall.INFINITE); err == nil {
		window.Close()
	}
}

// handleMessage is kept separate so the source check is easy to test and to
// audit. Wails passes origin information for every raw postMessage call.
func handleMessage(app *application.App, window *application.WebviewWindow, message string, origin *application.OriginInfo, expected string) {
	// Wails v3.1.0 does not populate IsMainFrame on Windows. Matching both
	// source URLs is the equivalent check for this page, which has no frames.
	if origin == nil || !sameOrigin(origin.Origin, expected) || !sameOrigin(origin.TopOrigin, expected) {
		return
	}
	switch {
	case message == "modavd:window:minimize":
		window.Minimise()
	case message == "modavd:window:maximize":
		if window.IsMaximised() {
			window.Restore()
		} else {
			window.Maximise()
		}
	case message == "modavd:window:close":
		window.Close()
	case message == "modavd:window:state":
		// The page may load after a maximise (or not at all before one): it asks for the
		// state instead of relying on having heard the event.
		window.ExecJS(fmt.Sprintf("window.dispatchEvent(new CustomEvent('modavd-window-maximized',{detail:{maximized:%v}}))",
			window.IsMaximised()))
	case strings.HasPrefix(message, "modavd:theme:"):
		theme := strings.TrimPrefix(message, "modavd:theme:")
		if validTheme(theme) {
			window.SetBackgroundColour(background(theme))
		}
	case strings.HasPrefix(message, "modavd:open:"):
		openExternal(app, strings.TrimPrefix(message, "modavd:open:"))
	}
}

// openExternal opens a link of the manager page in the default browser. Only http(s)
// leaves the child: the page needs a browser for a link, not a shell for a scheme.
func openExternal(app *application.App, raw string) {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return
	}
	_ = app.Browser.OpenURL(u.String())
}

func sameOrigin(value, expected string) bool {
	a, errA := url.Parse(value)
	b, errB := url.Parse(expected)
	return errA == nil && errB == nil && a.Scheme == b.Scheme && strings.EqualFold(a.Host, b.Host)
}
