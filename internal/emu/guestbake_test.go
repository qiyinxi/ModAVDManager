package emu

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"modavd/internal/guestpatch"
	"modavd/internal/hmfix"
	"modavd/internal/ndkfix"
	"modavd/internal/vkfix"
)

var (
	bkVK  = guestpatch.Vulkan()
	bkNDK = guestpatch.NDK()
	bkAll = []guestpatch.Profile{bkVK, bkNDK}
)

// bkLine is p's status line of libfix.sh.
func bkLine(p guestpatch.Profile, s string) string { return p.GuestPath + " " + s + "\r\n" }

// TestBakeImageID: the id is made of both recorded SHA-256s; without the record, or without either of the two
// overlays in it, there is none (nothing is baked then).
func TestBakeImageID(t *testing.T) {
	dir := t.TempDir()
	if id := bakeImageID(dir); id != "" {
		t.Errorf("no record: %q", id)
	}
	sys, ven := strings.Repeat("a1", 32), strings.Repeat("b2", 32)
	write := func(s string) {
		if err := os.WriteFile(filepath.Join(dir, bridgeBackingFile), []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(`{"system.img": {"path": "x", "size": 1, "sha256": "` + sys + `"}, "vendor.img": {"path": "y", "size": 1, "sha256": "` + ven + `"}}`)
	if id := bakeImageID(dir); id != sys[:16]+"-"+ven[:16] {
		t.Errorf("both: %q", id)
	}
	write(`{"system.img": {"path": "x", "size": 1, "sha256": "` + sys + `"}}`)
	if id := bakeImageID(dir); id != "" {
		t.Errorf("vendor missing: %q", id)
	}
	write(`{"system.img": {"sha256": "nothex"}, "vendor.img": {"sha256": "` + ven + `"}}`)
	if id := bakeImageID(dir); id != "" {
		t.Errorf("bad hash: %q", id)
	}
	write(`not json`)
	if id := bakeImageID(dir); id != "" {
		t.Errorf("broken record: %q", id)
	}
}

// TestBakePlan: switched on, this boot's fixes are baked and only the targets no fix of this boot has are unbaked
// (gfx_watchdog_patch off: the graphics library); switched off, every target any fix may have is unbaked, once each.
func TestBakePlan(t *testing.T) {
	on := guestpatch.ForABI("x86_64", guestpatch.Options{GfxWatchdog: true, NDKTable: true})
	bake, unbake := bakePlan("x86_64", on, true)
	if !reflect.DeepEqual(bake, on) || len(unbake) != 0 {
		t.Errorf("all on: bake %d, unbake %v", len(bake), unbake)
	}
	noWD := guestpatch.ForABI("x86_64", guestpatch.Options{NDKTable: true})
	if _, unbake := bakePlan("", noWD, true); !reflect.DeepEqual(unbake, []string{hmfix.GuestPath}) {
		t.Errorf("watchdog patch off: unbake %v", unbake)
	}
	bake, unbake = bakePlan("x86_64", on, false)
	if bake != nil || !reflect.DeepEqual(unbake, []string{vkfix.GuestPath, ndkfix.GuestPath, hmfix.GuestPath}) {
		t.Errorf("switched off: bake %d, unbake %v", len(bake), unbake)
	}
	if bake, unbake := bakePlan("arm64-v8a", nil, true); bake != nil || unbake != nil {
		t.Errorf("arm64: %v %v", bake, unbake)
	}
}

// TestLibFixBakeCommand: unbake first, then bake with the image id, four arguments per library in the order libfix.sh
// reads them; a part with nothing is left out.
func TestLibFixBakeCommand(t *testing.T) {
	ndk := guestpatch.NDKTable()
	got := libFixBakeCommand("r", "id", []guestpatch.Profile{ndk}, []string{hmfix.GuestPath})
	want := "su 0 sh r unbake " + hmfix.GuestPath + "; su 0 sh r bake image=id " + ndk.GuestPath + " " + ndk.CachePath + " " +
		ndk.OrigSHA256 + " " + ndk.FixSHA256
	if got != want {
		t.Errorf("command\n got %s\nwant %s", got, want)
	}
	if got := libFixBakeCommand("r", "", nil, []string{"/a", "/b"}); got != "su 0 sh r unbake /a /b" {
		t.Errorf("unbake only: %s", got)
	}
	if got := libFixBakeCommand("r", "id", bkAll, nil); strings.Contains(got, "unbake") || strings.Count(got, " ") != 5+2*4 {
		t.Errorf("bake only: %s", got)
	}
}

// TestBakeReports: written and taken away are infos, a failure a warning; lines that had nothing to do and adb noise
// are not reported.
func TestBakeReports(t *testing.T) {
	out := "Remount succeeded\r\n" + bkLine(bkVK, "BAKED_ALREADY") + bkLine(bkNDK, "BAKED "+ndkfix.FixSHA256) +
		hmfix.GuestPath + " UNBAKED\r\n/vendor/lib64/libx.so NOT_BAKED\r\n" + bkLine(bkVK, "FAILED write abc u:object_r:x:s0") +
		bkLine(bkNDK, "SKIPPED cache") + "DONE\r\n"
	rs := bakeReports(2, out, bkAll, []string{hmfix.GuestPath})
	if len(rs) != 4 {
		t.Fatalf("%d reports: %v", len(rs), rs)
	}
	if rs[0].warn || !strings.Contains(rs[0].msg, "ARM 转译层补丁已写进实例自己的覆盖层（sha256 "+ndkfix.FixSHA256) {
		t.Errorf("baked: %v", rs[0])
	}
	if rs[1].warn || !strings.Contains(rs[1].msg, "删掉写进去的 "+hmfix.GuestPath) {
		t.Errorf("unbaked: %v", rs[1])
	}
	if !rs[2].warn || !strings.Contains(rs[2].msg, "客体 Vulkan 驱动补丁没写进覆盖层（下次开机照旧挂）: FAILED write") {
		t.Errorf("failed: %v", rs[2])
	}
	if rs[3].warn || !strings.Contains(rs[3].msg, "这次不写进覆盖层: SKIPPED cache") {
		t.Errorf("skipped: %v", rs[3])
	}
}

// TestLibFixBakedOld: the targets of mount's BAKED_OLD lines, whatever follows them.
func TestLibFixBakedOld(t *testing.T) {
	out := bkLine(bkNDK, "BAKED_OLD "+ndkfix.FixSHA256) + bkLine(bkNDK, "NEED_UPLOAD") + bkLine(bkVK, "IMAGE_PATCHED") + "UNCHANGED\r\n"
	if got := libFixBakedOld(out); !reflect.DeepEqual(got, map[string]bool{bkNDK.GuestPath: true}) {
		t.Errorf("libFixBakedOld = %v", got)
	}
}

// TestBakeApplies: a plain adopt bakes nothing; nor does an instance without the bridge's boot marker.
func TestBakeApplies(t *testing.T) {
	dir := t.TempDir()
	if bakeApplies(setupLaunched, dir) {
		t.Error("no marker")
	}
	if err := os.WriteFile(filepath.Join(dir, bridgeMarkerName), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if !bakeApplies(setupLaunched, dir) || !bakeApplies(setupOwed, dir) || bakeApplies(setupAdopted, dir) {
		t.Error("with the marker: launched and owed bake, an adopt does not")
	}
}

// TestChainSwitchPlan: direct chaining's init script is baked with the fixes while the list has a target that fits,
// unbaked otherwise (baking off, an empty list, no name that fits); nothing for an ARM64 guest.
func TestChainSwitchPlan(t *testing.T) {
	ark := []string{"com.hypergryph.arknights"}
	bake, unbake := chainSwitchPlan("x86_64", bkAll, []string{"/u"}, true, ark)
	if len(bake) != len(bkAll)+1 || bake[len(bake)-1].GuestPath != chainSwitchProfile.GuestPath || !reflect.DeepEqual(unbake, []string{"/u"}) {
		t.Errorf("on: %v %v", bake, unbake)
	}
	for name, c := range map[string]struct {
		on    bool
		chain []string
	}{"off": {false, ark}, "empty": {true, nil}, "too long": {true, []string{strings.Repeat("a", directChainTargetMax+1)}}} {
		bake, unbake := chainSwitchPlan("", bkAll, nil, c.on, c.chain)
		if len(bake) != len(bkAll) || !reflect.DeepEqual(unbake, []string{chainSwitchProfile.GuestPath}) {
			t.Errorf("%s: %v %v", name, bake, unbake)
		}
	}
	if bake, unbake := chainSwitchPlan("arm64-v8a", nil, nil, true, ark); bake != nil || unbake != nil {
		t.Errorf("arm64: %v %v", bake, unbake)
	}
}

// TestChainSwitchWrite: the command writes exactly chainSwitchRC (what its SHA-256 says) to the cache, and the script
// sets the master switch at post-fs-data.
func TestChainSwitchWrite(t *testing.T) {
	cmd := chainSwitchWrite()
	body, ok := strings.CutPrefix(cmd, "printf '")
	body, rest, ok2 := strings.Cut(body, "' > ")
	if !ok || !ok2 || rest != chainSwitchProfile.CachePath || strings.ContainsAny(body, "%'\n") {
		t.Fatalf("command: %q", cmd)
	}
	if strings.ReplaceAll(body, `\n`, "\n") != chainSwitchRC || chainSwitchProfile.FixSHA256 != sha256Hex([]byte(chainSwitchRC)) {
		t.Errorf("content: %q", body)
	}
	if !strings.Contains(chainSwitchRC, "on post-fs-data\n    setprop modavd.chain 1\n") || chainSwitchProfile.OrigSHA256 != "-" {
		t.Errorf("script: %q", chainSwitchRC)
	}
}

// TestChainRestart: zygote is restarted on its own only when setDirectChain turned the switch on in a running zygote
// for a list with a target.
func TestChainRestart(t *testing.T) {
	ark := []string{"com.hypergryph.arknights"}
	for _, c := range []struct {
		before directChainState
		chain  []string
		want   bool
	}{
		{directChainState{zygote: "123"}, ark, true},
		{directChainState{on: true, zygote: "123"}, ark, false}, // the baked script had it on
		{directChainState{zygote: "123"}, nil, false},
		{directChainState{}, ark, false}, // the guest could not be read
	} {
		if got := chainRestart(c.before, c.chain); got != c.want {
			t.Errorf("chainRestart(%+v, %v) = %v", c.before, c.chain, got)
		}
	}
}
