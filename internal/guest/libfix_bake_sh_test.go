package guest

import (
	"os"
	"strings"
	"testing"
)

// The fake guest's writable overlays (an instance booted with a writable system image, the execution bridge's): /system
// and /vendor are overlays whose upper directories are in /mnt/scratch. The mount stub's bind of a directory (bake's
// second view of an overlay) starts empty, and its umount moves what bake wrote there into the upper directory, as
// copy-up would have; reboot then shows the upper file as the target, as the overlay does on the next boot.
var lfUpper = map[string]string{"/system": "/mnt/scratch/overlay/system/upper", "/vendor": "/mnt/scratch/overlay/vendor/upper"}

const lfImage = "image=sys1-ven1"

// lfNDK2 is another fix of lfNDK's library (a manager update, or modavd.toml's ndk_table_patch): another cache, the
// same original.
var lfNDK2 = lfLib{lfNDK.target, "/data/local/tmp/libndk_translation.table.so", lfNDK.upload, lfNDK.orig, "ndk patched v2"}

func (g *lfGuest) overlays() {
	g.t.Helper()
	mi, _ := g.read("/proc/self/mountinfo")
	side := ""
	for mp, up := range lfUpper {
		mi += "68 22 0:24 / " + mp + " ro,noatime shared:18 - overlay overlay ro,seclabel,lowerdir=" + mp + ",upperdir=" + up +
			",workdir=" + strings.TrimSuffix(up, "/upper") + "/work,userxattr,override_creds=off\n"
		g.write(up+"/.keep", "")
		side += mp + " " + up + "\n"
	}
	g.write("/proc/self/mountinfo", mi)
	g.write("/sidemap", side)
}

// upper is the file of l's target in the upper directory ("", false when there is none).
func (g *lfGuest) upper(l lfLib) (string, bool) {
	for mp, up := range lfUpper {
		if rest, ok := strings.CutPrefix(l.target, mp+"/"); ok {
			return g.read(up + "/" + rest)
		}
	}
	return "", false
}

func (g *lfGuest) record(mp string) string {
	s, _ := g.read(strings.TrimSuffix(lfUpper[mp], "/upper") + "/modavd-libfix.baked")
	return s
}

// reboot is a new boot of the fake guest: this boot's mounts and the unbaked list are gone, and each target is the
// upper directory's file if there is one, else the image's (lower) original.
func (g *lfGuest) reboot(libs ...lfLib) {
	g.t.Helper()
	mi, _ := g.read("/proc/self/mountinfo")
	var keep []string
	for _, line := range strings.SplitAfter(mi, "\n") {
		if !strings.Contains(line, " - ext4 /dev/block/vdc ") {
			keep = append(keep, line)
		}
	}
	g.write("/proc/self/mountinfo", strings.Join(keep, ""))
	for _, l := range libs {
		os.Remove(g.path(l.target + ".under"))
		if u, ok := g.upper(l); ok {
			g.write(l.target, u)
		} else {
			g.write(l.target, l.orig)
		}
	}
	for _, f := range []string{"/dev/.modavd-libfix-unbaked", "/setprop.log", "/remount.log", "/sidebind.log", "/umount.log"} {
		os.Remove(g.path(f))
	}
}

// view shows each target as the overlay does after bake: the upper directory's file where nothing is mounted over it
// (the fake second view only lands in the upper directory when bake unmounts it, after the target's bind came off).
func (g *lfGuest) view(libs ...lfLib) {
	for _, l := range libs {
		if u, ok := g.upper(l); ok && !g.mountedOver(l.target) {
			g.write(l.target, u)
		}
	}
}

func (g *lfGuest) bake(libs ...lfLib) (map[string]string, string, string) {
	args := []string{"bake", lfImage}
	for _, l := range libs {
		args = append(args, l.target, l.cache, lfSum(l.orig), lfSum(l.fix))
	}
	return g.run(args...)
}

