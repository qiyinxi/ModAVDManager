package emu

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"modavd/internal/adb"
	"modavd/internal/avd"
	"modavd/internal/guest"
	"modavd/internal/guestpatch"
	"modavd/internal/host"
	"modavd/internal/instsettings"
)

// The guest library fixes written into the instance's own overlay (ModAVD/ModAVD#520). Mounting them (guestfix.go)
// costs every boot a zygote restart, and init starts the second zygote no sooner than 5 s after the first
// (restart_period): about 3 s more per boot (12-11, a 4-core instance: 28.0 -> 24.7 s headless, 29.8 -> 26.6 s with
// the window together with -no-boot-anim). An instance with the execution bridge (the default for x86_64 guests)
// boots with a writable system image: /system and /vendor are overlays whose upper directories live in the instance's
// own system.img.qcow2. After a boot that mounted the fixes, libfix.sh bake writes the same patched files there; the
// next boots find the image's files patched (IMAGE_PATCHED) and neither mount nor restart.
//
//   - Only where the instance has the bridge's boot marker and both its overlays are recorded in
//     modavd-bridge-backings.json: their SHA-256s make the image id the guest's record keeps with each file. A start
//     on another base image is refused there already (prepareBridgeBackings); should one get through, libfix.sh mount
//     finds the id changed and takes our files away (unbake).
//   - A fix that changes (a manager update, ndk_table_patch switched) is found by mount (BAKED_OLD), mounted over the
//     old one with the restart, and bake rewrites the file after that boot. When this host has no copy of the new
//     fix, the guest library can not be pulled to make one (it is the old fix now): that one is unbaked, and the next
//     boot, with the image's own file again, makes and mounts it as on a new instance.
//   - modavd.toml's guest.bake_lib_patches = false, or a fix switched off there (gfx_watchdog_patch): our files are
//     deleted from the upper directory (unbake). That boot still runs them (it has them open); the next one is the
//     image's own, with the mount and restart as before for what is still switched on.
//   - Nothing is baked in a boot that only adopts a running instance, nor while another modavd holds the bridge lock.
//   - Direct chaining (directchain.go) needs its master switch set before zygote starts, which the restart gave it.
//     With the fixes baked there is no restart, so the switch goes into the overlay too: an init script
//     (chainSwitchRC) that sets modavd.chain=1 at post-fs-data, before the first zygote. It is baked while
//     ndk_direct_chain names a game and unbaked when the list is empty or baking is off; the boot where the list
//     changes runs without it (directChainReport says so), the next one with it.
//
// Taking the bridge off (modavd-bridge.ps1 uninstall) ends the writable boots: the overlays, and our files in them,
// are no longer used. Should the bridge come back, the records come back with them and mount checks them again.

// bakeImageID is the id of the base images of i's overlays: the start of the recorded SHA-256 of system.img and
// vendor.img ("" without both).
func bakeImageID(dir string) string {
	data, err := os.ReadFile(filepath.Join(dir, bridgeBackingFile))
	if err != nil {
		return ""
	}
	var proofs map[string]backingProof
	if json.Unmarshal(data, &proofs) != nil {
		return ""
	}
	var ids []string
	for _, name := range []string{"system.img", "vendor.img"} {
		sum := proofs[name].SHA256
		if !isSHA256Hex(sum) {
			return ""
		}
		ids = append(ids, sum[:16])
	}
	return strings.Join(ids, "-")
}

// bakeWritable: i boots with a writable system image (the bridge's boot marker).
func bakeWritable(dir string) bool { return regularFile(filepath.Join(dir, bridgeMarkerName)) }

// libFixImageArg is libfix.sh's image=<id> argument, "" without an id.
func libFixImageArg(id string) string {
	if id == "" {
		return ""
	}
	return " image=" + id
}

// libFixBakeCommand runs `libfix.sh unbake` for the targets in unbake and then `libfix.sh bake` for profiles, as root,
// in one adb call; either part is left out when it has nothing.
func libFixBakeCommand(remote, image string, profiles []guestpatch.Profile, unbake []string) string {
	var parts []string
	if len(unbake) > 0 {
		parts = append(parts, "su 0 sh "+remote+" unbake "+strings.Join(unbake, " "))
	}
	if len(profiles) > 0 {
		var b strings.Builder
		b.WriteString("su 0 sh " + remote + " bake" + libFixImageArg(image))
		for _, p := range profiles {
			for _, a := range []string{p.GuestPath, p.CachePath, p.OrigSHA256, p.FixSHA256} {
				b.WriteString(" " + a)
			}
		}
		parts = append(parts, b.String())
	}
	return strings.Join(parts, "; ")
}

