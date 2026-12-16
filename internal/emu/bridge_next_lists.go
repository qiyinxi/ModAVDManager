package emu

import (
	"context"
	"fmt"
	"hash/fnv"
	"strconv"
	"strings"

	"modavd/internal/adb"
	"modavd/internal/avd"
	"modavd/internal/instsettings"
)

const (
	nextLivePrefix = "debug.modavd.bridge"
	nextChunkBytes = 90 // leave room for NUL even on short mutable properties
)

// Only a deliberate adoption of an already running Next Play instance. The
// start lock serializes writers; a watch, a cold launch or a disabled feature
// must not send an extra guest command. The current boot ID is checked again
// before publishing, so a restarted guest keeps its own baseline.
func (m *Manager) setupNextBridgeLists(ctx context.Context, inst *avd.Instance, s *instsettings.Settings, mode bootSetup, opt StartOptions, bootID string) {
	if mode == setupLaunched || !inst.NextPlay() || s.NextKernelSU == "off" ||
		!opt.bridgeMarker || !startBridgeWanted(inst, opt) {
		return
	}
	ok := syncNextLists(s, bootID, func(script string) adb.Result {
		return m.shell(ctx, inst.Index, script, 0)
	})
	if !ok {
		// Shell errors can contain the user's package names. A lost final
		// acknowledgement is not proof of either success or rollback.
		m.Log.Warnf("实例 %d 的执行桥名单未确认，请检查配置和桥版本后再运行 start", inst.Index)
	}
}

// Probe only the pinned reader pair and a complete boot request. Properties
// use the existing r08 debug_prop label, never su, resetprop or persist.*.
func nextListsProbe() string {
	files := nextBridgeProfile().Files
	return `set -e
[ "$(getenforce)" = Enforcing ]
[ "$(getprop sys.boot_completed)" = 1 ]
[ "$(getprop ro.dalvik.vm.native.bridge)" = libmodavd_bridge.so ]
[ "$(getprop -Z debug.modavd.bridge.current)" = u:object_r:debug_prop:s0 ]
check() {
  digest=$(sha256sum "/system/lib64/$1")
  [ "${digest%% *}" = "$2" ]
}
check ` + files[0].Name + " " + files[0].SHA256 + `
check ` + files[1].Name + " " + files[1].SHA256 + `
cat /proc/sys/kernel/random/boot_id
getprop ro.boot.modavd.bridge.games
getprop ro.boot.modavd.bridge.nosigsegv
getprop ro.boot.modavd.bridge.chain
getprop debug.modavd.bridge.current
echo ok`
}

func validNextCSV(value string) bool {
	if value == "0" {
		return true
	}
	if len(value) == 0 || len(value) > nextBridgeListBytes {
		return false
	}
	for name := range strings.SplitSeq(value, ",") {
		if !instsettings.ValidPackage(name) {
			return false
		}
	}
	return true
}

// Both readers and writers use a fixed, canonical 27-byte marker. FNV-1a
// covers each complete list including the NUL separator. This is a consistency
// check, not authentication: only the guest property service authorizes writes.
func (lists nextBridgeLists) marker(bank byte) string {
	h := fnv.New64a()
	for _, value := range lists {
		h.Write([]byte(value))
		h.Write([]byte{0})
	}
	return fmt.Sprintf("1%c%03x%03x%03x%016x", bank, len(lists[0]), len(lists[1]), len(lists[2]), h.Sum64())
}

func validNextMarker(s string) bool {
	if len(s) != 27 || s[0] != '1' || (s[1] != 'a' && s[1] != 'b') ||
		strings.Trim(s[2:], "0123456789abcdef") != "" {
		return false
	}
	for i := 2; i < 11; i += 3 {
		n, err := strconv.ParseUint(s[i:i+3], 16, 16)
		if err != nil || n == 0 || n > nextBridgeListBytes {
			return false
		}
	}
	return true
}

// Every interpolated word is either constant, a UUID, a validated commit
// marker or a fragment of a validated package CSV (letters, digits, _ . ,).
// Nothing read from a guest is ever evaluated. Each list is split on the host,
// so the guest needs neither byte-counting tools nor a per-package property.
func (lists nextBridgeLists) script(bootID, old string) string {
	bank := byte('a')
	if old != "" && old[1] == 'a' {
		bank = 'b'
	}
	verifyOnly := old != "" && lists.marker(old[1]) == old
	if verifyOnly {
		bank = old[1]
	}
	var b strings.Builder
	fmt.Fprintf(&b, "p=%s\nid=%s\nold='%s'\n", nextLivePrefix, bootID, old)
	b.WriteString(`guard() {
  v=$(getprop "$p.current") && [ "$v" = "$old" ] &&
  boot=$(cat /proc/sys/kernel/random/boot_id) && [ "$boot" = "$id" ] &&
  [ "$(getprop ro.dalvik.vm.native.bridge)" = libmodavd_bridge.so ] &&
  [ "$(getprop -Z "$p.current")" = u:object_r:debug_prop:s0 ] &&
  [ "$(getenforce)" = Enforcing ] || exit 1
}
put() {
`)
	if !verifyOnly {
		b.WriteString("  setprop \"$1\" \"$2\" || exit 1\n")
	}
	b.WriteString(`  got=$(getprop "$1") && [ "$got" = "$2" ] || exit 1
}
stage() {
  key=$1; shift; i=0
  for part do
    put "$key.$i" "$part"
    i=$((i+1))
  done
}
guard
`)
	for i, value := range lists {
		fmt.Fprintf(&b, "stage $p.%c.%s", bank, nextListNames[i])
		for len(value) > 0 {
			n := min(len(value), nextChunkBytes)
			b.WriteByte(' ')
			b.WriteString(value[:n])
			value = value[n:]
		}
		b.WriteByte('\n')
	}
	b.WriteString("guard\n")
	if !verifyOnly {
		fmt.Fprintf(&b, "put $p.current %s\n", lists.marker(bank))
	}
	b.WriteString("echo ok")
	return b.String()
}

func syncNextLists(settings *instsettings.Settings, bootID string, run func(string) adb.Result) bool {
	want, err := encodeNextBridgeLists(settings)
	if err != nil || !isUUID(bootID) {
		return false
	}
	r := run(nextListsProbe())
	lines := strings.Split(strings.ReplaceAll(r.Out, "\r\n", "\n"), "\n")
	if r.Code != 0 || len(lines) != 6 || lines[0] != bootID || lines[5] != "ok" {
		return false
	}
	boot := nextBridgeLists(lines[1:4])
	for _, list := range boot {
		if !validNextCSV(list) {
			return false
		}
	}
	old := lines[4]
	if old != "" && !validNextMarker(old) {
		return false
	}
	if old == "" && boot == want {
		return true
	}
	script := want.script(bootID, old)
	if len(script) > 4000 { // keep even the largest shell service request under 4 KiB
		return false
	}
	r = run(script)
	return r.Code == 0 && r.Out == "ok"
}
