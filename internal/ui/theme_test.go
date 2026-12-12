//go:build windows

package ui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"modavd/internal/errs"
	"modavd/internal/testutil"
	"modavd/internal/theme"
)

func TestThemeEndpoints(t *testing.T) {
	local := testutil.TempDir(t)
	t.Setenv("LOCALAPPDATA", local) // theme.json lives under the user's directory: a fresh one
	t.Setenv("XDG_CONFIG_HOME", local)
	h := newHarness(t, nil)

	// nothing saved: system, and the page is told so it can move its own old choice over
	var v themeView
	expect(t, h.do("GET", "/api/theme", nil), 200, &v)
	if v.Preference != theme.System || v.Saved {
		t.Fatalf("fresh: %+v", v)
	}

	expect(t, h.do("PUT", "/api/theme", `{"preference":"dark"}`), 200, &v)
	if v.Preference != theme.Dark || !v.Saved || theme.Preference() != theme.Dark {
		t.Fatalf("PUT dark: %+v, saved %q", v, theme.Preference())
	}
	b, err := os.ReadFile(filepath.Join(local, "ModAVD", "theme.json"))
	if err != nil || !strings.Contains(string(b), `"dark"`) {
		t.Fatalf("theme.json: %s %v", b, err)
	}
	expect(t, h.do("GET", "/api/theme", nil), 200, &v)
	if v.Preference != theme.Dark || !v.Saved {
		t.Fatalf("GET after PUT: %+v", v)
	}

	expectError(t, h.do("PUT", "/api/theme", `{}`), 400, errs.Usage)
	expectError(t, h.do("PUT", "/api/theme", `{"preference":"blue"}`), 400, errs.InvalidArgument)
	expectError(t, h.do("PUT", "/api/theme", `{"preference":7}`), 400, errs.InvalidArgument)
	if theme.Preference() != theme.Dark {
		t.Fatalf("a refused PUT changed the choice: %q", theme.Preference())
	}
	expect(t, h.do("PUT", "/api/theme", `{"preference":"system"}`), 200, &v)
	if v.Preference != theme.System || !v.Saved {
		t.Fatalf("PUT system: %+v", v)
	}
}
