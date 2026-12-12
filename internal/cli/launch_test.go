//go:build windows

package cli

import (
	"encoding/json"
	"strings"
	"testing"

	"modavd/internal/emu"
	"modavd/internal/errs"
	"modavd/internal/i18n"
)

type launchEnvelope struct {
	OK   bool
	Data struct {
		Instance int
		App      emu.AppLaunch
	}
	Error struct{ Code, Message string }
}

func launchWith(app *emu.AppLaunch, got *[]emu.AppTarget) func(int, emu.AppTarget) (*emu.LaunchResult, error) {
	return func(i int, t emu.AppTarget) (*emu.LaunchResult, error) {
		if got != nil {
			*got = append(*got, t)
		}
		return &emu.LaunchResult{Instance: i, App: app}, nil
	}
}

func TestLaunchCommandJSON(t *testing.T) {
	for _, c := range []struct {
		arg   string
		want  emu.AppTarget
		state string
	}{
		{"com.hypergryph.arknights", emu.AppTarget{Package: "com.hypergryph.arknights"}, emu.AppLaunched},
		{"com.example.app/.Main", emu.AppTarget{Package: "com.example.app", Activity: ".Main"}, emu.AppResumed},
		{"com.example.app", emu.AppTarget{Package: "com.example.app"}, emu.AppAlreadyRunning},
	} {
		h := newHarness()
		var got []emu.AppTarget
		h.fake.launch = launchWith(&emu.AppLaunch{Package: c.want.Package, OK: true, State: c.state, Seconds: 2.5}, &got)
		r := h.run(t, nil, "launch", "3", c.arg, "--json")
		var env launchEnvelope
		if err := json.Unmarshal([]byte(r.stdout), &env); err != nil || r.code != 0 || !env.OK || env.Data.Instance != 3 ||
			!env.Data.App.OK || env.Data.App.State != c.state || env.Data.App.Package != c.want.Package {
			t.Fatalf("%s: exit %d, %v: %s", c.arg, r.code, err, r.stdout)
		}
		if len(got) != 1 || got[0] != c.want || strings.Count(r.stdout, "\n") != 1 {
			t.Errorf("%s: targets %+v, stdout %q", c.arg, got, r.stdout)
		}
		if !strings.Contains(r.stdout, `"state":"`+c.state+`"`) || !strings.Contains(r.stdout, `"instance":3`) {
			t.Errorf("%s: %s", c.arg, r.stdout)
		}
		// nothing but the launch is asked of the manager: no start, no stop
		if calls := h.fake.callList(); len(calls) != 1 || !strings.HasPrefix(calls[0], "launch 3 ") {
			t.Errorf("calls %q", calls)
		}
	}
}

// Same exit codes as start --launch (exitStart): 3 / 6 / 7 (and 8 for a cancel), the envelope stays ok.
func TestLaunchCommandExitCodes(t *testing.T) {
	for _, c := range []struct {
		code string
		exit int
	}{{errs.AppNotInstalled, 3}, {errs.Timeout, 6}, {errs.AppLaunchFailed, 7}, {errs.Canceled, 8}} {
		h := newHarness()
		h.fake.launch = launchWith(&emu.AppLaunch{Package: "com.example.app", Code: c.code, Message: "m", Advice: "a"}, nil)
		r := h.run(t, nil, "launch", "3", "com.example.app", "--json")
		var env launchEnvelope
		if err := json.Unmarshal([]byte(r.stdout), &env); err != nil || r.code != c.exit || !env.OK || env.Data.App.OK ||
			env.Data.App.Code != c.code || env.Data.App.State != "" || strings.Contains(r.stdout, `"state"`) {
			t.Errorf("%s: exit %d (want %d), %v: %s", c.code, r.code, c.exit, err, r.stdout)
		}
	}
	h := newHarness()
	h.fake.launch = launchWith(&emu.AppLaunch{Package: "com.example.missing", Code: errs.AppNotInstalled,
		Message: "实例里没有安装应用 com.example.missing", Advice: "先装上这个应用"}, nil)
	r := h.run(t, nil, "launch", "3", "com.example.missing")
	if r.code != 3 || !strings.Contains(r.stdout, "没能打开应用 com.example.missing（app_not_installed）：实例里没有安装应用") ||
		!strings.Contains(r.stdout, "建议：先装上这个应用") {
		t.Errorf("human: exit %d stdout %q", r.code, r.stdout)
	}
}