// bakePlan is what one boot does about the overlay: the profiles to bake and the targets to unbake. profiles are this
// boot's fixes (guestLibFixes); every target any fix of the ABI may have is unbaked when baking is switched off, the
// ones no fix of this boot has otherwise.
func bakePlan(abi string, profiles []guestpatch.Profile, on bool) (bake []guestpatch.Profile, unbake []string) {
	used := map[string]bool{}
	if on {
		bake = profiles
		for _, p := range profiles {
			used[p.GuestPath] = true
		}
	}
	seen := map[string]bool{}
	for _, p := range guestpatch.AllForABI(abi) {
		if !used[p.GuestPath] && !seen[p.GuestPath] {
			seen[p.GuestPath] = true
			unbake = append(unbake, p.GuestPath)
		}
	}
	return bake, unbake
}

// chainSwitchRC is the init script baked for direct chaining's master switch, chainSwitchProfile its entry for
// libfix.sh bake: no original in the image ("-"), the cache written by the bake command itself.
const chainSwitchRC = "# ModAVD: the master switch of direct chaining, set before the first zygote (ModAVD/ModAVD#520)\n" +
	"on post-fs-data\n    setprop " + directChainProp + " 1\n"

var chainSwitchProfile = guestpatch.Profile{
	Name:       "转译层直接链接总开关（开机脚本）",
	GuestPath:  "/system/etc/init/modavd-chain.rc",
	CachePath:  "/data/local/tmp/modavd-chain.rc",
	OrigSHA256: "-",
	FixSHA256:  sha256Hex([]byte(chainSwitchRC)),
}

// chainSwitchPlan adds direct chaining's switch to bakePlan's result: baked with the fixes while ndk_direct_chain has a
// target that fits, unbaked otherwise. Nothing for a guest without the translation layer (ARM64).
func chainSwitchPlan(abi string, bake []guestpatch.Profile, unbake []string, on bool, chain []string) ([]guestpatch.Profile, []string) {
	if len(guestpatch.AllForABI(abi)) == 0 {
		return bake, unbake
	}
	if target, _, _ := directChainTargets(chain); on && target != "" {
		return append(bake, chainSwitchProfile), unbake
	}
	return bake, append(unbake, chainSwitchProfile.GuestPath)
}

// sha256Hex is the hex SHA-256 of b.
func sha256Hex(b []byte) string { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }

// chainSwitchWrite is the shell command that writes chainSwitchRC to its cache (no % or ' in it).
func chainSwitchWrite() string {
	return "printf '" + strings.ReplaceAll(chainSwitchRC, "\n", `\n`) + "' > " + chainSwitchProfile.CachePath
}

// bakeGuestFixes is afterBoot's step after the guest library fixes: on a writable instance, write this boot's fixes
// into the overlay, and take away the ones not wanted any more (see above). Results only go to the log.
func (m *Manager) bakeGuestFixes(ctx context.Context, inst *avd.Instance, settings instsettings.Settings, mode bootSetup) {
	if !bakeApplies(mode, inst.Dir) {
		return
	}
	profiles, err := m.guestLibFixes(inst, settings)
	if err != nil {
		return // the fix step said why
	}
	i := inst.Index
	m.bakeWith(i, inst.Dir, inst.Config.Value("abi.type"), profiles, settings,
		func() (string, bool) { return m.pushGuestScript(ctx, i, guest.LibFix) }, m.guestIO(ctx, i).shell)
}

// bakeApplies: the boot is no plain adopt, and the instance boots with a writable system image.
func bakeApplies(mode bootSetup, dir string) bool { return mode != setupAdopted && bakeWritable(dir) }

