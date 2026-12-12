// Package theme is the manager's light / dark choice (ModAVD/ModAVD#386): saved for the Windows user like the interface
// language (internal/i18n, language.json), read by the manager's page, handed to every emulator it starts as MODAVD_THEME,
// and used by the boot cover where it draws the emulator's title bar itself.
package theme

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"sync"
)

// The three choices of the manager's theme switch. Anything else reads as System.
const (
	System = "system" // follow Windows' app mode (AppsUseLightTheme)
	Light  = "light"
	Dark   = "dark"
)

// EnvVar is what the emulator reads its title bar's theme from (the emulator patch of ModAVD/ModAVD#386): light, dark or
// system; unset or anything else is system there too.
const EnvVar = "MODAVD_THEME"

// Valid: p is one of System, Light, Dark.
func Valid(p string) bool { return p == System || p == Light || p == Dark }

type prefFile struct {
	Theme string `json:"theme"`
}

// prefPath is per user, next to language.json and update-settings.json (host.UserSettingsDir, repeated here: host
// imports win, which draws with the palette); a variable for tests.
var prefPath = func() string {
	base := userSettingsDir()
	if base == "" {
		return ""
	}
	return filepath.Join(base, "theme.json")
}

// Saved is the stored choice and whether there is one; a missing, unreadable or unknown one is (System, false).
func Saved() (string, bool) {
	path := prefPath()
	if path == "" {
		return System, false
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return System, false
	}
	var f prefFile
	if json.Unmarshal(b, &f) != nil || !Valid(f.Theme) {
		return System, false
	}
	return f.Theme, true
}

// Preference is the stored choice, System when there is none.
func Preference() string {
	p, _ := Saved()
	return p
}

var saveMu sync.Mutex

// SavePreference stores p (System, Light or Dark) for this user.
func SavePreference(p string) error {
	if !Valid(p) {
		return os.ErrInvalid
	}
	path := prefPath()
	if path == "" {
		return os.ErrNotExist
	}
	saveMu.Lock()
	defer saveMu.Unlock()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	b, _ := json.Marshal(prefFile{Theme: p})
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, append(b, '\n'), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// Env is the variable given to an emulator started now: MODAVD_THEME=<the stored choice>, system when there is none.
// A running emulator keeps what it was started with (the manager does not tell running instances about a change).
func Env() string { return EnvVar + "=" + Preference() }

// IsDark: choice p shows dark. System asks Windows (dark when the user's app mode is dark; light when that cannot be
// read, as the emulator does); anything unknown counts as System.
func IsDark(p string) bool {
	switch p {
	case Light:
		return false
	case Dark:
		return true
	}
	return systemDark()
}

// systemDark is Windows' app mode for this user (AppsUseLightTheme 0 = dark); false elsewhere or when unknown. A variable
// for tests.
var systemDark = readSystemDark

func userSettingsDir() string {
	var base string
	if runtime.GOOS == "windows" {
		base = os.Getenv("LOCALAPPDATA")
		if base == "" {
			base = filepath.Join(os.Getenv("USERPROFILE"), "AppData", "Local")
		}
	} else {
		base, _ = os.UserConfigDir()
		if base == "" {
			return ""
		}
	}
	return filepath.Join(base, "ModAVD")
}
