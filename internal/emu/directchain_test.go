package emu

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
)

// The functions that decide; setDirectChain and reportDirectChain as a whole are in directchain_windows_test.go (their
// fake adb server is Windows only).

const chainDefault = "com.hypergryph.arknights,com.hypergryph.arknights.bilibili"

func TestReadDirectChainState(t *testing.T) {
	out := strings.Join([]string{
		"[modavd.chain]: [1]",
		"[modavd.chain.stage]: [3]",
		"[modavd.chain.target]: [com.a.b,com.c.d]",
		"[modavd.chain.verify]: [1]", // not ours to read
		"[modavd.mgr.chain.zygote]: [77]",
		"[ro.dalvik.vm.native.bridge]: [libmodavd_bridge.so]",
		"garbage",
		"zygote64_pid=812",
	}, "\r\n")
	want := directChainState{on: true, stage: "3", target: "com.a.b,com.c.d", marker: "77", zygote: "812", bridge: "libmodavd_bridge.so"}
	if got := readDirectChainState(out); got != want {
		t.Fatalf("got %+v", got)
	}
	// only 1 counts, as in the chainer; a pid that is not one (two zygotes, nothing) is not taken
	for _, o := range []string{"[modavd.chain]: [11]\nzygote64_pid=1 2\n", "[modavd.chain]: [true]\nzygote64_pid=\n"} {
		if got := readDirectChainState(o); got.on || got.zygote != "" {
			t.Errorf("%q: got %+v", o, got)
		}
	}
}

func TestDirectChainTargets(t *testing.T) {
	long := "com." + strings.Repeat("a", 70) // 74 bytes
	for _, c := range []struct {
		want          []string
		target        string
		kept, dropped []string
	}{
		{nil, "", nil, nil},
		{[]string{"com.a.b"}, "com.a.b", []string{"com.a.b"}, nil},
		{[]string{"com.hypergryph.arknights", "com.hypergryph.arknights.bilibili"}, chainDefault,
			[]string{"com.hypergryph.arknights", "com.hypergryph.arknights.bilibili"}, nil},
		// 91 bytes fit, the next name not; a shorter one after it still does
		{[]string{long, "com.hypergryph.arknights", "com.abc.de"}, long + ",com.abc.de", []string{long, "com.abc.de"},
			[]string{"com.hypergryph.arknights"}},
		{[]string{"com." + strings.Repeat("b", 88)}, "", nil, []string{"com." + strings.Repeat("b", 88)}},
	} {
		target, kept, dropped := directChainTargets(c.want)
		if target != c.target || !reflect.DeepEqual(kept, c.kept) || !reflect.DeepEqual(dropped, c.dropped) {
			t.Errorf("%q: got %q %q %q", c.want, target, kept, dropped)
		}
		if len(target) > directChainTargetMax {
			t.Errorf("%q: %d bytes", c.want, len(target))
		}
	}
}

func TestDirectChainScript(t *testing.T) {
	for _, c := range []struct {
		name   string
		s      directChainState
		target string
		script string
	}{
		{"nothing", directChainState{}, "", ""},
		{"off already", directChainState{stage: "3", target: "com.a.b"}, "", ""},
		{"turn off", directChainState{on: true, stage: "3", target: "com.a.b"}, "", "setprop modavd.chain 0"},
		{"fresh", directChainState{zygote: "5"}, "com.a.b",
			"setprop modavd.chain.stage 3; setprop modavd.chain.target com.a.b; setprop modavd.mgr.chain.zygote 5; setprop modavd.chain 1"},
		{"no zygote", directChainState{}, "com.a.b",
			"setprop modavd.chain.stage 3; setprop modavd.chain.target com.a.b; setprop modavd.chain 1"},
		{"in line", directChainState{on: true, stage: "3", target: "com.a.b", zygote: "5", marker: "4"}, "com.a.b", ""},
		{"new list", directChainState{on: true, stage: "3", target: "com.a.b", zygote: "5", marker: "4"}, "com.c.d",
			"setprop modavd.chain.target com.c.d"},
		{"stage changed by hand", directChainState{on: true, stage: "1", target: "com.a.b"}, "com.a.b", "setprop modavd.chain.stage 3"},
		// on again in the same boot: the marker of the first time stays
		{"on again", directChainState{stage: "3", target: "com.a.b", zygote: "9", marker: "4"}, "com.a.b", "setprop modavd.chain 1"},
	} {
		if got := directChainScript(c.s, c.target); got != c.script {
			t.Errorf("%s: got %q, want %q", c.name, got, c.script)
		}
	}
}