func (g *lfGuest) mountImage(image string, libs ...lfLib) (map[string]string, string, string) {
	args := []string{"mount", image}
	for _, l := range libs {
		args = append(args, l.args()...)
	}
	return g.run(args...)
}

func (g *lfGuest) count(file string) int {
	s, _ := g.read(file)
	return strings.Count(s, "\n")
}

// bakedBoot: a boot that mounted both fixes, then baked them into the overlays (what afterBoot does on a writable
// instance).
func bakedBoot(t *testing.T) *lfGuest {
	g := newLFGuest(t)
	g.overlays()
	g.cache(lfNDK)
	g.cache(lfVK)
	if st, last, out := g.mountImage(lfImage, lfVK, lfNDK); st[lfNDK.target] != "MOUNTED "+lfSum(lfNDK.fix) || last != "RESTARTED" {
		t.Fatalf("mount: %v %s\n%s", st, last, out)
	}
	st, last, out := g.bake(lfVK, lfNDK)
	if st[lfNDK.target] != "BAKED "+lfSum(lfNDK.fix) || st[lfVK.target] != "BAKED "+lfSum(lfVK.fix) || last != "DONE" {
		t.Fatalf("bake: %v %s\n%s", st, last, out)
	}
	g.view(lfVK, lfNDK)
	return g
}

// TestLibFixBake: bake writes both fixes into the overlays' upper directories (through a second view of each overlay,
// one remount, the target's label kept) and records them; the next boot finds the image's files patched and neither
// mounts nor restarts zygote, and bake has nothing more to do.
func TestLibFixBake(t *testing.T) {
	g := bakedBoot(t)
	for _, l := range []lfLib{lfNDK, lfVK} {
		if u, ok := g.upper(l); !ok || u != l.fix {
			t.Errorf("%s in the upper directory: %q %v", l.target, u, ok)
		}
		want, _ := g.read(l.target + ".under.label")
		if want == "" {
			want, _ = g.read(l.target + ".label")
		}
		for mp, up := range lfUpper {
			if rest, ok := strings.CutPrefix(l.target, mp+"/"); ok {
				if got, _ := g.read(up + "/" + rest + ".label"); got != want {
					t.Errorf("%s: upper label %q, want %q", l.target, got, want)
				}
			}
		}
	}
	if r := g.record("/system"); r != lfNDK.target+" "+lfSum(lfNDK.fix)+" "+lfSum(lfNDK.orig)+" sys1-ven1\n" {
		t.Errorf("system record %q", r)
	}
	if r := g.record("/vendor"); !strings.HasPrefix(r, lfVK.target+" "+lfSum(lfVK.fix)+" ") {
		t.Errorf("vendor record %q", r)
	}
	if n := g.count("/remount.log"); n != 1 {
		t.Errorf("remount %d times, want once", n)
	}
	if n := g.count("/sidebind.log"); n != 2 {
		t.Errorf("%d second views, want 2", n)
	}
	if _, err := os.Lstat(g.path("/mnt/modavd-libfix")); err == nil {
		t.Error("the second view was left")
	}
	// nothing is renamed onto a mount point: this boot's binds came off, the overlay shows the same fixes now
	g.view(lfNDK, lfVK)
	for _, l := range []lfLib{lfNDK, lfVK} {
		if s, _ := g.read(l.target); g.mountedOver(l.target) || s != l.fix {
			t.Errorf("%s after bake: mounted %v, %q", l.target, g.mountedOver(l.target), s)
		}
	}

	g.reboot(lfNDK, lfVK)
	st, last, out := g.mountImage(lfImage, lfVK, lfNDK)
	if st[lfNDK.target] != "IMAGE_PATCHED" || st[lfVK.target] != "IMAGE_PATCHED" || last != "UNCHANGED" || g.restarts() != 0 {
		t.Fatalf("next boot: %v %s\n%s", st, last, out)
	}
	if g.mountedOver(lfNDK.target) || g.mountedOver(lfVK.target) {
		t.Error("mounted over a baked library")
	}
	st, last, out = g.bake(lfVK, lfNDK)
	if st[lfNDK.target] != "BAKED_ALREADY" || st[lfVK.target] != "BAKED_ALREADY" || last != "DONE" || g.count("/remount.log") != 0 {
		t.Errorf("bake again: %v %s\n%s", st, last, out)
	}
}