// bakeWith is bakeGuestFixes for the instance i in dir (ABI abi, this boot's fixes profiles) with its guest I/O: push
// puts libfix.sh into the guest, shell runs a command there.
func (m *Manager) bakeWith(i int, dir, abi string, profiles []guestpatch.Profile, settings instsettings.Settings,
	push func() (string, bool), shell func(string, time.Duration) adb.Result) {
	image := bakeImageID(dir)
	bake, unbake := bakePlan(abi, profiles, settings.BakeLibPatches)
	bake, unbake = chainSwitchPlan(abi, bake, unbake, settings.BakeLibPatches, settings.NDKDirectChain)
	if image == "" {
		if bake != nil {
			m.Log.Infof("实例 %d 客体库补丁不写进覆盖层: 没有系统镜像的核对记录（%s），每次开机照旧挂", i, bridgeBackingFile)
		}
		bake = nil
	}
	if !settings.BakeLibPatches {
		m.Log.Infof("实例 %d 客体库补丁不写进覆盖层: 已按 %s 关闭；写过的这次删掉，下次开机起照旧挂", i,
			settings.Origin(instsettings.KeyBakeLibPatches))
	}
	if len(bake) == 0 && len(unbake) == 0 {
		return
	}
	lock, free, err := host.TryLock(m.lockPath(i, "bridge"))
	if err != nil || !free {
		m.Log.Infof("实例 %d 执行桥正由另一次 modavd 在动，这次不改覆盖层里的客体库补丁", i)
		return
	}
	defer lock.Unlock()
	remote, ok := push()
	if !ok {
		return
	}
	cmd := libFixBakeCommand(remote, image, bake, unbake)
	for _, p := range bake {
		if p.GuestPath == chainSwitchProfile.GuestPath {
			cmd = chainSwitchWrite() + "; " + cmd
		}
	}
	res := shell(cmd, guestFixScriptTimeout)
	for _, r := range bakeReports(i, res.Out, bake, unbake) {
		m.logReport(r)
	}
}

// bakeReports turns libfix.sh's unbake / bake lines into log lines: what was written or taken away is an info, a
// failure a warning; what had nothing to do (BAKED_ALREADY, NOT_BAKED, NO_OVERLAY) goes to the debug log only.
func bakeReports(i int, out string, bake []guestpatch.Profile, unbake []string) []report {
	names := map[string]string{}
	for _, p := range bake {
		names[p.GuestPath] = p.Name
	}
	var reports []report
	for _, line := range outputLines(out) {
		target, status, ok := strings.Cut(strings.TrimSpace(line), " ")
		if !ok || !strings.HasPrefix(target, "/") {
			continue
		}
		name := names[target]
		if name == "" {
			name = target
		}
		word, rest, _ := strings.Cut(status, " ")
		switch word {
		case "BAKED":
			reports = append(reports, report{false, fmt.Sprintf("实例 %d %s已写进实例自己的覆盖层（sha256 %s），下次开机起不用再挂、不重启 zygote",
				i, name, rest)})
		case "UNBAKED":
			reports = append(reports, report{false, fmt.Sprintf("实例 %d 已从覆盖层删掉写进去的 %s，下次开机起用镜像原版", i, target)})
		case "FAILED":
			reports = append(reports, report{true, fmt.Sprintf("实例 %d %s没写进覆盖层（下次开机照旧挂）: %s", i, name, status)})
		case "SKIPPED":
			reports = append(reports, report{false, fmt.Sprintf("实例 %d %s这次不写进覆盖层: %s", i, name, status)})
		}
	}
	return reports
}

// unbakeStale takes away, right after the first libfix.sh run, the baked files mount found outdated (BAKED_OLD) whose
// new fix could not be had (uploadFailed): this host had no copy, and the guest library it would be made from is the
// old fix. The next boot then has the image's own file again.
func (m *Manager) unbakeStale(i int, fx guestFixIO, first string, uploadFailed map[string]bool) {
	var targets []string
	for t := range libFixBakedOld(first) {
		if uploadFailed[t] {
			targets = append(targets, t)
		}
	}
	if len(targets) == 0 {
		return
	}
	res := fx.shell(libFixBakeCommand(fx.remote, "", nil, targets), guestFixScriptTimeout)
	m.Log.Infof("实例 %d 覆盖层里的旧版客体库补丁（%s）换不了新版，已删掉，下次开机按原版重新挂: %s", i, strings.Join(targets, "、"),
		orText(joinNonEmptyLines(res.Out, "；"), "无输出"))
}

// libFixBakedOld are the targets of libfix.sh mount's BAKED_OLD lines.
func libFixBakedOld(out string) map[string]bool {
	old := map[string]bool{}
	for _, line := range outputLines(out) {
		if f := strings.Fields(line); len(f) >= 2 && f[1] == "BAKED_OLD" {
			old[f[0]] = true
		}
	}
	return old
}
