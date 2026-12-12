package emu

import (
	"reflect"
	"strings"
	"testing"
)

// What setupBridgeGames decides, on every host; setupBridgeGames as a whole is in bridgegames_windows_test.go.

func TestBridgeGamesState(t *testing.T) {
	out := strings.Join([]string{
		"[dalvik.vm.isa.arm64.variant]: [generic]",
		"[modavd.gate.managed]: [1]",
		"[modavd.gate.on.com.netease.onmyoji]: [1]",
		"[modavd.gate.on.com.b.c]: [0]",  // set off by an earlier start
		"[modavd.gate.on.com.a.b]: [1]",  // sorted
		"[modavd.gate.on.bad;x]: [1]",    // not a package name: not ours
		"[modavd.gate.on.com.d.e]: [11]", // only 1 counts, as in the bridge
		"[modavd.gate.target]: [none]",
		"[modavd.gate.logsig]: [1]",
		"[modavd.ndk.nosigsegv.com.x.y]: [1]",
		"[ro.dalvik.vm.native.bridge]: [libmodavd_bridge.so]",
		"garbage",
		"[unterminated]: [x",
	}, "\r\n")
	want := bridgeGamesState{managed: "1", on: []string{"com.a.b", "com.netease.onmyoji"}, target: "none", bridge: "libmodavd_bridge.so"}
	if got := readBridgeGamesState(out); !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v", got)
	}
	if got := readBridgeGamesState(""); !reflect.DeepEqual(got, bridgeGamesState{}) {
		t.Fatalf("empty: %+v", got)
	}
}

func TestBridgeGamesScript(t *testing.T) {
	managed := func(on ...string) bridgeGamesState { return bridgeGamesState{managed: "1", on: on} }
	for _, c := range []struct {
		name   string
		s      bridgeGamesState
		want   []string
		script string
	}{
		{"nothing changes", managed("com.a.b"), []string{"com.a.b"}, ""},
		{"empty, already managed", managed(), nil, ""},
		// the per-package properties first, the switch last, each only when the one before it went through
		{"first time", bridgeGamesState{}, []string{"com.a.b", "com.c.d"},
			"setprop modavd.gate.on.com.a.b 1 && setprop modavd.gate.on.com.c.d 1 && setprop modavd.gate.managed 1"},
		// none: managed with no package on, not "unset" (that is the built-in list)
		{"none, first time", bridgeGamesState{}, nil, "setprop modavd.gate.managed 1"},
		{"managed set to something else", bridgeGamesState{managed: "0"}, nil, "setprop modavd.gate.managed 1"},
		{"edited", managed("com.a.b", "com.c.d"), []string{"com.e.f", "com.c.d"},
			"setprop modavd.gate.on.com.e.f 1 && setprop modavd.gate.on.com.a.b 0"},
		{"cleared", managed("com.a.b"), nil, "setprop modavd.gate.on.com.a.b 0"},
	} {
		if got := bridgeGamesScript(c.s, c.want); got != c.script {
			t.Errorf("%s: got %q, want %q", c.name, got, c.script)
		}
	}
}

// The two steps of a change on a guest where the switch is on already: off, then on.
func TestBridgeGamesOffOn(t *testing.T) {
	s := bridgeGamesState{managed: "1", on: []string{"com.a.b", "com.c.d"}}
	want := []string{"com.e.f", "com.c.d"}
	if got := bridgeGamesOff(s, want); !reflect.DeepEqual(got, []string{"setprop modavd.gate.on.com.a.b 0"}) {
		t.Errorf("off: %q", got)
	}
	if got := bridgeGamesOn(s, want); !reflect.DeepEqual(got, []string{"setprop modavd.gate.on.com.e.f 1"}) {
		t.Errorf("on: %q", got)
	}
	if got := bridgeGamesOff(s, []string{"com.c.d", "com.a.b"}); got != nil {
		t.Errorf("nothing off: %q", got)
	}
	if got := bridgeGamesOn(s, nil); got != nil {
		t.Errorf("nothing on: %q", got)
	}
}

func TestBridgeGamesReport(t *testing.T) {
	const auto = "auto（阴阳师（7 个渠道包）、如鸢国服）"
	const written = "实例 3 执行桥游戏名单已写进客体属性: %s（执行桥在游戏进程启动时读它，生效时 logcat 有 source=managed 的 gate: 行）"
	two := []string{"com.z.z", "com.a.a"}
	for _, c := range []struct {
		name string
		want []string
		desc string
		now  bridgeGamesState
		warn bool
		msg  string
	}{
		// written, never "taken effect": an older bridge goes by its built-in list
		{"auto", two, auto, bridgeGamesState{managed: "1", on: []string{"com.a.a", "com.z.z"}}, false,
			strings.Replace(written, "%s", auto, 1)},
		{"pinned", two, `固定为 ["com.z.z", "com.a.a"]（modavd.toml 第 2 行）`,
			bridgeGamesState{managed: "1", on: []string{"com.a.a", "com.z.z"}}, false,
			strings.Replace(written, "%s", `固定为 ["com.z.z", "com.a.a"]（modavd.toml 第 2 行）`, 1)},
		{"none", nil, "固定为 []（modavd.toml 第 2 行）", bridgeGamesState{managed: "1"}, false,
			"实例 3 执行桥游戏名单已写进客体属性: 固定为 []（modavd.toml 第 2 行）（名单是空的：执行桥认这些属性的话，之后启动的应用都不走执行桥）"},
		{"not managed", two, auto, bridgeGamesState{on: []string{"com.a.a", "com.z.z"}}, true,
			"实例 3 执行桥游戏名单没设上：要的 com.z.z、com.a.a，读回 modavd.gate.managed=无、名单里的 com.a.a、com.z.z"},
		{"one missing", two, auto, bridgeGamesState{managed: "1", on: []string{"com.a.a"}}, true,
			"实例 3 执行桥游戏名单没设上：要的 com.z.z、com.a.a，读回 modavd.gate.managed=1、名单里的 com.a.a"},
		{"one left on", nil, "固定为 []（环境变量 MODAVD_BRIDGE_GAMES）", bridgeGamesState{managed: "1", on: []string{"com.a.a"}}, true,
			"实例 3 执行桥游戏名单没设上：要的 无，读回 modavd.gate.managed=1、名单里的 com.a.a"},
		{"override set by hand", two, auto, bridgeGamesState{managed: "1", on: []string{"com.a.a", "com.z.z"}, target: "none"}, true,
			"实例 3 执行桥游戏名单已写进客体属性: " + auto + "；但设了 modavd.gate.target（排障用），执行桥这时按它、不按这个名单"},
		{"override set by hand, none", nil, "固定为 []（modavd.toml 第 2 行）", bridgeGamesState{managed: "1", target: "com.a.a"}, true,
			"实例 3 执行桥游戏名单已写进客体属性: 固定为 []（modavd.toml 第 2 行）；但设了 modavd.gate.target（排障用），执行桥这时按它、不按这个名单"},
	} {
		warn, msg := bridgeGamesReport(3, c.want, c.desc, c.now)
		if warn != c.warn || msg != c.msg {
			t.Errorf("%s: got %v %q, want %v %q", c.name, warn, msg, c.warn, c.msg)
		}
	}
}