// TestLibFixBakeNewFix: the record names another fix of the same original (a manager update, ndk_table_patch switched):
// mount says BAKED_OLD and mounts this boot's fix over it with the zygote restart; bake rewrites the file in the
// overlay (no unbake, so it may do that in the same boot), and the boot after that has the new one in the image.
func TestLibFixBakeNewFix(t *testing.T) {
	g := bakedBoot(t)
	g.reboot(lfNDK, lfVK)
	g.cache(lfNDK2)
	st, last, out := g.mountImage(lfImage, lfVK, lfNDK2)
	if !strings.Contains(out, lfNDK.target+" BAKED_OLD "+lfSum(lfNDK.fix)) || st[lfNDK.target] != "MOUNTED "+lfSum(lfNDK2.fix) ||
		st[lfVK.target] != "IMAGE_PATCHED" || last != "RESTARTED" {
		t.Fatalf("mount: %v %s\n%s", st, last, out)
	}
	st, last, out = g.bake(lfVK, lfNDK2)
	if st[lfNDK.target] != "BAKED "+lfSum(lfNDK2.fix) || st[lfVK.target] != "BAKED_ALREADY" || last != "DONE" {
		t.Fatalf("bake: %v %s\n%s", st, last, out)
	}
	if r := g.record("/system"); r != lfNDK.target+" "+lfSum(lfNDK2.fix)+" "+lfSum(lfNDK.orig)+" sys1-ven1\n" {
		t.Errorf("record %q", r)
	}
	g.reboot(lfNDK, lfVK)
	st, last, out = g.mountImage(lfImage, lfVK, lfNDK2)
	if st[lfNDK.target] != "IMAGE_PATCHED" || last != "UNCHANGED" {
		t.Errorf("next boot: %v %s\n%s", st, last, out)
	}
	// and back to the first fix: the same way round
	st, last, out = g.mountImage(lfImage, lfNDK)
	if !strings.Contains(out, "BAKED_OLD "+lfSum(lfNDK2.fix)) || st[lfNDK.target] != "MOUNTED "+lfSum(lfNDK.fix) || last != "RESTARTED" {
		t.Errorf("switched back: %v %s\n%s", st, last, out)
	}
}

// TestLibFixBakeOtherImage: a record made for another image (its id) or another original is unbaked by mount, straight
// in the upper directory (no whiteout: the image's own file is what the next boot sees), and the target is left alone
// this boot; bake does not write it again before the next boot, which mounts and restarts as without the overlay.
func TestLibFixBakeOtherImage(t *testing.T) {
	for _, c := range []struct {
		name, image string
		lib         lfLib
	}{
		{"image id", "image=sys2-ven2", lfNDK},
		{"original", lfImage, lfLib{lfNDK.target, lfNDK.cache, lfNDK.upload, "ndk original 2", lfNDK.fix}},
	} {
		t.Run(c.name, func(t *testing.T) {
			g := bakedBoot(t)
			g.reboot(lfNDK, lfVK)
			st, last, out := g.mountImage(c.image, c.lib)
			if !strings.HasPrefix(st[lfNDK.target], "SKIPPED baked "+lfSum(lfNDK.fix)) || last != "UNCHANGED" || g.restarts() != 0 {
				t.Fatalf("mount: %v %s\n%s", st, last, out)
			}
			if _, ok := g.upper(lfNDK); ok {
				t.Error("the baked file was left in the upper directory")
			}
			if r := g.record("/system"); r != "" {
				t.Errorf("record left: %q", r)
			}
			if _, ok := g.upper(lfVK); !ok || g.record("/vendor") == "" {
				t.Error("the other overlay's file was touched")
			}
			st, _, out = g.run("bake", c.image, c.lib.target, c.lib.cache, lfSum(c.lib.orig), lfSum(c.lib.fix))
			if st[lfNDK.target] != "SKIPPED unbaked this boot" {
				t.Errorf("bake in the same boot: %v\n%s", st, out)
			}
			g.reboot(lfNDK)
			if got, _ := g.read(lfNDK.target); got != lfNDK.orig {
				t.Fatalf("next boot sees %q, want the image's own", got)
			}
			st, last, out = g.mountImage(lfImage, lfNDK)
			if st[lfNDK.target] != "MOUNTED "+lfSum(lfNDK.fix) || last != "RESTARTED" {
				t.Errorf("next boot: %v %s\n%s", st, last, out)
			}
		})
	}
}

