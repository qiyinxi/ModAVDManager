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

// The tests of setupBridgeGames as a whole. Windows only: the root with its fake adb server (portPlanRoot) is. What it
// decides is in the functions bridgegames_test.go tests on every host.

const gateBridge = "[ro.dalvik.vm.native.bridge]: [libmodavd_bridge.so]\n"

// setupBridgeGames against a guest answered in this process: the getprops in turn (out, exit code), every su script
// recorded. It returns the scripts and its lines of the log, any level.
func runSetupBridgeGames(t *testing.T, cfg *avd.Ini, settings instsettings.Settings, getprops [][2]string) (scripts, msgs []string) {
	t.Helper()
	return runSetupBridgeGamesSu(t, cfg, settings, getprops, nil)
}

// runSetupBridgeGamesSu is runSetupBridgeGames with the su scripts answered in turn too (out, and "" for exit code 0 or
// anything else for 1); past the end of sus, or with sus nil, a script goes through with no output.
func runSetupBridgeGamesSu(t *testing.T, cfg *avd.Ini, settings instsettings.Settings, getprops, sus [][2]string) (scripts, msgs []string) {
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
			k := len(scripts)
			scripts = append(scripts, cmd)
			if k < len(sus) {
				fmt.Fprint(stdout, sus[k][0])
				if sus[k][1] != "" {
					return 1
				}
			}
		}
		return 0
	}
	inst := &avd.Instance{Index: 2, Name: "mas_2", Config: cfg}
	m.setupBridgeGames(context.Background(), inst, settings)
	if n != len(getprops) {
		t.Errorf("%d getprops, want %d", n, len(getprops))
	}
	for _, l := range logs.lines {
		if strings.Contains(l, "执行桥游戏名单") {
			msgs = append(msgs, l)
		}
	}
	return scripts, msgs
}

// bridgeGamesFile is the settings of a modavd.toml whose [guest] has the line bridge_games = <list>.
func bridgeGamesFile(t *testing.T, list string) instsettings.Settings {
	t.Helper()
	dir := t.TempDir()
	writeSettingsFile(t, dir, "[guest]\nbridge_games = "+list+"\n")
	s, warns := instsettings.Load(dir, func(string) string { return "" })
	if len(warns) != 0 {
		t.Fatalf("settings: %q", warns)
	}
	return s
}

// gateProps is getprop's lines of modavd.gate.managed = 1 and the packages on.
func gateProps(on ...string) string {
	out := "[modavd.gate.managed]: [1]\n"
	for _, pkg := range on {
		out += "[modavd.gate.on." + pkg + "]: [1]\n"
	}
	return out
}

// auto on an instance with the bridge: every recommended package, then the switch; the log names it auto, in the
// summary's words, and says written, not taken effect.
func TestSetupBridgeGamesAuto(t *testing.T) {
	settings := instsettings.Defaults()
	if len(settings.BridgeGames) != 8 {
		t.Fatalf("auto list %q", settings.BridgeGames)
	}
	scripts, msgs := runSetupBridgeGames(t, avd.NewIni(), settings, [][2]string{
		{gateBridge, ""},
		{gateBridge + gateProps(settings.BridgeGames...), ""},
	})
	var cmds []string
	for _, pkg := range settings.BridgeGames {
		cmds = append(cmds, "setprop modavd.gate.on."+pkg+" 1")
	}
	want := "su 0 sh -c '" + strings.Join(append(cmds, "setprop modavd.gate.managed 1"), " && ") + "'"
	if !reflect.DeepEqual(scripts, []string{want}) {
		t.Errorf("scripts %q", scripts)
	}
	if len(msgs) != 1 || !strings.Contains(msgs[0],
		"实例 2 执行桥游戏名单已写进客体属性: auto（阴阳师（7 个渠道包）、如鸢国服）（") {
		t.Errorf("log %q", msgs)
	}
	// the next start of the same boot: all set already, nothing written, the same line
	scripts, msgs = runSetupBridgeGames(t, avd.NewIni(), settings, [][2]string{{gateBridge + gateProps(settings.BridgeGames...), ""}})
	if len(scripts) != 0 || len(msgs) != 1 || !strings.Contains(msgs[0], "名单已写进客体属性: auto（") {
		t.Errorf("again: %q %q", scripts, msgs)
	}
}

