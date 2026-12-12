package emu

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
)

// What setupNoSigsegv decides, on every host; setupNoSigsegv as a whole is in nosigsegv_windows_test.go.

func TestNoSigsegvState(t *testing.T) {
	out := strings.Join([]string{
		"[dalvik.vm.isa.arm64.variant]: [generic]",
		"[modavd.ndk.nosigsegv.com.hypergryph.arknights]: [1]",
		"[modavd.ndk.nosigsegv.com.b.c]: [0]",  // set off by an earlier start
		"[modavd.ndk.nosigsegv.com.a.b]: [1]",  // sorted
		"[modavd.ndk.nosigsegv.bad;x]: [1]",    // not a package name: not ours
		"[modavd.ndk.nosigsegv.com.d.e]: [11]", // only 1 counts, as in the shim
		"[ro.dalvik.vm.native.bridge]: [libmodavd_bridge.so]",
		"[ro.ndk_translation.flags]: [accurate-sigsegv]",
		"garbage",
		"[unterminated]: [x",
	}, "\r\n")
	on, bridge := noSigsegvState(out)
	if !reflect.DeepEqual(on, []string{"com.a.b", "com.hypergryph.arknights"}) || bridge != "libmodavd_bridge.so" {
		t.Fatalf("got %q %q", on, bridge)
	}
	if on, bridge := noSigsegvState(""); on != nil || bridge != "" {
		t.Fatalf("empty: %q %q", on, bridge)
	}
}

func TestNoSigsegvScript(t *testing.T) {
	for _, c := range []struct {
		on, want []string
		script   string
	}{
		{nil, nil, ""},
		{[]string{"com.a.b"}, []string{"com.a.b"}, ""},
		{nil, []string{"com.hypergryph.arknights"}, "setprop modavd.ndk.nosigsegv.com.hypergryph.arknights 1"},
		{[]string{"com.a.b", "com.c.d"}, nil, "setprop modavd.ndk.nosigsegv.com.a.b 0; setprop modavd.ndk.nosigsegv.com.c.d 0"},
		{[]string{"com.a.b", "com.c.d"}, []string{"com.e.f", "com.c.d"},
			"setprop modavd.ndk.nosigsegv.com.a.b 0; setprop modavd.ndk.nosigsegv.com.e.f 1"},
	} {
		if got := noSigsegvScript(c.on, c.want); got != c.script {
			t.Errorf("noSigsegvScript(%q, %q) = %q, want %q", c.on, c.want, got, c.script)
		}
	}
}

func TestNoSigsegvReport(t *testing.T) {
	ark := []string{"com.hypergryph.arknights"}
	both := []string{"com.hypergryph.arknights", "com.hypergryph.arknights.bilibili"}
	const written = "实例 3 转译层 accurate-sigsegv 名单已写进客体属性: %s（执行桥在这些游戏启动时读它，生效时 logcat 有 ModAvdNB 的 nosigsegv 行）"
	for _, c := range []struct {
		name             string
		want, before, on []string
		bridge           string
		userSet          bool
		warn             bool
		msg              string
	}{
		{"nothing", nil, nil, nil, bridgeProp, true, false, ""},
		{"nothing, no bridge", nil, nil, nil, "", true, false, ""},
		// written, never "taken effect": an older shim of the same name does not read the properties
		{"set", ark, nil, ark, bridgeProp, true, false, fmt.Sprintf(written, "com.hypergryph.arknights")},
		{"default list", both, nil, both, bridgeProp, false, false,
			fmt.Sprintf(written, "com.hypergryph.arknights、com.hypergryph.arknights.bilibili")},
		{"already set", ark, ark, ark, bridgeProp, true, false, fmt.Sprintf(written, "com.hypergryph.arknights")},
		{"order of the file", []string{"com.z.z", "com.a.a"}, nil, []string{"com.a.a", "com.z.z"}, bridgeProp, true, false,
			fmt.Sprintf(written, "com.z.z、com.a.a")},
		{"cleared", nil, ark, nil, bridgeProp, true, false, "实例 3 转译层 accurate-sigsegv: 名单已清空，之后启动的应用都照常开着"},
		{"not read back", ark, nil, nil, bridgeProp, true, true, "实例 3 转译层 accurate-sigsegv 名单没设上：要关的 com.hypergryph.arknights，读回 无"},
		{"default not read back", both, nil, nil, bridgeProp, false, true,
			"实例 3 转译层 accurate-sigsegv 名单没设上：要关的 com.hypergryph.arknights、com.hypergryph.arknights.bilibili，读回 无"},
		{"one left on", nil, ark, ark, bridgeProp, true, true, "实例 3 转译层 accurate-sigsegv 名单没设上：要关的 无，读回 com.hypergryph.arknights"},
		{"no bridge", ark, nil, ark, "", true, true, "实例 3 转译层 accurate-sigsegv 名单（com.hypergryph.arknights）不起作用：实例没装执行桥（没有原生桥）"},
		{"stock translator", ark, nil, ark, "libndk_translation.so", true, true,
			"实例 3 转译层 accurate-sigsegv 名单（com.hypergryph.arknights）不起作用：实例没装执行桥（libndk_translation.so）"},
		// the default list on an instance started without the bridge: that was chosen, nothing to warn about
		{"default, no bridge", both, nil, both, "", false, false, ""},
		{"default, stock translator", both, nil, both, "libndk_translation.so", false, false, ""},
	} {
		warn, msg := noSigsegvReport(3, c.want, c.before, c.on, c.bridge, c.userSet)
		if warn != c.warn || msg != c.msg {
			t.Errorf("%s: got %v %q, want %v %q", c.name, warn, msg, c.warn, c.msg)
		}
	}
}