// TestLibFixUnbake: unbake deletes our files from the upper directories and the records; the boot after that has the
// image's originals and mounts as before. A second unbake, or one of a target never baked, finds nothing.
func TestLibFixUnbake(t *testing.T) {
	g := bakedBoot(t)
	st, last, out := g.run("unbake", lfNDK.target, lfVK.target)
	if st[lfNDK.target] != "UNBAKED" || st[lfVK.target] != "UNBAKED" || last != "DONE" || g.restarts() != 1 {
		t.Fatalf("unbake: %v %s\n%s", st, last, out)
	}
	for _, l := range []lfLib{lfNDK, lfVK} {
		if _, ok := g.upper(l); ok {
			t.Errorf("%s still in the upper directory", l.target)
		}
	}
	if g.record("/system") != "" || g.record("/vendor") != "" {
		t.Error("records left")
	}
	for _, mp := range []string{"/system", "/vendor"} {
		if _, ok := g.read(strings.TrimSuffix(lfUpper[mp], "/upper") + "/modavd-libfix.baked"); ok {
			t.Errorf("empty record file left for %s", mp)
		}
	}
	st, _, out = g.run("unbake", lfNDK.target, "/system/lib64/libother.so")
	if st[lfNDK.target] != "NOT_BAKED" || !strings.Contains(out, "/system/lib64/libother.so NOT_BAKED") {
		t.Errorf("again: %v\n%s", st, out)
	}
	g.reboot(lfNDK, lfVK)
	st, last, out = g.mountImage(lfImage, lfVK, lfNDK)
	if st[lfNDK.target] != "MOUNTED "+lfSum(lfNDK.fix) || st[lfVK.target] != "MOUNTED "+lfSum(lfVK.fix) || last != "RESTARTED" {
		t.Errorf("next boot: %v %s\n%s", st, last, out)
	}
}

// TestLibFixBakeLeftAlone: no writable overlay, a file in the upper directory that is not ours, a bad cache, a target
// without this boot's mount or with another file mounted over it: nothing is written and nothing remounted.
func TestLibFixBakeLeftAlone(t *testing.T) {
	g := newLFGuest(t)
	g.cache(lfNDK)
	g.cache(lfVK)
	g.mountImage(lfImage, lfVK, lfNDK)
	st, last, out := g.bake(lfVK, lfNDK)
	if st[lfNDK.target] != "NO_OVERLAY" || st[lfVK.target] != "NO_OVERLAY" || last != "DONE" {
		t.Errorf("no overlay: %v %s\n%s", st, last, out)
	}

	g = newLFGuest(t)
	g.overlays()
	g.cache(lfNDK)
	g.cache(lfVK)
	g.write(lfUpper["/system"]+"/lib64/libndk_translation.so", "someone else's")
	g.mountImage(lfImage, lfVK, lfNDK)
	g.write(lfVK.cache, "a bad cache")
	st, last, out = g.bake(lfVK, lfNDK)
	if st[lfNDK.target] != "SKIPPED upper "+lfSum("someone else's") || st[lfVK.target] != "SKIPPED cache" || last != "DONE" {
		t.Errorf("not ours, bad cache: %v %s\n%s", st, last, out)
	}
	if u, _ := g.upper(lfNDK); u != "someone else's" || g.record("/system") != "" || g.count("/remount.log") != 0 {
		t.Error("a file that is not ours was touched")
	}

	g = newLFGuest(t)
	g.overlays()
	g.cache(lfNDK)
	st, _, out = g.bake(lfNDK)
	if st[lfNDK.target] != "SKIPPED not mounted" || g.count("/remount.log") != 0 {
		t.Errorf("not mounted: %v\n%s", st, out)
	}
	// something else mounted over it this boot
	mi, _ := g.read("/proc/self/mountinfo")
	g.write("/proc/self/mountinfo", mi+"40 22 253:5 /local/tmp/y "+lfNDK.target+" rw,relatime - ext4 /dev/block/vdc rw\n")
	g.write(lfNDK.target, "mounted by someone else")
	if st, _, out = g.bake(lfNDK); st[lfNDK.target] != "SKIPPED not mounted" || g.count("/remount.log") != 0 {
		t.Errorf("another file mounted: %v\n%s", st, out)
	}
}

