package emu

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"modavd/internal/avd"
	"modavd/internal/instsettings"
)

// Which games the execution bridge is for (ModAVD/ModAVD#506). The bridge's companion library decides per app process,
// when it starts, whether it is one of its games; every other app runs as without the bridge. It has three sources, the
// first one set decides (ModAVD bridge/companion gate_list.h):
//   - modavd.gate.target set (non-empty): that list replaces everything. For troubleshooting by hand; never touched here.
//   - modavd.gate.managed = 1: only gateOnPrefix + <package> = 1 is on the list, one property per package (a property
//     name has no 91-byte limit, a value has).
//   - neither: the list built into the library.
//
// The manager decides with the second from bridge_games of the instance's modavd.toml (instsettings): auto is the
// version's recommended list, a list written there replaces it, [] is none. Properties are gone at the next boot, so
// every boot sets them, on an instance with the bridge only; one left at 1 by an earlier start of this boot whose list
// had it is set to 0. An app started before this step keeps what it got. An older bridge does not read these
// properties (it goes by its built-in list), and the manager cannot tell, so the log says the list was written, not
// that it took effect: the bridge's own logcat line (gate: … source=managed) says that.

const (
	gateManagedProp = "modavd.gate.managed"
	gateOnPrefix    = "modavd.gate.on."
	gateTargetProp  = "modavd.gate.target"
)

// bridgeGamesState is what `getprop` says about the bridge's list.
type bridgeGamesState struct {
	managed string   // modavd.gate.managed as set
	on      []string // the packages whose gateOnPrefix property is 1, sorted
	target  string   // modavd.gate.target as set
	bridge  string   // ro.dalvik.vm.native.bridge
}

func readBridgeGamesState(out string) bridgeGamesState {
	var s bridgeGamesState
	for _, line := range outputLines(out) {
		name, value, ok := getpropLine(line)
		if !ok {
			continue
		}
		switch {
		case name == "ro.dalvik.vm.native.bridge":
			s.bridge = value
		case name == gateManagedProp:
			s.managed = value
		case name == gateTargetProp:
			s.target = value
		case strings.HasPrefix(name, gateOnPrefix) && value == "1":
			if pkg := strings.TrimPrefix(name, gateOnPrefix); instsettings.ValidPackage(pkg) {
				s.on = append(s.on, pkg)
			}
		}
	}
	slices.Sort(s.on)
	return s
}

// bridgeGamesScript sets the properties from s to want: 1 for those wanted and not on, 0 for those on and not wanted,
// and modavd.gate.managed = 1 last, so that the bridge goes by the per-package properties only once they are in place.
// "" when nothing changes. want holds valid package names only (instsettings), so they go into the script as they are.
// The commands are chained with &&: when one fails the rest do not run, so the switch is not turned on over a list
// that is only half there (the bridge then keeps to its built-in list) and su's exit code says so. For a guest where
// the switch is not 1 yet (a cold start); where it is, switchBridgeGames.
func bridgeGamesScript(s bridgeGamesState, want []string) string {
	var cmds []string
	for _, pkg := range want {
		if !slices.Contains(s.on, pkg) {
			cmds = append(cmds, "setprop "+gateOnPrefix+pkg+" 1")
		}
	}
	for _, pkg := range s.on {
		if !slices.Contains(want, pkg) {
			cmds = append(cmds, "setprop "+gateOnPrefix+pkg+" 0")
		}
	}
	if s.managed != "1" {
		cmds = append(cmds, "setprop "+gateManagedProp+" 1")
	}
	return strings.Join(cmds, " && ")
}

// bridgeGamesOff is the commands that set to 0 the packages on in s and not in want; bridgeGamesOn those that set to 1
// the packages in want and not on in s. Used, in this order, on a guest where modavd.gate.managed is 1 already.
func bridgeGamesOff(s bridgeGamesState, want []string) []string {
	var cmds []string
	for _, pkg := range s.on {
		if !slices.Contains(want, pkg) {
			cmds = append(cmds, "setprop "+gateOnPrefix+pkg+" 0")
		}
	}
	return cmds
}

func bridgeGamesOn(s bridgeGamesState, want []string) []string {
	var cmds []string
	for _, pkg := range want {
		if !slices.Contains(s.on, pkg) {
			cmds = append(cmds, "setprop "+gateOnPrefix+pkg+" 1")
		}
	}
	return cmds
}