// A list written in the file replaces the recommended one: what an earlier start of this boot turned on and the list
// no longer has goes to 0.
func TestSetupBridgeGamesPinned(t *testing.T) {
	// the switch is on already (an earlier start of this boot, or an instance taken over): off first, read back, then on
	scripts, msgs := runSetupBridgeGames(t, avd.NewIni(), bridgeGamesFile(t, `["com.hypergryph.arknights"]`), [][2]string{
		{gateBridge + gateProps("com.netease.onmyoji"), ""},
		{gateBridge + gateProps() + "[modavd.gate.on.com.netease.onmyoji]: [0]\n", ""},
		{gateBridge + gateProps("com.hypergryph.arknights") + "[modavd.gate.on.com.netease.onmyoji]: [0]\n", ""},
	})
	if !reflect.DeepEqual(scripts, []string{
		"su 0 sh -c 'setprop modavd.gate.on.com.netease.onmyoji 0'",
		"su 0 sh -c 'setprop modavd.gate.on.com.hypergryph.arknights 1'"}) {
		t.Errorf("scripts %q", scripts)
	}
	if len(msgs) != 1 || !strings.Contains(msgs[0], `名单已写进客体属性: 固定为 ["com.hypergryph.arknights"]（modavd.toml 第 2 行）（`) {
		t.Errorf("log %q", msgs)
	}
	// [] is managed with nothing on: no app gets the bridge, not the built-in list
	scripts, msgs = runSetupBridgeGames(t, avd.NewIni(), bridgeGamesFile(t, "[]"), [][2]string{
		{gateBridge, ""},
		{gateBridge + gateProps(), ""},
	})
	if !reflect.DeepEqual(scripts, []string{"su 0 sh -c 'setprop modavd.gate.managed 1'"}) {
		t.Errorf("[]: scripts %q", scripts)
	}
	if len(msgs) != 1 || !strings.Contains(msgs[0], "固定为 []（modavd.toml 第 2 行）（名单是空的：执行桥认这些属性的话，之后启动的应用都不走执行桥）") {
		t.Errorf("[]: log %q", msgs)
	}
}

// Without the bridge nothing is set; only a list somebody wrote is a warning. A native ARM64 guest is not asked at all.
func TestSetupBridgeGamesNoBridge(t *testing.T) {
	const stock = "[ro.dalvik.vm.native.bridge]: [libndk_translation.so]\n"
	if scripts, msgs := runSetupBridgeGames(t, avd.NewIni(), instsettings.Defaults(), [][2]string{{stock, ""}}); len(scripts)+len(msgs) != 0 {
		t.Errorf("auto: %q %q", scripts, msgs)
	}
	if scripts, msgs := runSetupBridgeGames(t, avd.NewIni(), bridgeGamesFile(t, "[]"), [][2]string{{stock, ""}}); len(scripts)+len(msgs) != 0 {
		t.Errorf("[]: %q %q", scripts, msgs)
	}
	scripts, msgs := runSetupBridgeGames(t, avd.NewIni(), bridgeGamesFile(t, `["com.a.b"]`), [][2]string{{"", ""}})
	if len(scripts) != 0 || !reflect.DeepEqual(msgs, []string{"实例 2 执行桥游戏名单（com.a.b）不起作用：实例没装执行桥（没有原生桥）"}) {
		t.Errorf("pinned: %q %q", scripts, msgs)
	}
	arm := avd.NewIni()
	arm.Set("abi.type", "arm64-v8a")
	if scripts, msgs := runSetupBridgeGames(t, arm, bridgeGamesFile(t, `["com.a.b"]`), nil); len(scripts)+len(msgs) != 0 {
		t.Errorf("arm64: %q %q", scripts, msgs)
	}
}

// A script that fails (a setprop did, and those after it did not run): one warning with what su said, and no read-back
// that could call it written.
func TestSetupBridgeGamesScriptFails(t *testing.T) {
	r, _ := portPlanRoot(t)
	logs := &allLines{}
	m := New(r, logx.New(logs.sink))
	getprops, scripts := 0, 0
	m.ADB.Exec = func(_ context.Context, args []string, stdout, _ io.Writer) int {
		switch cmd := args[len(args)-1]; {
		case cmd == "getprop":
			getprops++
			fmt.Fprint(stdout, gateBridge)
		case strings.HasPrefix(cmd, "su 0 "):
			scripts++
			fmt.Fprint(stdout, "setprop: failed to set property")
			return 1
		}
		return 0
	}
	m.setupBridgeGames(context.Background(), &avd.Instance{Index: 2, Name: "mas_2", Config: avd.NewIni()}, instsettings.Defaults())
	if getprops != 1 || scripts != 1 || !reflect.DeepEqual(logs.lines, []string{"实例 2 执行桥游戏名单没设上: setprop: failed to set property"}) {
		t.Errorf("%d getprops, %d scripts, log %q", getprops, scripts, logs.lines)
	}
}