// TestLibFixBakeFailures: a remount that fails writes nothing (no record either); a write that does not take leaves the
// record line, so the next boot mounts over whatever is there (BAKED_OLD) and bake writes it again.
func TestLibFixBakeFailures(t *testing.T) {
	g := newLFGuest(t)
	g.overlays()
	g.cache(lfNDK)
	g.mountImage(lfImage, lfNDK)
	g.write("/remount.fail", "")
	st, last, out := g.bake(lfNDK)
	if !strings.HasPrefix(st[lfNDK.target], "FAILED remount") || last != "DONE" {
		t.Fatalf("remount: %v %s\n%s", st, last, out)
	}
	if _, ok := g.upper(lfNDK); ok || g.record("/system") != "" {
		t.Error("written although remount failed")
	}
	os.Remove(g.path("/remount.fail"))

	g = newLFGuest(t)
	g.overlays()
	g.cache(lfNDK)
	g.mountImage(lfImage, lfNDK)
	g.write("/mount.fail", "modavd-libfix")
	st, _, out = g.bake(lfNDK)
	if st[lfNDK.target] != "FAILED bind" || g.record("/system") == "" {
		t.Fatalf("bind: %v\n%s", st, out)
	}
	os.Remove(g.path("/mount.fail"))
	// a write cut short: the record is there, the upper file is not the fix
	g.write(lfUpper["/system"]+"/lib64/libndk_translation.so", "half a write")
	g.reboot(lfNDK)
	st, last, out = g.mountImage(lfImage, lfNDK)
	if !strings.Contains(out, "BAKED_OLD "+lfSum(lfNDK.fix)) || st[lfNDK.target] != "MOUNTED "+lfSum(lfNDK.fix) || last != "RESTARTED" {
		t.Fatalf("after a cut write: %v %s\n%s", st, last, out)
	}
	if st, _, out = g.bake(lfNDK); st[lfNDK.target] != "BAKED "+lfSum(lfNDK.fix) {
		t.Errorf("bake after a cut write: %v\n%s", st, out)
	}
	// the record without its file (the upper directory emptied by someone): forgotten, the image's file is checked
	g.write(lfUpper["/system"]+"/lib64/libndk_translation.so", "")
	os.Remove(g.path(lfUpper["/system"] + "/lib64/libndk_translation.so"))
	g.reboot(lfNDK)
	if st, last, out = g.mountImage(lfImage, lfNDK); st[lfNDK.target] != "MOUNTED "+lfSum(lfNDK.fix) || last != "RESTARTED" ||
		strings.Contains(out, "BAKED_OLD") || g.record("/system") != "" {
		t.Errorf("record without file: %v %s %q\n%s", st, last, g.record("/system"), out)
	}
}