// The errors of the manager (not running, busy) are the envelope's: ok false, their exit codes.
func TestLaunchCommandErrors(t *testing.T) {
	for _, c := range []struct {
		err  error
		exit int
	}{
		{errs.Newf(errs.Unsupported, "ModAVD 实例 %d 没有在运行", 3), 4},
		{errs.Newf(errs.Busy, "ModAVD 实例 %d 正在关机，不能打开应用", 3), 5},
	} {
		h := newHarness()
		h.fake.launch = func(int, emu.AppTarget) (*emu.LaunchResult, error) { return nil, c.err }
		r := h.run(t, nil, "launch", "3", "com.example.app", "--json")
		var env launchEnvelope
		if err := json.Unmarshal([]byte(r.stdout), &env); err != nil || r.code != c.exit || env.OK || env.Error.Code != errs.CodeOf(c.err) {
			t.Errorf("%v: exit %d, %v: %s", c.err, r.code, err, r.stdout)
		}
	}
}

// A bad name is invalid_argument (exit 2) before the manager is asked anything.
func TestLaunchCommandChecksArgumentsFirst(t *testing.T) {
	for _, arg := range []string{
		"", "app", "com.x;reboot", "com.x && reboot", "$(reboot).x", "com.x|id", "com.x`id`", "com.x/.Main;reboot", "com.x/.Main$1",
		"com.x/", "/.Main", "com.x/a/b", "com.x -a y",
	} {
		h := newHarness()
		var got []emu.AppTarget
		h.fake.launch = launchWith(nil, &got)
		r := h.run(t, nil, "launch", "3", arg, "--json")
		var env launchEnvelope
		if err := json.Unmarshal([]byte(r.stdout), &env); err != nil || r.code != 2 || env.OK || env.Error.Code != errs.InvalidArgument ||
			len(got) != 0 || len(h.fake.callList()) != 0 {
			t.Errorf("%q: exit %d, calls %q, %v: %s", arg, r.code, h.fake.callList(), err, r.stdout)
		}
	}
	// instance number, and the number of arguments
	h := newHarness()
	for _, args := range [][]string{{"launch", "x", "com.x.y"}, {"launch", "5", "com.x.y"}, {"launch", "3"}, {"launch"}, {"launch", "3", "com.x.y", "extra"}} {
		if r := h.run(t, nil, append(args, "--json")...); r.code != 2 || len(h.fake.callList()) != 0 {
			t.Errorf("%q: exit %d, calls %q: %s", args, r.code, h.fake.callList(), r.stdout)
		}
	}
}

func TestLaunchCommandDocumented(t *testing.T) {
	h := newHarness()
	out := h.run(t, nil, "help", "launch", "--json").stdout
	for _, want := range []string{"绝不开机", "unsupported", "busy", "app_not_installed", "app_launch_failed", "already-running", "包名[/Activity]"} {
		if !strings.Contains(out, want) {
			t.Errorf("help launch lacks %q: %s", want, out)
		}
	}
	if !strings.Contains(h.run(t, nil, "help").stdout, "launch") {
		t.Error("launch is not in the command list")
	}
}

func TestLaunchCommandEnglish(t *testing.T) {
	t.Setenv("MODAVD_LANG", "en")
	i18n.Set("en")
	t.Cleanup(func() { i18n.Set(i18n.Chinese) })
	h := newHarness()
	h.fake.launch = launchWith(&emu.AppLaunch{Package: "com.example.app", OK: true, State: emu.AppAlreadyRunning, Seconds: 0.4}, nil)
	r := h.run(t, nil, "launch", "3", "com.example.app")
	if r.code != 0 || !strings.Contains(r.stdout, "Opened app com.example.app (0.4 s)") {
		t.Errorf("exit %d stdout %q", r.code, r.stdout)
	}
	if out := h.run(t, nil, "help", "launch").stdout; !strings.Contains(out, "never boots") && !strings.Contains(out, "does not boot") {
		t.Errorf("english help: %s", out)
	}
}