func TestDirectChainReport(t *testing.T) {
	ark := []string{"com.hypergryph.arknights"}
	both := []string{"com.hypergryph.arknights", "com.hypergryph.arknights.bilibili"}
	const written = "实例 3 转译层直接链接名单已写进客体属性: %s（执行桥在这些游戏启动时读它，生效时 logcat 有 modavd_chain 的 enable 行）"
	set := func(target, zygote, marker, bridge string) directChainState {
		return directChainState{on: true, stage: "3", target: target, zygote: zygote, marker: marker, bridge: bridge}
	}
	long := "com." + strings.Repeat("a", 70)
	for _, c := range []struct {
		name        string
		want        []string
		before, now directChainState
		userSet     bool
		warn        bool
		msg         string
	}{
		{"nothing", nil, directChainState{}, directChainState{bridge: bridgeProp}, true, false, ""},
		{"default", both, directChainState{}, set(chainDefault, "20", "10", bridgeProp), false, false,
			fmt.Sprintf(written, "com.hypergryph.arknights、com.hypergryph.arknights.bilibili")},
		{"already set", ark, set("com.hypergryph.arknights", "20", "10", bridgeProp), set("com.hypergryph.arknights", "20", "10", bridgeProp),
			true, false, fmt.Sprintf(written, "com.hypergryph.arknights")},
		{"no marker (no zygote when set)", ark, directChainState{}, set("com.hypergryph.arknights", "20", "", bridgeProp), true, false,
			fmt.Sprintf(written, "com.hypergryph.arknights")},
		{"no zygote now", ark, directChainState{}, set("com.hypergryph.arknights", "", "10", bridgeProp), true, false,
			fmt.Sprintf(written, "com.hypergryph.arknights")},
		{"same zygote", ark, directChainState{}, set("com.hypergryph.arknights", "10", "10", bridgeProp), true, true,
			fmt.Sprintf(written, "com.hypergryph.arknights") + "；这次开机的 zygote 在总开关打开之前就起来了，下次开机才生效"},
		{"dropped", []string{long, "com.hypergryph.arknights"}, directChainState{}, set(long, "20", "10", bridgeProp), true, true,
			fmt.Sprintf(written, long) + "；属性放不下，没写进去的: com.hypergryph.arknights"},
		// a list whose names all are too long: a warning, not "cleared" and not silence
		{"all dropped", []string{"com." + strings.Repeat("b", 88)}, set("com.a.b", "", "", ""), directChainState{bridge: bridgeProp}, true, true,
			"实例 3 转译层直接链接名单一个都没写进去，属性放不下: com." + strings.Repeat("b", 88)},
		{"cleared", nil, set("com.a.b", "", "", ""), directChainState{target: "com.a.b", bridge: bridgeProp}, true, false,
			"实例 3 转译层直接链接: 名单已清空，之后启动的游戏都不链接"},
		{"not off", nil, set("com.a.b", "", "", ""), set("com.a.b", "", "", bridgeProp), true, true,
			"实例 3 转译层直接链接没关上：读回 modavd.chain=1"},
		{"not set", ark, directChainState{}, directChainState{bridge: bridgeProp}, false, true,
			"实例 3 转译层直接链接名单没设上：要的 com.hypergryph.arknights，读回 modavd.chain=无、modavd.chain.target=无"},
		{"other target", ark, directChainState{}, set("com.x.y", "2", "1", bridgeProp), false, true,
			"实例 3 转译层直接链接名单没设上：要的 com.hypergryph.arknights，读回 modavd.chain=1、modavd.chain.target=com.x.y"},
		{"stage not 3", ark, directChainState{}, directChainState{on: true, stage: "0", target: "com.hypergryph.arknights", bridge: bridgeProp},
			false, true, "实例 3 转译层直接链接名单没设上：要的 com.hypergryph.arknights，读回 modavd.chain=1、modavd.chain.target=com.hypergryph.arknights"},
		{"no bridge", ark, directChainState{}, set("com.hypergryph.arknights", "2", "1", ""), true, true,
			"实例 3 转译层直接链接名单（com.hypergryph.arknights）不起作用：实例没装执行桥（没有原生桥）"},
		// the default list on an instance started without the bridge: that was chosen, nothing to warn about
		{"default, no bridge", both, directChainState{}, set(chainDefault, "2", "1", "libndk_translation.so"), false, false, ""},
	} {
		warn, msg := directChainReport(3, c.want, c.before, c.now, c.userSet)
		if warn != c.warn || msg != c.msg {
			t.Errorf("%s: got %v %q, want %v %q", c.name, warn, msg, c.warn, c.msg)
		}
	}
}