// TestLibFixBakeRecordOff: the record has to match, not only the file: bake rewrites a file whose record names another
// image id (BAKED, the record fixed), and mount does not take a file that happens to hold this fix while the record
// names another one as patched (BAKED_OLD: mounted over, then baked again).
func TestLibFixBakeRecordOff(t *testing.T) {
	g := bakedBoot(t)
	rec := strings.TrimSuffix(lfUpper["/system"], "/upper") + "/modavd-libfix.baked"
	r := g.record("/system")
	g.write(rec, strings.Replace(r, " sys1-ven1", " sys0-ven0", 1))
	st, _, out := g.bake(lfNDK)
	if st[lfNDK.target] != "BAKED "+lfSum(lfNDK.fix) || g.record("/system") != r {
		t.Fatalf("bake with another image id recorded: %v %q\n%s", st, g.record("/system"), out)
	}

	g.reboot(lfNDK, lfVK)
	g.write(rec, strings.Replace(r, lfSum(lfNDK.fix), lfSum("another fix"), 1))
	st, last, out := g.mountImage(lfImage, lfNDK)
	if !strings.Contains(out, "BAKED_OLD "+lfSum("another fix")) || st[lfNDK.target] != "MOUNTED "+lfSum(lfNDK.fix) || last != "RESTARTED" {
		t.Fatalf("record naming another fix: %v %s\n%s", st, last, out)
	}
	if st, _, out = g.bake(lfNDK); st[lfNDK.target] != "BAKED "+lfSum(lfNDK.fix) || g.record("/system") != r {
		t.Errorf("bake after: %v %q\n%s", st, g.record("/system"), out)
	}
}

// TestLibFixBakeCutWrite: the new file goes in by one rename after it is checked, so a write that does not get there
// (here the rename fails, or the copy comes out short) leaves the file that was there whole: none at the first bake (the next boot forgets the
// record and mounts over the image's original), the old fix at a rewrite (BAKED_OLD, mounted over, written again). No
// .modavd-new file is left behind.
func TestLibFixBakeCutWrite(t *testing.T) {
	newFile := lfUpper["/system"] + "/lib64/.libndk_translation.so.modavd-new"
	g := newLFGuest(t)
	g.overlays()
	g.cache(lfNDK)
	g.mountImage(lfImage, lfNDK)
	g.write("/mv.fail", "libndk")
	st, _, out := g.bake(lfNDK)
	if !strings.HasPrefix(st[lfNDK.target], "FAILED write") {
		t.Fatalf("first bake: %v\n%s", st, out)
	}
	if _, ok := g.upper(lfNDK); ok {
		t.Error("a file in the upper directory although the rename failed")
	}
	if _, ok := g.read(newFile); ok {
		t.Error(".modavd-new left behind")
	}
	os.Remove(g.path("/mv.fail"))
	g.reboot(lfNDK)
	if st, last, out := g.mountImage(lfImage, lfNDK); st[lfNDK.target] != "MOUNTED "+lfSum(lfNDK.fix) || last != "RESTARTED" ||
		g.record("/system") != "" {
		t.Fatalf("next boot: %v %s %q\n%s", st, last, g.record("/system"), out)
	}

	g = bakedBoot(t)
	g.reboot(lfNDK, lfVK)
	g.cache(lfNDK2)
	g.mountImage(lfImage, lfNDK2)
	g.write("/mv.fail", "libndk")
	if st, _, out := g.bake(lfNDK2); !strings.HasPrefix(st[lfNDK.target], "FAILED write") {
		t.Fatalf("rewrite: %v\n%s", st, out)
	}
	if u, _ := g.upper(lfNDK); u != lfNDK.fix {
		t.Errorf("upper file after a failed rewrite: %q, want the old fix whole", u)
	}
	if _, ok := g.read(newFile); ok {
		t.Error(".modavd-new left behind")
	}
	os.Remove(g.path("/mv.fail"))
	// a copy that came out short without an error: checked before the rename, so the old fix stays
	g.write("/cat.short", "libndk_translation.table")
	if st, _, out := g.bake(lfNDK2); !strings.HasPrefix(st[lfNDK.target], "FAILED write") {
		t.Fatalf("short copy: %v\n%s", st, out)
	}
	if u, _ := g.upper(lfNDK); u != lfNDK.fix {
		t.Errorf("upper file after a short copy: %q, want the old fix whole", u)
	}
	os.Remove(g.path("/cat.short"))
	g.reboot(lfNDK, lfVK)
	st, last, out := g.mountImage(lfImage, lfNDK2)
	// the record names the fix that did not get there; the file is the old one, whole: not taken as patched
	if !strings.Contains(out, "BAKED_OLD "+lfSum(lfNDK2.fix)) || st[lfNDK.target] != "MOUNTED "+lfSum(lfNDK2.fix) || last != "RESTARTED" {
		t.Fatalf("boot after the failed rewrite: %v %s\n%s", st, last, out)
	}
	if st, _, out := g.bake(lfNDK2); st[lfNDK.target] != "BAKED "+lfSum(lfNDK2.fix) {
		t.Errorf("bake again: %v\n%s", st, out)
	}
}

