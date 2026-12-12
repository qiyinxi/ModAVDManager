//go:build windows

package emu

import (
	"context"
	"fmt"
	"io"
	"reflect"
	"strings"
	"testing"

	"modavd/internal/avd"
	"modavd/internal/instsettings"
	"modavd/internal/logx"
)

// The tests of setupNoSigsegv as a whole. Windows only: the root with its fake adb server (portPlanRoot) is. What it
// decides is in the functions nosigsegv_test.go tests on every host.

// setupNoSigsegv against a guest answered in this process: the getprops in turn (out, exit code), every su script
// recorded. It returns the scripts and its lines of the log, any level.
func runSetupNoSigsegv(t *testing.T, settings instsettings.Settings, getprops [][2]string) (scripts, msgs []string) {
	t.Helper()
	r, _ := portPlanRoot(t)
	logs := &allLines{}
	m := New(r, logx.New(logs.sink))
	n := 0
	m.ADB.Exec = func(_ context.Context, args []string, stdout, _ io.Writer) int {
		cmd := args[len(args)-1]
		switch {
		case cmd == "getprop":
			if n >= len(getprops) {
				t.Errorf("getprop #%d: not expected", n+1)
				return 1
			}
			g := getprops[n]
			n++
			fmt.Fprint(stdout, g[0])
			if g[1] != "" {
				return 1
			}
		case strings.HasPrefix(cmd, "su 0 "):
			scripts = append(scripts, cmd)
		}
		return 0
	}
	inst := &avd.Instance{Index: 2, Name: "mas_2", Config: avd.NewIni()}
	m.setupNoSigsegv(context.Background(), inst, settings)
	if n != len(getprops) {
		t.Errorf("%d getprops, want %d", n, len(getprops))
	}
	for _, l := range logs.lines {
		if strings.Contains(l, "accurate-sigsegv") {
			msgs = append(msgs, l)
		}
	}
	return scripts, msgs
}

// noSigsegvOff is the settings of MODAVD_NDK_FAST_SIGSEGV=0: the list set empty.
func noSigsegvOff(t *testing.T) instsettings.Settings {
	t.Helper()
	settings, warns := instsettings.Load(t.TempDir(), func(k string) string {
		if k == instsettings.NDKFastSigsegvEnv {
			return "0"
		}
		return ""
	})
	if len(warns) != 0 || settings.NDKFastSigsegv != nil {
		t.Fatalf("settings %q %q", settings.NDKFastSigsegv, warns)
	}
	return settings
}

// The default list (Arknights, both servers) is written, and the log says written, not taken effect.
func TestSetupNoSigsegvDefault(t *testing.T) {
	const bridge = "[ro.dalvik.vm.native.bridge]: [libmodavd_bridge.so]\n"
	scripts, msgs := runSetupNoSigsegv(t, instsettings.Defaults(), [][2]string{
		{bridge, ""},
		{bridge + "[modavd.ndk.nosigsegv.com.hypergryph.arknights]: [1]\n" +
			"[modavd.ndk.nosigsegv.com.hypergryph.arknights.bilibili]: [1]\n", ""},
	})
	want := "su 0 sh -c 'setprop modavd.ndk.nosigsegv.com.hypergryph.arknights 1; " +
		"setprop modavd.ndk.nosigsegv.com.hypergryph.arknights.bilibili 1'"
	if !reflect.DeepEqual(scripts, []string{want}) {
		t.Errorf("scripts %q", scripts)
	}
	if len(msgs) != 1 || !strings.Contains(msgs[0], "名单已写进客体属性: com.hypergryph.arknights、com.hypergryph.arknights.bilibili") {
		t.Errorf("log %q", msgs)
	}
}

// A read-back that fails is not confirmed, least of all as "cleared": its empty output holds no property.
func TestSetupNoSigsegvReadBackFails(t *testing.T) {
	scripts, msgs := runSetupNoSigsegv(t, noSigsegvOff(t), [][2]string{
		{"[ro.dalvik.vm.native.bridge]: [libmodavd_bridge.so]\n[modavd.ndk.nosigsegv.com.hypergryph.arknights]: [1]\n", ""},
		{"", "fails"},
	})
	if !reflect.DeepEqual(scripts, []string{"su 0 sh -c 'setprop modavd.ndk.nosigsegv.com.hypergryph.arknights 0'"}) {
		t.Errorf("scripts %q", scripts)
	}
	if len(msgs) != 1 || !strings.Contains(msgs[0], "读不回客体属性，没确认") || strings.Contains(msgs[0], "清空") {
		t.Errorf("log %q", msgs)
	}
}

// The first read fails: nothing is written, and that is a warning for the list set empty too (a property an earlier
// start of this boot set may still be 1), as for a list with games in it.
func TestSetupNoSigsegvFirstReadFails(t *testing.T) {
	for name, c := range map[string]struct {
		settings instsettings.Settings
		want     string
	}{
		"empty":   {noSigsegvOff(t), "名单设成了空，但读不了客体属性，没确认"},
		"default": {instsettings.Defaults(), "名单没设上（读不了客体属性）"},
	} {
		scripts, msgs := runSetupNoSigsegv(t, c.settings, [][2]string{{"", "fails"}})
		if len(scripts) != 0 {
			t.Errorf("%s: scripts %q", name, scripts)
		}
		if len(msgs) != 1 || !strings.Contains(msgs[0], c.want) {
			t.Errorf("%s: log %q", name, msgs)
		}
	}
}
