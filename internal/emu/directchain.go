package emu

import (
	"context"
	"fmt"
	"strings"

	"modavd/internal/avd"
	"modavd/internal/instsettings"
)

// Direct chaining per game (ModAVD/ModAVD#489). The execution bridge's chainer (ModAVD bridge/chain) lets the ARM
// translation layer's optimized code jump straight from block to block instead of through its table; for the games
// listed in ndk_direct_chain of the instance's modavd.toml (instsettings), Arknights by default (stage 3 ran to its home
// screen and on with clean counters, the cold start unchanged within the noise; the frame CPU of its home screen
// 11-12 % lower with the same change made by hand).
//
// The chainer reads properties at two times:
//   - modavd.chain (the master switch) when zygote starts: zygote installs it only when it is 1, and setting it later
//     does nothing until the next zygote start. So it is set before the zygote restart of the guest library fixes:
//     in earlyGuestFixes for a launched boot of an instance set up before, and in afterBoot's step before 0a for the
//     rest (the first boot of a new instance, an owed boot). A boot whose zygote does not restart after it (an adopted
//     instance, a fix that was not mounted) runs without it; the log says so.
//   - modavd.chain.stage and modavd.chain.target when an app's process starts (the shim's initialize). Every other
//     property (verify, window_mb, fastinv, fastpub, stats_sec, disable) stays unset, at the chainer's defaults.
//
// Properties are gone at the next boot, so every boot sets them. directChainZygoteProp, our own, holds the pid of the
// zygote that ran when modavd.chain was first set to 1 in this boot: while that zygote still runs, the chainer is not
// in it. An older bridge does not read any of these, and the manager cannot tell, so the log says the list was
// written: the chainer's own logcat lines (tag modavd_chain, install: and enable:) say what took effect.

const (
	directChainProp       = "modavd.chain"
	directChainStageProp  = "modavd.chain.stage"
	directChainTargetProp = "modavd.chain.target"
	directChainZygoteProp = "modavd.mgr.chain.zygote"
	// directChainStage: stage 3, linking (the chainer's own default is 0, counting only)
	directChainStage = "3"
	// directChainTargetMax: a non-ro property value holds at most 91 bytes
	directChainTargetMax = 91
)

// directChainProbe prints getprop and zygote64's pid (no root needed).
const directChainProbe = `getprop && echo "zygote64_pid=$(pidof zygote64)"`

// directChainState is what directChainProbe read.
type directChainState struct {
	on            bool   // modavd.chain is 1
	stage, target string // modavd.chain.stage, modavd.chain.target as set
	marker        string // directChainZygoteProp
	zygote        string // zygote64's pid, "" when not running
	bridge        string // ro.dalvik.vm.native.bridge
}

