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

// The tests of setDirectChain and reportDirectChain as a whole. Windows only: the root with its fake adb server
// (portPlanRoot) is. What they decide is in the functions directchain_test.go tests on every host.

// A start's direct chaining against a guest answered in this process: setDirectChain, then reportDirectChain, as
// afterBoot runs them. probes are the outputs of directChainProbe in turn (out, exit code), every su script is
// recorded. It returns the scripts and the lines of the log about it, any level but debug.
func runDirectChain(t *testing.T, settings instsettings.Settings, probes [][2]string) (scripts, msgs []string) {
	t.Helper()
	r, _ := portPlanRoot(t)
	logs := &allLines{}
	m := New(r, logx.New(logs.sink))
	n := 0
	m.ADB.Exec = func(_ context.Context, args []string, stdout, _ io.Writer) int {
		cmd := args[len(args)-1]
		switch {
		case cmd == directChainProbe:
			if n >= len(probes) {
				t.Errorf("probe #%d: not expected", n+1)
				return 1
			}
			p := probes[n]
			n++
			fmt.Fprint(stdout, p[0])
			if p[1] != "" {
				return 1
			}
		case strings.HasPrefix(cmd, "su 0 "):
			scripts = append(scripts, cmd)
		}
		return 0
	}
	inst := &avd.Instance{Index: 2, Name: "mas_2", Config: avd.NewIni()}
	before := m.setDirectChain(context.Background(), inst, settings)
	m.reportDirectChain(context.Background(), inst, settings, before)
	if n != len(probes) {
		t.Errorf("%d probes, want %d", n, len(probes))
	}
	for _, l := range logs.lines {
		if strings.Contains(l, "转译层直接链接") { // not the debug lines
			msgs = append(msgs, l)
		}
	}
	return scripts, msgs
}

const chainBridge = "[ro.dalvik.vm.native.bridge]: [libmodavd_bridge.so]\n"

// directChainOff is the settings of MODAVD_NDK_DIRECT_CHAIN=0: the list set empty.
func directChainOff(t *testing.T) instsettings.Settings {
	t.Helper()
	settings, warns := instsettings.Load(t.TempDir(), func(k string) string {
		if k == instsettings.NDKDirectChainEnv {
			return "0"
		}
		return ""
	})
	if len(warns) != 0 || settings.NDKDirectChain != nil {
		t.Fatalf("settings %q %q", settings.NDKDirectChain, warns)
	}
	return settings
}

// The default list on a fresh boot: stage, target, the zygote marker, then the master switch, in one root script; the
// zygote restarted afterwards (a new pid), so the log says written, without a "next boot".
func TestDirectChainDefault(t *testing.T) {
	scripts, msgs := runDirectChain(t, instsettings.Defaults(), [][2]string{
		{chainBridge + "zygote64_pid=812\n", ""},
		{chainBridge + "[modavd.chain]: [1]\n[modavd.chain.stage]: [3]\n[modavd.chain.target]: [" + chainDefault + "]\n" +
			"[modavd.mgr.chain.zygote]: [812]\nzygote64_pid=1544\n", ""},
	})
	want := "su 0 sh -c 'setprop modavd.chain.stage 3; setprop modavd.chain.target " + chainDefault +
		"; setprop modavd.mgr.chain.zygote 812; setprop modavd.chain 1'"
	if !reflect.DeepEqual(scripts, []string{want}) {
		t.Errorf("scripts %q", scripts)
	}
	if len(msgs) != 1 || !strings.Contains(msgs[0], "名单已写进客体属性: com.hypergryph.arknights、com.hypergryph.arknights.bilibili") ||
		strings.Contains(msgs[0], "下次开机") {
		t.Errorf("log %q", msgs)
	}
}

