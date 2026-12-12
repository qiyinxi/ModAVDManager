package theme

import (
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

func usePrefDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	old := prefPath
	prefPath = func() string { return filepath.Join(dir, "ModAVD", "theme.json") }
	t.Cleanup(func() { prefPath = old })
	return dir
}

func TestPreference(t *testing.T) {
	dir := usePrefDir(t)
	if p, ok := Saved(); p != System || ok {
		t.Fatalf("nothing saved: %q %v", p, ok)
	}
	if Env() != "MODAVD_THEME=system" {
		t.Fatalf("env without a choice: %q", Env())
	}
	for _, p := range []string{Dark, Light, System} {
		if err := SavePreference(p); err != nil {
			t.Fatal(err)
		}
		if got, ok := Saved(); got != p || !ok {
			t.Fatalf("saved %q, read %q %v", p, got, ok)
		}
		if Env() != "MODAVD_THEME="+p {
			t.Fatalf("env %q", Env())
		}
	}
	for _, bad := range []string{"", "Dark", "blue", " light"} {
		if SavePreference(bad) == nil {
			t.Errorf("%q saved", bad)
		}
	}
	if Preference() != System {
		t.Fatalf("a refused save changed the choice: %q", Preference())
	}
	// unreadable and unknown files are no choice (the page then offers its own to migrate)
	path := filepath.Join(dir, "ModAVD", "theme.json")
	for _, body := range []string{"{", `{"theme":"blue"}`, `{}`} {
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		if p, ok := Saved(); p != System || ok {
			t.Errorf("%s: %q %v", body, p, ok)
		}
	}
	if _, err := os.Stat(path + ".tmp"); !os.IsNotExist(err) {
		t.Errorf("temporary file left: %v", err)
	}
}

func TestPreferenceFollowsLocalAppData(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("LOCALAPPDATA", dir)
	t.Setenv("XDG_CONFIG_HOME", dir)
	t.Setenv("HOME", dir)
	if err := SavePreference(Dark); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(prefPath(), dir) || Preference() != Dark {
		t.Fatalf("%s: %q", prefPath(), Preference())
	}
}

func TestIsDarkAndPalette(t *testing.T) {
	old := systemDark
	defer func() { systemDark = old }()
	for _, sys := range []bool{false, true} {
		systemDark = func() bool { return sys }
		for p, want := range map[string]bool{Light: false, Dark: true, System: sys, "": sys, "blue": sys} {
			if IsDark(p) != want {
				t.Errorf("system dark %v: IsDark(%q) = %v", sys, p, !want)
			}
			wantPal := LightPalette
			if want {
				wantPal = DarkPalette
			}
			if PaletteOf(p) != wantPal {
				t.Errorf("system dark %v: PaletteOf(%q) = %+v", sys, p, PaletteOf(p))
			}
		}
	}
}

// The boot cover's palette: fixed for light and dark, for system Windows is asked again at most once a second.
func TestFollow(t *testing.T) {
	old := systemDark
	defer func() { systemDark = old }()
	dark, reads := false, 0
	systemDark = func() bool { reads++; return dark }
	clock := time.Unix(1000, 0)
	now := func() time.Time { return clock }

	for _, c := range []struct {
		pref string
		want Palette
	}{{Light, LightPalette}, {Dark, DarkPalette}} {
		f := Follow(c.pref, time.Second, now)
		dark = c.pref == Light // Windows says the opposite: it does not matter
		if f() != c.want || f() != c.want {
			t.Errorf("%s: %+v", c.pref, f())
		}
	}
	if reads != 0 {
		t.Fatalf("light / dark asked Windows %d times", reads)
	}

	for _, pref := range []string{System, "", "blue"} {
		dark, reads = false, 0
		f := Follow(pref, time.Second, now)
		if f() != LightPalette || reads != 1 {
			t.Fatalf("%q: first %v after %d reads", pref, f(), reads)
		}
		dark = true // Windows switches to dark
		clock = clock.Add(500 * time.Millisecond)
		if f() != LightPalette || reads != 1 {
			t.Fatalf("%q: read again within a second (%d)", pref, reads)
		}
		clock = clock.Add(500 * time.Millisecond)
		if f() != DarkPalette || reads != 2 {
			t.Fatalf("%q: no switch after a second (%d reads)", pref, reads)
		}
		clock = clock.Add(-time.Hour) // the clock went back: read again rather than wait an hour
		dark = false
		if f() != LightPalette || reads != 3 {
			t.Fatalf("%q: clock back (%d reads)", pref, reads)
		}
	}
}

// The palette is the manager's top bar (app.css): --bg, --text, --line-2, and --hover / --press laid over --bg.
func TestPaletteMatchesAppCSS(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("..", "ui", "web", "app.css"))
	if err != nil {
		t.Fatal(err)
	}
	css := string(b)
	block := func(selector string) string {
		at := strings.Index(css, selector+" {")
		if at < 0 {
			t.Fatalf("no %s in app.css", selector)
		}
		end := strings.Index(css[at:], "}")
		return css[at : at+end]
	}
	vars := func(body string) map[string]string {
		out := map[string]string{}
		for _, m := range regexp.MustCompile(`--([\w-]+):\s*([^;]+);`).FindAllStringSubmatch(body, -1) {
			out[m[1]] = strings.TrimSpace(m[2])
		}
		return out
	}
	hex := func(s string) uint32 {
		v, err := strconv.ParseUint(strings.TrimPrefix(s, "#"), 16, 32)
		if err != nil || len(s) != 7 {
			t.Fatalf("not #RRGGBB: %q", s)
		}
		return uint32(v)
	}
	over := func(rgba string, bg uint32) uint32 {
		m := regexp.MustCompile(`rgba\((\d+),\s*(\d+),\s*(\d+),\s*([\d.]+)\)`).FindStringSubmatch(rgba)
		if m == nil {
			t.Fatalf("not rgba(): %q", rgba)
		}
		a, _ := strconv.ParseFloat(m[4], 64)
		var out uint32
		for k := 0; k < 3; k++ {
			c, _ := strconv.ParseFloat(m[k+1], 64)
			under := float64(bg >> (16 - 8*k) & 0xFF)
			out |= uint32(math.Round(c*a+under*(1-a))) << (16 - 8*k)
		}
		return out
	}
	for _, c := range []struct {
		selector string
		pal      Palette
	}{{":root", LightPalette}, {`:root[data-theme="dark"]`, DarkPalette}} {
		v := vars(block(c.selector))
		bg := hex(v["bg"])
		want := Palette{Background: bg, Text: hex(v["text"]), Hover: over(v["hover"], bg), Pressed: over(v["press"], bg),
			Divider: hex(v["line-2"])}
		if c.pal != want {
			t.Errorf("%s: palette %06X, app.css gives %06X", c.selector, c.pal, want)
		}
	}
}