// TestLibFixUnbakeDeleteFails: a delete that does not take keeps the record line (FAILED delete), so a later unbake
// still finds the file as ours and deletes it; mount does the same with a record of another image.
func TestLibFixUnbakeDeleteFails(t *testing.T) {
	g := bakedBoot(t)
	g.write("/rm.fail", "libndk_translation.so")
	st, last, out := g.run("unbake", lfNDK.target, lfVK.target)
	if st[lfNDK.target] != "FAILED delete" || st[lfVK.target] != "UNBAKED" || last != "DONE" {
		t.Fatalf("unbake: %v %s\n%s", st, last, out)
	}
	if _, ok := g.upper(lfNDK); !ok || !strings.Contains(g.record("/system"), lfNDK.target+" ") {
		t.Fatalf("file or record gone: %q", g.record("/system"))
	}
	os.Remove(g.path("/rm.fail"))
	if st, _, out = g.run("unbake", lfNDK.target); st[lfNDK.target] != "UNBAKED" || g.record("/system") != "" {
		t.Errorf("unbake again: %v %q\n%s", st, g.record("/system"), out)
	}

	g = bakedBoot(t)
	g.reboot(lfNDK, lfVK)
	g.write("/rm.fail", "libndk_translation.so")
	st, _, out = g.mountImage("image=sys2-ven2", lfNDK)
	if !strings.HasPrefix(st[lfNDK.target], "FAILED delete baked ") || !strings.Contains(g.record("/system"), lfNDK.target+" ") {
		t.Fatalf("mount, another image: %v %q\n%s", st, g.record("/system"), out)
	}
	os.Remove(g.path("/rm.fail"))
	if st, _, out = g.mountImage("image=sys2-ven2", lfNDK); !strings.HasPrefix(st[lfNDK.target], "SKIPPED baked ") || g.record("/system") != "" {
		t.Errorf("mount again: %v %q\n%s", st, g.record("/system"), out)
	}
}