func readDirectChainState(out string) directChainState {
	var s directChainState
	for _, line := range outputLines(out) {
		if pid, ok := strings.CutPrefix(strings.TrimSpace(line), "zygote64_pid="); ok {
			if isDigits(pid) {
				s.zygote = pid
			}
			continue
		}
		name, value, ok := getpropLine(line)
		if !ok {
			continue
		}
		switch name {
		case directChainProp:
			s.on = value == "1"
		case directChainStageProp:
			s.stage = value
		case directChainTargetProp:
			s.target = value
		case directChainZygoteProp:
			s.marker = value
		case "ro.dalvik.vm.native.bridge":
			s.bridge = value
		}
	}
	return s
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

// directChainTargets is want as modavd.chain.target takes it: the names joined by commas, as many as fit into a
// property value in the order written; dropped are the rest.
func directChainTargets(want []string) (target string, kept, dropped []string) {
	for _, pkg := range want {
		next := pkg
		if target != "" {
			next = target + "," + pkg
		}
		if len(next) > directChainTargetMax {
			dropped = append(dropped, pkg)
			continue
		}
		target, kept = next, append(kept, pkg)
	}
	return target, kept, dropped
}

// directChainScript sets the properties from s to want: stage, target, the zygote marker (only the first time in a
// boot) and then the master switch; with no target, the switch off (a zygote that has the chainer then leaves every
// new process alone). target holds valid package names only (instsettings) and s.zygote digits only (or ""), so they
// go into the script as they are. "" when nothing changes.
func directChainScript(s directChainState, target string) string {
	if target == "" {
		if s.on {
			return "setprop " + directChainProp + " 0"
		}
		return ""
	}
	var cmds []string
	if s.stage != directChainStage {
		cmds = append(cmds, "setprop "+directChainStageProp+" "+directChainStage)
	}
	if s.target != target {
		cmds = append(cmds, "setprop "+directChainTargetProp+" "+target)
	}
	if !s.on {
		if s.marker == "" && s.zygote != "" {
			cmds = append(cmds, "setprop "+directChainZygoteProp+" "+s.zygote)
		}
		cmds = append(cmds, "setprop "+directChainProp+" 1")
	}
	return strings.Join(cmds, "; ")
}

// setDirectChain puts the properties in line with settings' ndk_direct_chain. Quiet: reportDirectChain reads them
// back and logs. before is what was set until this call (zero when it could not be read).
func (m *Manager) setDirectChain(ctx context.Context, inst *avd.Instance, settings instsettings.Settings) (before directChainState) {
	if !bridgeGuestSupported(inst.Config) {
		return before // a native ARM64 guest has no translation layer
	}
	i := inst.Index
	res := m.shell(ctx, i, directChainProbe, 0)
	if res.Code != 0 {
		m.Log.Debugf("实例 %d 直接链接: 读不了客体属性: %s", i, orText(tail(res.Out, 200), fmt.Sprintf("退出码 %d", res.Code)))
		return before
	}
	before = readDirectChainState(res.Out)
	target, _, _ := directChainTargets(settings.NDKDirectChain)
	if script := directChainScript(before, target); script != "" {
		if r := m.su(ctx, i, script, 0); r.Code != 0 {
			m.Log.Debugf("实例 %d 直接链接: 设属性失败: %s", i, orText(tail(r.Out, 200), fmt.Sprintf("退出码 %d", r.Code)))
		}
	}
	return before
}

// reportDirectChain reads the properties back after the guest library fixes (and their zygote restart) and logs what
// came of setDirectChain; before is what that call found.
func (m *Manager) reportDirectChain(ctx context.Context, inst *avd.Instance, settings instsettings.Settings, before directChainState) {
	if !bridgeGuestSupported(inst.Config) {
		return
	}
	i := inst.Index
	want := settings.NDKDirectChain
	res := m.shell(ctx, i, directChainProbe, 0)
	if res.Code != 0 {
		detail := orText(tail(res.Out, 200), fmt.Sprintf("退出码 %d", res.Code))
		if len(want) > 0 {
			m.Log.Warnf("实例 %d 转译层直接链接名单读不回客体属性，没确认: %s", i, detail)
		} else {
			// an empty list is one somebody wrote (the default is not empty): on an instance that was already running,
			// the switch an earlier start of this boot set may still be 1 (as setupNoSigsegv warns for its list)
			m.Log.Warnf("实例 %d 转译层直接链接名单设成了空，但读不了客体属性，没确认这次开机早先打开的有没有关上: %s", i, detail)
		}
		return
	}
	now := readDirectChainState(res.Out)
	if target, _, _ := directChainTargets(want); target == "" && now.on {
		// The list is empty and the switch an earlier start of this boot set is still on: setDirectChain could not
		// read the guest (so it wrote nothing) or its write did not take. Turn it off here once and read it back; a
		// switch still on after that is the warning below.
		before.on = true
		if r := m.su(ctx, i, directChainScript(now, ""), 0); r.Code != 0 {
			m.Log.Debugf("实例 %d 直接链接: 关总开关失败: %s", i, orText(tail(r.Out, 200), fmt.Sprintf("退出码 %d", r.Code)))
		} else if again := m.shell(ctx, i, directChainProbe, 0); again.Code == 0 {
			now = readDirectChainState(again.Out)
		}
	}
	userSet := settings.Source(instsettings.KeyNDKDirectChain) != instsettings.Auto
	if warn, msg := directChainReport(i, want, before, now, userSet); msg != "" {
		if warn {
			m.Log.Warnf("%s", msg)
		} else {
			m.Log.Infof("%s", msg)
		}
	}
}

// directChainReport judges the properties read back (now) against want; before is what was set until this start's
// setDirectChain. No message when nothing is wanted and nothing was on, nor for the auto list on an instance
// without the execution bridge (`start --no-bridge` chose that). The message says the list was written, never that
// the games run chained: only a bridge with the chainer does that, and its logcat lines are the proof.
func directChainReport(i int, want []string, before, now directChainState, userSet bool) (warn bool, msg string) {
	target, kept, dropped := directChainTargets(want)
	if target == "" {
		if now.on {
			return true, fmt.Sprintf("实例 %d 转译层直接链接没关上：读回 %s=1", i, directChainProp)
		}
		if len(dropped) > 0 {
			// names were written and not one of them fits: nothing is chained, which is not "cleared"
			return true, fmt.Sprintf("实例 %d 转译层直接链接名单一个都没写进去，属性放不下: %s", i, pkgsText(dropped))
		}
		if before.on {
			return false, fmt.Sprintf("实例 %d 转译层直接链接: 名单已清空，之后启动的游戏都不链接", i)
		}
		return false, ""
	}
	if !now.on || now.stage != directChainStage || now.target != target {
		return true, fmt.Sprintf("实例 %d 转译层直接链接名单没设上：要的 %s，读回 %s=%s、%s=%s", i, pkgsText(kept),
			directChainProp, orText(boolText(now.on), "无"), directChainTargetProp, orText(now.target, "无"))
	}
	if now.bridge != bridgeProp {
		if !userSet {
			return false, ""
		}
		return true, fmt.Sprintf("实例 %d 转译层直接链接名单（%s）不起作用：实例没装执行桥（%s）", i, pkgsText(kept),
			orText(now.bridge, "没有原生桥"))
	}
	var notes []string
	if len(dropped) > 0 {
		warn = true
		notes = append(notes, fmt.Sprintf("属性放不下，没写进去的: %s", pkgsText(dropped)))
	}
	if now.zygote != "" && now.marker == now.zygote {
		// this zygote ran before the switch was set: the chainer is not in it
		warn = true
		notes = append(notes, "这次开机的 zygote 在总开关打开之前就起来了，下次开机才生效")
	}
	msg = fmt.Sprintf("实例 %d 转译层直接链接名单已写进客体属性: %s（执行桥在这些游戏启动时读它，生效时 logcat 有 modavd_chain 的 enable 行）",
		i, pkgsText(kept))
	if len(notes) > 0 {
		msg += "；" + strings.Join(notes, "；")
	}
	return warn, msg
}

// boolText is "1" for on and "" for off, as a getprop of an unset or other value reads to us.
func boolText(on bool) string {
	if on {
		return "1"
	}
	return ""
}