// A list changed from A to B on a running instance (the switch is on already): a step that fails never leaves A and B
// both on, is tried again once in all, and the warning says what the guest has now, as read back.
func TestSetupBridgeGamesSwitchFails(t *testing.T) {
	const a, b, c = "com.a.a", "com.b.b", "com.c.c"
	settings := bridgeGamesFile(t, `["com.b.b", "com.c.c"]`)
	const offA = "su 0 sh -c 'setprop modavd.gate.on.com.a.a 0'"
	const onBC = "su 0 sh -c 'setprop modavd.gate.on.com.b.b 1 && setprop modavd.gate.on.com.c.c 1'"
	const onC = "su 0 sh -c 'setprop modavd.gate.on.com.c.c 1'"
	fail := [2]string{"setprop: failed to set property", "1"}

	// turning A off fails, and again: B is never written, the guest keeps A (a part of the old list, not A+B)
	scripts, msgs := runSetupBridgeGamesSu(t, avd.NewIni(), settings,
		[][2]string{{gateBridge + gateProps(a), ""}, {gateBridge + gateProps(a), ""}, {gateBridge + gateProps(a), ""}},
		[][2]string{fail, fail})
	if !reflect.DeepEqual(scripts, []string{offA, offA}) || !reflect.DeepEqual(msgs, []string{
		"实例 2 执行桥游戏名单没改完（实例在运行，试了两次）: setprop: failed to set property；要的 com.b.b、com.c.c，读回 modavd.gate.managed=1、客体里现在名单里的 com.a.a"}) {
		t.Errorf("off fails: %q %q", scripts, msgs)
	}

	// the first try of turning A off fails, the second goes through; then B and C on: retried once, so it gets there
	scripts, msgs = runSetupBridgeGamesSu(t, avd.NewIni(), settings,
		[][2]string{{gateBridge + gateProps(a), ""}, {gateBridge + gateProps(a), ""}, {gateBridge + gateProps(), ""}, {gateBridge + gateProps(b, c), ""}},
		[][2]string{fail})
	if !reflect.DeepEqual(scripts, []string{offA, offA, onBC}) || len(msgs) != 1 || !strings.Contains(msgs[0], "名单已写进客体属性: 固定为") {
		t.Errorf("off fails once: %q %q", scripts, msgs)
	}

	// A goes off; turning B and C on stops half way, twice (no retry left after the one used): the guest has B, not A
	scripts, msgs = runSetupBridgeGamesSu(t, avd.NewIni(), settings,
		[][2]string{{gateBridge + gateProps(a), ""}, {gateBridge + gateProps(), ""}, {gateBridge + gateProps(b), ""}, {gateBridge + gateProps(b), ""}},
		[][2]string{{"", ""}, fail, fail})
	if !reflect.DeepEqual(scripts, []string{offA, onBC, onC}) || !reflect.DeepEqual(msgs, []string{
		"实例 2 执行桥游戏名单没改完（实例在运行，试了两次）: setprop: failed to set property；要的 com.b.b、com.c.c，读回 modavd.gate.managed=1、客体里现在名单里的 com.b.b"}) {
		t.Errorf("on fails: %q %q", scripts, msgs)
	}

	// su says it went through but the read-back does not have it (A still on), twice: what was read back
	scripts, msgs = runSetupBridgeGamesSu(t, avd.NewIni(), settings,
		[][2]string{{gateBridge + gateProps(a), ""}, {gateBridge + gateProps(a), ""}, {gateBridge + gateProps(a), ""}}, nil)
	if !reflect.DeepEqual(scripts, []string{offA, offA}) || !reflect.DeepEqual(msgs, []string{
		"实例 2 执行桥游戏名单没改完（实例在运行，试了两次，写了但读回不对）：要的 com.b.b、com.c.c，读回 modavd.gate.managed=1、客体里现在名单里的 com.a.a"}) {
		t.Errorf("read back wrong: %q %q", scripts, msgs)
	}

	// the read-back after a step fails: not confirmed, no retry, nothing more written
	scripts, msgs = runSetupBridgeGamesSu(t, avd.NewIni(), settings,
		[][2]string{{gateBridge + gateProps(a), ""}, {gateBridge + gateProps(), ""}, {"", "fails"}}, nil)
	if !reflect.DeepEqual(scripts, []string{offA, onBC}) || len(msgs) != 1 ||
		!strings.Contains(msgs[0], "实例 2 执行桥游戏名单改到一半读不回客体属性，没确认客体里现在生效的是哪些") {
		t.Errorf("read back fails: %q %q", scripts, msgs)
	}
}

// A guest that cannot be read: nothing written, a warning; a read-back that fails is not confirmed.
func TestSetupBridgeGamesReadFails(t *testing.T) {
	scripts, msgs := runSetupBridgeGames(t, avd.NewIni(), instsettings.Defaults(), [][2]string{{"", "fails"}})
	if len(scripts) != 0 || len(msgs) != 1 || !strings.Contains(msgs[0], "执行桥游戏名单没设上（读不了客体属性）") {
		t.Errorf("first read: %q %q", scripts, msgs)
	}
	scripts, msgs = runSetupBridgeGames(t, avd.NewIni(), bridgeGamesFile(t, "[]"), [][2]string{{gateBridge, ""}, {"", "fails"}})
	if len(scripts) != 1 || len(msgs) != 1 || !strings.Contains(msgs[0], "写了但读不回客体属性，没确认") {
		t.Errorf("read back: %q %q", scripts, msgs)
	}
}