// TestLibFixBakeNewFile: a file the image does not have (<orig> -, the manager's init script for direct chaining) is
// written without a mount this boot, labelled like the files next to it, recorded like the fixes and unbaked the same
// way; it is left alone when the image has one.
func TestLibFixBakeNewFile(t *testing.T) {
	const target, cache, rc = "/system/etc/init/modavd-chain.rc", "/data/local/tmp/modavd-chain.rc", "on post-fs-data\n"
	upperFile := lfUpper["/system"] + "/etc/init/modavd-chain.rc"
	// run only reads the fixes' lines
	of := func(out string) string {
		for _, line := range strings.Split(strings.ReplaceAll(out, "\r", ""), "\n") {
			if rest, ok := strings.CutPrefix(strings.TrimSpace(line), target+" "); ok {
				return rest
			}
		}
		return ""
	}
	g := newLFGuest(t)
	g.overlays()
	g.write("/system/etc/init/other.rc", "service x /system/bin/x\n")
	g.write("/system/etc/init/other.rc.label", "u:object_r:system_file:s0")
	g.write(cache, rc)
	_, last, out := g.run("bake", lfImage, target, cache, "-", lfSum(rc))
	if of(out) != "BAKED "+lfSum(rc) || last != "DONE" {
		t.Fatalf("bake: %s\n%s", last, out)
	}
	if u, _ := g.read(upperFile); u != rc {
		t.Errorf("upper file: %q", u)
	}
	if l, _ := g.read(upperFile + ".label"); l != "u:object_r:system_file:s0" {
		t.Errorf("label: %q", l)
	}
	if r := g.record("/system"); r != target+" "+lfSum(rc)+" - sys1-ven1\n" {
		t.Errorf("record: %q", r)
	}
	g.write(target, rc) // the overlay shows it now
	if _, _, out = g.run("bake", lfImage, target, cache, "-", lfSum(rc)); of(out) != "BAKED_ALREADY" {
		t.Errorf("again:\n%s", out)
	}
	if _, _, out = g.run("unbake", target); of(out) != "UNBAKED" || g.record("/system") != "" {
		t.Errorf("unbake: %q\n%s", g.record("/system"), out)
	}
	if _, ok := g.read(upperFile); ok {
		t.Error("still in the upper directory")
	}

	g = newLFGuest(t)
	g.overlays()
	g.write(target, "the image's own\n")
	g.write(cache, rc)
	if _, _, out = g.run("bake", lfImage, target, cache, "-", lfSum(rc)); !strings.HasPrefix(of(out), "SKIPPED image ") {
		t.Errorf("image has one:\n%s", out)
	}
	if _, ok := g.read(upperFile); ok || g.record("/system") != "" {
		t.Error("written although the image has one")
	}
}

// TestLibFixBakeRecordFails: the record is rewritten in one step (the whole new record renamed over it): a rewrite that
// does not take leaves the old record and the old library as they were (FAILED record), so the whole library stays
// ours and can still be unbaked; a delete whose record line cannot be taken out is a FAILED delete, done again later.
func TestLibFixBakeRecordFails(t *testing.T) {
	g := bakedBoot(t)
	g.reboot(lfNDK, lfVK)
	g.cache(lfNDK2)
	g.mountImage(lfImage, lfNDK2)
	before := g.record("/system")
	g.write("/mv.fail", "modavd-libfix.baked")
	if st, _, out := g.bake(lfNDK2); st[lfNDK.target] != "FAILED record" {
		t.Fatalf("bake: %v\n%s", st, out)
	}
	if g.record("/system") != before {
		t.Errorf("record changed: %q, was %q", g.record("/system"), before)
	}
	if u, _ := g.upper(lfNDK); u != lfNDK.fix {
		t.Errorf("upper file: %q, want the old fix", u)
	}
	if _, ok := g.read(strings.TrimSuffix(lfUpper["/system"], "/upper") + "/modavd-libfix.baked.tmp"); ok {
		t.Error("record .tmp left behind")
	}
	os.Remove(g.path("/mv.fail"))
	// a new record that reads back short (the write came out short)
	g.write("/cat.short", "modavd-libfix.baked.tmp")
	if st, _, out := g.bake(lfNDK2); st[lfNDK.target] != "FAILED record" || g.record("/system") != before {
		t.Fatalf("short record: %v %q\n%s", st, g.record("/system"), out)
	}
	os.Remove(g.path("/cat.short"))
	if st, _, out := g.bake(lfNDK2); st[lfNDK.target] != "BAKED "+lfSum(lfNDK2.fix) {
		t.Fatalf("bake again: %v\n%s", st, out)
	}

	g.write("/rm.fail", "modavd-libfix.baked")
	if st, _, out := g.run("unbake", lfNDK.target); st[lfNDK.target] != "FAILED delete" || g.record("/system") == "" {
		t.Fatalf("unbake: %v %q\n%s", st, g.record("/system"), out)
	}
	os.Remove(g.path("/rm.fail"))
	if st, _, out := g.run("unbake", lfNDK.target); st[lfNDK.target] != "UNBAKED" || g.record("/system") != "" {
		t.Errorf("unbake again: %v %q\n%s", st, g.record("/system"), out)
	}
}