// Set before (earlyGuestFixes) and the same zygote still runs: nothing to write, and the log says the next boot.
func TestDirectChainZygoteNotRestarted(t *testing.T) {
	set := chainBridge + "[modavd.chain]: [1]\n[modavd.chain.stage]: [3]\n[modavd.chain.target]: [" + chainDefault + "]\n" +
		"[modavd.mgr.chain.zygote]: [812]\nzygote64_pid=812\n"
	scripts, msgs := runDirectChain(t, instsettings.Defaults(), [][2]string{{set, ""}, {set, ""}})
	if len(scripts) != 0 {
		t.Errorf("scripts %q", scripts)
	}
	if len(msgs) != 1 || !strings.Contains(msgs[0], "下次开机才生效") {
		t.Errorf("log %q", msgs)
	}
}

// An empty list on a boot that has nothing set: not one modavd.chain* property is written, and nothing is logged.
func TestDirectChainEmptyListSetsNothing(t *testing.T) {
	fresh := chainBridge + "zygote64_pid=812\n"
	scripts, msgs := runDirectChain(t, directChainOff(t), [][2]string{{fresh, ""}, {fresh, ""}})
	if len(scripts) != 0 || len(msgs) != 0 {
		t.Errorf("scripts %q, log %q", scripts, msgs)
	}
}

// An empty list turns the switch off; a failed read-back is not confirmed, least of all as cleared.
func TestDirectChainCleared(t *testing.T) {
	on := chainBridge + "[modavd.chain]: [1]\n[modavd.chain.target]: [com.hypergryph.arknights]\nzygote64_pid=9\n"
	scripts, msgs := runDirectChain(t, directChainOff(t), [][2]string{
		{on, ""},
		{chainBridge + "[modavd.chain]: [0]\n[modavd.chain.target]: [com.hypergryph.arknights]\nzygote64_pid=9\n", ""},
	})
	if !reflect.DeepEqual(scripts, []string{"su 0 sh -c 'setprop modavd.chain 0'"}) {
		t.Errorf("scripts %q", scripts)
	}
	if len(msgs) != 1 || !strings.Contains(msgs[0], "名单已清空") {
		t.Errorf("log %q", msgs)
	}
	_, msgs = runDirectChain(t, instsettings.Defaults(), [][2]string{{"", "fails"}, {"", "fails"}})
	if len(msgs) != 1 || !strings.Contains(msgs[0], "读不回客体属性，没确认") {
		t.Errorf("log %q", msgs)
	}
	// the list set empty and a guest that cannot be read: what an earlier start of this boot set may still be on
	scripts, msgs = runDirectChain(t, directChainOff(t), [][2]string{{"", "fails"}, {"", "fails"}})
	if len(scripts) != 0 || len(msgs) != 1 || !strings.Contains(msgs[0], "名单设成了空，但读不了客体属性，没确认") {
		t.Errorf("scripts %q, log %q", scripts, msgs)
	}
}

// The list set empty, the first read fails (nothing written) and the read-back finds the switch an earlier start of
// this boot set still on: it is turned off there and confirmed, not only warned about.
func TestDirectChainClearedAfterFailedRead(t *testing.T) {
	on := chainBridge + "[modavd.chain]: [1]\n[modavd.chain.target]: [com.hypergryph.arknights]\nzygote64_pid=9\n"
	off := chainBridge + "[modavd.chain]: [0]\n[modavd.chain.target]: [com.hypergryph.arknights]\nzygote64_pid=9\n"
	scripts, msgs := runDirectChain(t, directChainOff(t), [][2]string{{"", "fails"}, {on, ""}, {off, ""}})
	if !reflect.DeepEqual(scripts, []string{"su 0 sh -c 'setprop modavd.chain 0'"}) {
		t.Errorf("scripts %q", scripts)
	}
	if len(msgs) != 1 || !strings.Contains(msgs[0], "名单已清空") {
		t.Errorf("log %q", msgs)
	}
	// the switch stays on after that: the warning, not "cleared"
	scripts, msgs = runDirectChain(t, directChainOff(t), [][2]string{{"", "fails"}, {on, ""}, {on, ""}})
	if len(scripts) != 1 || len(msgs) != 1 || !strings.Contains(msgs[0], "没关上") {
		t.Errorf("scripts %q, log %q", scripts, msgs)
	}
}