// switchBridgeGames changes the list on a guest where modavd.gate.managed is 1 already (an instance taken over while it
// runs, or started again in the same boot): the bridge goes by the per-package properties from the first write, so
// writing all of them in one script could stop half way with the old list and the new one both on (A+B). It sets the
// packages that go to 0 first and reads them back, and only once none is left on sets the new ones to 1 and reads
// back again: a step that fails leaves a part of the old list or a part of the new, never both. A write that fails or a
// read-back that is not what was written is tried again once (once in all, not once per step); after that the warning
// says what the guest has now, as read back. A read-back that fails is not confirmed, and the log says so.
// It returns the state read back last and whether to go on to the report.
func (m *Manager) switchBridgeGames(ctx context.Context, i int, s bridgeGamesState, want []string) (bridgeGamesState, bool) {
	retried := false
	for _, step := range []func(bridgeGamesState, []string) []string{bridgeGamesOff, bridgeGamesOn} {
		for {
			cmds := step(s, want)
			if len(cmds) == 0 {
				break
			}
			w := m.su(ctx, i, strings.Join(cmds, " && "), 0)
			r := m.shell(ctx, i, "getprop", 0)
			if r.Code != 0 {
				m.Log.Warnf("实例 %d 执行桥游戏名单改到一半读不回客体属性，没确认客体里现在生效的是哪些: %s", i, orText(tail(r.Out, 200), fmt.Sprintf("退出码 %d", r.Code)))
				return s, false
			}
			s = readBridgeGamesState(r.Out)
			if len(step(s, want)) == 0 && s.managed == "1" {
				break
			}
			if !retried {
				retried = true
				continue
			}
			if w.Code != 0 {
				m.Log.Warnf("实例 %d 执行桥游戏名单没改完（实例在运行，试了两次）: %s；要的 %s，读回 %s=%s、客体里现在名单里的 %s", i,
					orText(tail(w.Out, 200), fmt.Sprintf("退出码 %d", w.Code)), pkgsText(want), gateManagedProp, orText(s.managed, "无"), pkgsText(s.on))
			} else {
				m.Log.Warnf("实例 %d 执行桥游戏名单没改完（实例在运行，试了两次，写了但读回不对）：要的 %s，读回 %s=%s、客体里现在名单里的 %s", i,
					pkgsText(want), gateManagedProp, orText(s.managed, "无"), pkgsText(s.on))
			}
			return s, false
		}
	}
	return s, true
}

// setupBridgeGames puts the properties in line with settings' bridge_games and logs what came of it.
func (m *Manager) setupBridgeGames(ctx context.Context, inst *avd.Instance, settings instsettings.Settings) {
	if !bridgeGuestSupported(inst.Config) {
		return // a native ARM64 guest has no translation layer and no bridge
	}
	i := inst.Index
	want := settings.BridgeGames
	userSet := settings.Source(instsettings.KeyBridgeGames) != instsettings.Auto
	res := m.shell(ctx, i, "getprop", 0)
	if res.Code != 0 {
		m.Log.Warnf("实例 %d 执行桥游戏名单没设上（读不了客体属性）: %s", i, orText(tail(res.Out, 200), fmt.Sprintf("退出码 %d", res.Code)))
		return
	}
	s := readBridgeGamesState(res.Out)
	if s.bridge != bridgeProp {
		// nothing to set: no bridge reads it. The auto list on such an instance was chosen (`start --no-bridge`); a list
		// somebody wrote is worth a word
		if userSet && len(want) > 0 {
			m.Log.Warnf("实例 %d 执行桥游戏名单（%s）不起作用：实例没装执行桥（%s）", i, pkgsText(want), orText(s.bridge, "没有原生桥"))
		}
		return
	}
	if s.managed == "1" {
		// the switch is on already: the list is changed in two steps, see switchBridgeGames
		var ok bool
		if s, ok = m.switchBridgeGames(ctx, i, s, want); !ok {
			return
		}
	} else if script := bridgeGamesScript(s, want); script != "" {
		if r := m.su(ctx, i, script, 0); r.Code != 0 {
			m.Log.Warnf("实例 %d 执行桥游戏名单没设上: %s", i, orText(tail(r.Out, 200), fmt.Sprintf("退出码 %d", r.Code)))
			return
		}
		// read back: an output that cannot be read is no proof of anything
		r := m.shell(ctx, i, "getprop", 0)
		if r.Code != 0 {
			m.Log.Warnf("实例 %d 执行桥游戏名单写了但读不回客体属性，没确认: %s", i, orText(tail(r.Out, 200), fmt.Sprintf("退出码 %d", r.Code)))
			return
		}
		s = readBridgeGamesState(r.Out)
	}
	if warn, msg := bridgeGamesReport(i, want, settings.Describe(instsettings.KeyBridgeGames), s); warn {
		m.Log.Warnf("%s", msg)
	} else {
		m.Log.Infof("%s", msg)
	}
}

// bridgeGamesReport judges the properties read back (now, on an instance with the bridge) against want; desc is the
// switch as the settings summary words it ("auto（…）", "固定为 …（…）"). The message says the list was written, never
// that the bridge goes by it: an older bridge does not read the properties, and the bridge's logcat line is the proof.
func bridgeGamesReport(i int, want []string, desc string, now bridgeGamesState) (warn bool, msg string) {
	if now.managed != "1" || !slices.Equal(slices.Sorted(slices.Values(want)), now.on) {
		return true, fmt.Sprintf("实例 %d 执行桥游戏名单没设上：要的 %s，读回 %s=%s、名单里的 %s", i, pkgsText(want),
			gateManagedProp, orText(now.managed, "无"), pkgsText(now.on))
	}
	if now.target != "" {
		// set by hand for troubleshooting: it wins over the list, so nothing on how the list would show in logcat. One
		// format string of its own, not a tail glued to the lines below: a message is translated by the key it was made
		// from (i18n), and one made of two is matched by neither
		return true, fmt.Sprintf("实例 %d 执行桥游戏名单已写进客体属性: %s；但设了 %s（排障用），执行桥这时按它、不按这个名单", i, desc, gateTargetProp)
	}
	if len(want) == 0 {
		// no listed process, so no gate: line either; still "if the bridge reads them", as for a list with games
		return false, fmt.Sprintf("实例 %d 执行桥游戏名单已写进客体属性: %s（名单是空的：执行桥认这些属性的话，之后启动的应用都不走执行桥）", i, desc)
	}
	return false, fmt.Sprintf("实例 %d 执行桥游戏名单已写进客体属性: %s（执行桥在游戏进程启动时读它，生效时 logcat 有 source=managed 的 gate: 行）", i, desc)
}
