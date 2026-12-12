package guest

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"modavd/internal/testutil"
)

// ddGuest is a fake guest for modavd-dldisk.sh under a POSIX sh (Git's on Windows): MODAVD_DLDISK_ROOT is a temporary
// directory standing for /, with a fake /proc/self/mountinfo. Stubs on PATH:
//   - stat -c %u / %u:%g / %a and chown, chmod, chcon, ls -Zd keep owner, mode and label in <path>.owner / .mode /
//     .label next to the path;
//   - pgrep -u <uid> prints a pid when <root>/running lists the uid; pgrep -f finds nothing (no watcher);
//   - truncate makes the file, mke2fs writes "ext4" into it and logs the call, tune2fs -l prints the state in
//     <root>/fsstate (clean without it);
//   - losetup keeps its table in <root>/loops and refuses an image path of more than 63 bytes, as the toybox one of the
//     guest does; mount adds a line to mountinfo and logs its options, umount takes the
//     line out and frees the loop device of an image, as the kernel does;
//   - df reports <root>/free_kb (30 GB without it); nohup starts nothing;
//   - mke2fs logs every call in mke2fs.attempts, also a failing one;
//   - mke2fs, mount and umount fail (doing nothing) on a path containing what <root>/<name>.fail holds.
//
// What the "image" holds is simply the inner directory: it stays when the image is unmounted and goes when the script
// deletes the disk, like the real thing.
type ddGuest struct {
	t        *testing.T
	sh, root string
	env      []string
}

const (
	ddPkg   = "com.hypergryph.arknights"
	ddUID   = "10194"
	ddRel   = "/files/HGGameUpdate/HGDownload"
	ddMedia = "/data/media/0/Android/data"
	ddView  = "/mnt/user/0/emulated/0/Android/data"
	ddBase  = "/data/local/tmp/modavd-dldisk"
	ddLabel = "u:object_r:media_rw_data_file:s0"
)

func newDDGuest(t *testing.T) *ddGuest {
	t.Helper()
	testutil.SkipGuestShellOnWindows(t)
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	for _, tool := range []string{"grep", "find", "cut", "tr", "head", "awk", "cat", "cp", "rm", "mkdir", "rmdir"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skip("no " + tool)
		}
	}
	base := testutil.TempDir(t)
	if strings.ContainsAny(base, " \t") {
		t.Skip("the temporary directory has a space in its path (the guest's never do)")
	}
	g := &ddGuest{t: t, sh: sh, root: filepath.ToSlash(filepath.Join(base, "root"))}
	bin := filepath.Join(base, "bin")
	for _, d := range []string{bin, g.path("/data/local/tmp"), g.path("/data/data"), g.path(ddMedia), g.path(ddView)} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	g.write("/proc/self/mountinfo", "22 1 253:0 / / ro,relatime - ext4 /dev/root ro\n")
	g.write(ddMedia+".label", ddLabel)

	stub := func(name, body string) {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\nR=$MODAVD_DLDISK_ROOT\n"+body+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	fails := func(what, path string) string {
		return `f=$(cat "$R/` + what + `.fail" 2>/dev/null)
if [ -n "$f" ]; then case "` + path + `" in *"$f"*) echo "` + what + `: failed" >&2; exit 1 ;; esac; fi
`
	}
	stub("stat", `[ "$1" = -c ] && [ -e "$3" ] || exit 1
case "$2" in
%u) cut -d: -f1 "$3.owner" 2>/dev/null || echo 0 ;;
%u:%g) cat "$3.owner" 2>/dev/null || echo 0:0 ;;
%a) cat "$3.mode" 2>/dev/null || echo 755 ;;
*) echo "stat: unexpected $*" >&2; exit 1 ;;
esac`)
	stub("chown", `printf '%s\n' "$1" > "$2.owner"`)
	stub("chmod", `printf '%s\n' "$1" > "$2.mode"`)
	stub("chcon", `printf '%s\n' "$1" > "$2.label"`)
	stub("ls", `[ "$1" = -Zd ] || { echo "ls: unexpected $*" >&2; exit 1; }
[ -e "$2" ] || exit 1
echo "$(cat "$2.label" 2>/dev/null || echo u:object_r:unlabeled:s0) $2"`)
	stub("pgrep", `[ "$1" = -u ] || exit 1
grep -qx "$2" "$R/running" 2>/dev/null && echo 4242
exit 0`)
	stub("truncate", `[ "$1" = -s ] || exit 1
: > "$3"`)
	stub("mke2fs", `for a in "$@"; do img=$a; done
echo "$*" >> "$R/mke2fs.attempts"
`+fails("mke2fs", "$img")+`echo ext4 > "$img"
echo "$*" >> "$R/mke2fs.log"`)
	stub("tune2fs", `echo "Filesystem state:         $(cat "$R/fsstate" 2>/dev/null || echo clean)"`)
	stub("losetup", `case "$1" in
-a) cat "$R/loops" 2>/dev/null ;;
-f) [ ${#3} -gt $(( ${#R} + 63 )) ] && { echo "losetup: ${3#$R} > 64 bytes" >&2; exit 1; }
    n=$(( $(grep -c . "$R/loops" 2>/dev/null) + 7 ))
    echo "/dev/block/loop$n: [fd00]:12 (${3#$R})" >> "$R/loops"; echo "/dev/block/loop$n" ;;
-d) grep -v "^$2:" "$R/loops" > "$R/loops.new"; cp "$R/loops.new" "$R/loops" ;;
esac`)
	// mount -t ext4 -o <options> <device> <dir>, or mount -t overlay overlay -o <options> <dir>
	stub("mount", `[ "$1" = -t ] && [ $# = 6 ] || { echo "mount: unexpected $*" >&2; exit 1; }
if [ "$3" = -o ]; then opts=$4; dev=$5; else opts=$5; dev=$3; fi
dir=$6
`+fails("mount", "$2 $dir")+`echo "$2 $opts ${dir#$R}" >> "$R/mount.log"
echo "50 22 7:56 / ${dir#$R} rw,noatime - $2 $dev rw,$opts" >> "$R/proc/self/mountinfo"`)
	stub("umount", fails("umount", "$1")+`echo "${1#$R}" >> "$R/umount.log"
dev=$(grep " ${1#$R} " "$R/proc/self/mountinfo" | awk '{print $(NF-1)}')
grep -vF " ${1#$R} " "$R/proc/self/mountinfo" > "$R/mountinfo.new"; cp "$R/mountinfo.new" "$R/proc/self/mountinfo"
case "$dev" in /dev/block/loop*) grep -v "^$dev:" "$R/loops" > "$R/loops.new"; cp "$R/loops.new" "$R/loops" ;; esac
exit 0`)
	// "daemon" starts the watcher through nohup: here that starts nothing, so no loop is left running on the host
	stub("nohup", `exit 0`)
	stub("df", `echo "Filesystem 1K-blocks Used Available Use% Mounted on"
echo "/dev/block/dm-40 33109872 1 $(cat "$R/free_kb" 2>/dev/null || echo 30000000) 1% /data"`)
	g.env = append(os.Environ(), "MODAVD_DLDISK_ROOT="+g.root, "MODAVD_PS_STUBS="+filepath.ToSlash(bin))
	return g
}

func (g *ddGuest) path(p string) string { return filepath.FromSlash(g.root + p) }

func (g *ddGuest) write(p, data string) {
	g.t.Helper()
	if err := os.MkdirAll(filepath.Dir(g.path(p)), 0o755); err != nil {
		g.t.Fatal(err)
	}
	if err := os.WriteFile(g.path(p), []byte(data), 0o644); err != nil {
		g.t.Fatal(err)
	}
}

func (g *ddGuest) read(p string) string {
	b, _ := os.ReadFile(g.path(p))
	return strings.TrimSpace(strings.ReplaceAll(string(b), "\r", ""))
}

func (g *ddGuest) exists(p string) bool {
	_, err := os.Stat(g.path(p))
	return err == nil
}

func (g *ddGuest) mkdir(p string) {
	g.t.Helper()
	if err := os.MkdirAll(g.path(p), 0o755); err != nil {
		g.t.Fatal(err)
	}
}

func (g *ddGuest) remove(p string) {
	g.t.Helper()
	if err := os.RemoveAll(g.path(p)); err != nil {
		g.t.Fatal(err)
	}
}

// run runs `sh modavd-dldisk.sh <action>` and returns its output.
func (g *ddGuest) run(action string) string {
	g.t.Helper()
	b, err := Script(DownloadDisk)
	if err != nil {
		g.t.Fatal(err)
	}
	script := g.path("/data/local/tmp/modavd-dldisk.sh")
	if err := os.WriteFile(script, b, 0o644); err != nil {
		g.t.Fatal(err)
	}
	cmd := exec.Command(g.sh, "-c", stubbedSh, "sh", filepath.ToSlash(script), action)
	cmd.Env = g.env
	b, _ = cmd.CombinedOutput()
	out := strings.ReplaceAll(string(b), "\r", "")
	g.t.Logf("%s: %s", action, out) // shown when the test fails
	return out
}

func (g *ddGuest) mountedOn(p string) bool {
	return strings.Contains(g.read("/proc/self/mountinfo")+"\n", " "+p+" ")
}

// install makes the package's private data directory, which is how the script tells an installed app and its uid.
func (g *ddGuest) install() {
	g.mkdir("/data/data/" + ddPkg)
	g.write("/data/data/"+ddPkg+".owner", ddUID+":"+ddUID)
}

// launched makes the folders the app gets from the system at its first start, and the index the game writes there.
func (g *ddGuest) launched() {
	p := ddMedia
	for _, seg := range strings.Split(ddPkg+ddRel, "/") {
		p += "/" + seg
		g.mkdir(p)
		g.write(p+".owner", ddUID+":1078")
		g.write(p+".mode", "2770")
		g.write(p+".label", ddLabel)
	}
	g.write(ddMedia+"/"+ddPkg+ddRel+"/index.json", "{}")
}

func (g *ddGuest) calls(log string) int {
	if s := g.read("/" + log); s != "" {
		return strings.Count(s, "\n") + 1
	}
	return 0
}

// ddEntry is an entry of LIST in the script: package:folder:short name of the disk directory.
type ddEntry struct{ pkg, rel, short string }

// ddList reads LIST from the script itself.
func ddList(t *testing.T) []ddEntry {
	t.Helper()
	b, err := Script(DownloadDisk)
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`(?m)^LIST="([^"]*)"`).FindSubmatch(b)
	if m == nil {
		t.Fatal("no LIST in the script")
	}
	var list []ddEntry
	for _, e := range strings.Fields(string(m[1])) {
		f := strings.Split(e, ":")
		if len(f) != 3 || f[0] == "" || f[1] == "" || f[2] == "" {
			t.Fatalf("LIST entry %q is not package:folder:short", e)
		}
		list = append(list, ddEntry{f[0], f[1], f[2]})
	}
	return list
}

// ddShort is the directory name of a listed package's disk.
func ddShort(t *testing.T, pkg string) string {
	t.Helper()
	for _, e := range ddList(t) {
		if e.pkg == pkg {
			return e.short
		}
	}
	t.Fatalf("%s is not in LIST", pkg)
	return ""
}

const (
	ddShortMain = "ak"
	ddDisk      = ddBase + "/" + ddShortMain
	ddInner     = ddDisk + "/inner"
	ddLower     = ddMedia + "/" + ddPkg + ddRel
	ddOver      = ddView + "/" + ddPkg + ddRel
)

func (g *ddGuest) wantOnDisk(what string) {
	g.t.Helper()
	if !g.mountedOn(ddInner) || !g.mountedOn(ddOver) {
		g.t.Fatalf("%s: not on its disk; mountinfo:\n%s", what, g.read("/proc/self/mountinfo"))
	}
}

func (g *ddGuest) wantNoDisk(what string) {
	g.t.Helper()
	if g.mountedOn(ddInner) || g.mountedOn(ddOver) || g.exists(ddDisk) || g.exists(ddBase+"/"+ddPkg) {
		g.t.Fatalf("%s: a disk is there; mountinfo:\n%s", what, g.read("/proc/self/mountinfo"))
	}
}

func TestDownloadDiskNotInstalled(t *testing.T) {
	g := newDDGuest(t)
	if out := g.run("once"); strings.TrimSpace(out) != "" {
		t.Errorf("output %q", out)
	}
	g.wantNoDisk("nothing installed")
	if g.exists(ddMedia + "/" + ddPkg) {
		t.Error("made folders for a game that is not installed")
	}
	if out := g.run("status"); !strings.Contains(out, ddPkg+": not installed") || !strings.Contains(out, "watchers: \n") {
		t.Errorf("status %q", out)
	}
}

// Every game on the list gets a disk of its own, on its own folder.
func TestDownloadDiskEveryListedGame(t *testing.T) {
	g := newDDGuest(t)
	list := ddList(t)
	if len(list) < 3 {
		t.Fatalf("LIST has %d entries", len(list))
	}
	for n, e := range list {
		g.mkdir("/data/data/" + e.pkg)
		g.write("/data/data/"+e.pkg+".owner", "1019"+string(rune('4'+n))+":1019"+string(rune('4'+n)))
	}
	out := g.run("once")
	for _, e := range list {
		if !g.mountedOn(ddBase+"/"+e.short+"/inner") || !g.mountedOn(ddView+"/"+e.pkg+"/"+e.rel) {
			t.Errorf("%s: not on its disk; mountinfo:\n%s", e.pkg, g.read("/proc/self/mountinfo"))
		}
		if !strings.Contains(out, e.pkg+": disk mounted (new image)") {
			t.Errorf("%s: output %q", e.pkg, out)
		}
	}
	if g.calls("mke2fs.log") != len(list) {
		t.Errorf("%d images made", g.calls("mke2fs.log"))
	}
}

// The guest's losetup takes an image path of 63 bytes at most (ModAVD/ModAVD#473): the directory of every game is a short
// name, and the names differ.
func TestDownloadDiskImagePathsFitLosetup(t *testing.T) {
	seen := map[string]string{}
	for _, e := range ddList(t) {
		img := ddBase + "/" + e.short + "/dl.img"
		if len(img) > 63 {
			t.Errorf("%s: %s is %d bytes", e.pkg, img, len(img))
		}
		if strings.ContainsAny(e.short, "/. ") {
			t.Errorf("%s: short name %q", e.pkg, e.short)
		}
		if other, dup := seen[e.short]; dup {
			t.Errorf("%s and %s share the directory %q", e.pkg, other, e.short)
		}
		seen[e.short] = e.pkg
	}
}

// The Bilibili build of Arknights: its package name made the old image path 70 bytes, which losetup refused.
func TestDownloadDiskBilibili(t *testing.T) {
	const pkg = "com.hypergryph.arknights.bilibili"
	g := newDDGuest(t)
	g.mkdir("/data/data/" + pkg)
	g.write("/data/data/"+pkg+".owner", "10195:10195")
	out := g.run("once")
	short := ddShort(t, pkg)
	if !g.mountedOn(ddBase+"/"+short+"/inner") || !g.mountedOn(ddView+"/"+pkg+ddRel) {
		t.Errorf("not on its disk; mountinfo:\n%s", g.read("/proc/self/mountinfo"))
	}
	if !strings.Contains(out, pkg+": disk mounted (new image)") || strings.Contains(out, "does not mount") {
		t.Errorf("output %q", out)
	}
	if st := g.run("status"); !strings.Contains(st, pkg+": on its disk") {
		t.Errorf("status %q", st)
	}
}

// A disk made under the package name (before the short names) moves with the download in it.
func TestDownloadDiskMigratesOldDirectory(t *testing.T) {
	oldDir := ddBase + "/" + ddPkg
	setup := func(g *ddGuest) {
		g.install()
		g.launched()
		g.write(oldDir+"/dl.img", "ext4\n")
		g.write(oldDir+"/inner/upper/file_1/download/a.downloading", "in flight")
		g.mkdir(oldDir + "/inner/lower")
		g.mkdir(oldDir + "/inner/work")
	}

	g := newDDGuest(t)
	setup(g)
	// the image is still attached to a loop device, as after a lost mount
	g.write("/loops", "/dev/block/loop9: [fd00]:12 ("+oldDir+"/dl.img)\n")
	out := g.run("once")
	g.wantOnDisk("migrated")
	if !strings.Contains(out, "disk mounted (kept image)") || g.calls("mke2fs.log") != 0 {
		t.Errorf("output %q, %d mke2fs", out, g.calls("mke2fs.log"))
	}
	if g.read(ddInner+"/upper/file_1/download/a.downloading") != "in flight" {
		t.Error("the download in flight is gone")
	}
	if g.exists(oldDir) {
		t.Error("the old directory is still there")
	}
	if strings.Contains(g.read("/loops"), oldDir) {
		t.Errorf("the old loop device is still attached: %q", g.read("/loops"))
	}

	// both there: the new one rules, the old one goes
	g = newDDGuest(t)
	setup(g)
	g.write(ddDisk+"/dl.img", "ext4\n")
	g.write(ddInner+"/upper/new.txt", "new")
	g.run("once")
	g.wantOnDisk("both directories")
	if g.exists(oldDir) || g.read(ddInner+"/upper/new.txt") != "new" || g.exists(ddInner+"/upper/file_1") {
		t.Error("the old directory was not dropped, or the new one was touched")
	}

	// the old disk is still under the game's folder: left alone, and no second disk beside it
	g = newDDGuest(t)
	setup(g)
	base := g.read("/proc/self/mountinfo") + "\n"
	g.write(oldDir+"/view", g.root+ddOver+"\n")
	g.write("/proc/self/mountinfo", base+"50 22 7:56 / "+oldDir+"/inner rw,noatime - ext4 /dev/block/loop9 rw\n"+
		"51 22 0:60 / "+ddOver+" rw,relatime - overlay overlay rw\n")
	// the app's data was cleared under it: without the old disk in the way the script would make a disk here
	g.remove(ddMedia + "/" + ddPkg + "/files")
	for _, action := range []string{"once", "off"} {
		g.run(action)
		if !g.exists(oldDir+"/inner/upper/file_1/download/a.downloading") || g.exists(ddDisk) || g.calls("mke2fs.log") != 0 {
			t.Errorf("%s: old disk there %v, new directory %v, %d mke2fs", action,
				g.exists(oldDir+"/inner/upper/file_1/download/a.downloading"), g.exists(ddDisk), g.calls("mke2fs.log"))
		}
	}

	// the folder lost its mount (the shared storage came back), the old image is still mounted: the image is let go
	// and moves, and the download in it carries on
	g.launched()
	g.write("/proc/self/mountinfo", base+"50 22 7:56 / "+oldDir+"/inner rw,noatime - ext4 /dev/block/loop9 rw\n")
	out = g.run("once")
	g.wantOnDisk("old image still mounted")
	if !strings.Contains(out, "disk mounted (kept image)") || g.calls("mke2fs.log") != 0 || g.exists(oldDir) ||
		g.read(ddInner+"/upper/file_1/download/a.downloading") != "in flight" {
		t.Errorf("output %q, %d mke2fs, old directory %v", out, g.calls("mke2fs.log"), g.exists(oldDir))
	}

	// the old image does not unmount: nothing is made this pass
	g = newDDGuest(t)
	setup(g)
	g.write("/proc/self/mountinfo", g.read("/proc/self/mountinfo")+"\n50 22 7:56 / "+oldDir+"/inner rw,noatime - ext4 /dev/block/loop9 rw\n")
	g.write("/umount.fail", oldDir+"/inner")
	g.run("once")
	if !g.exists(oldDir+"/dl.img") || g.exists(ddDisk) || g.calls("mke2fs.log") != 0 {
		t.Error("the old disk could not be let go and something was made or moved")
	}

	// the game is gone: the old directory does not stay either, with "once" or "off"
	for _, action := range []string{"once", "off"} {
		g = newDDGuest(t)
		g.write(oldDir+"/dl.img", "ext4\n")
		g.mkdir(oldDir + "/inner")
		g.run(action)
		if g.exists(oldDir) || g.exists(ddDisk) {
			t.Errorf("%s: a disk directory is left", action)
		}
	}
}

// Installed and never started: the folders are made as the system makes them, so the disk is there before the game's
// first download.
func TestDownloadDiskBeforeFirstStart(t *testing.T) {
	g := newDDGuest(t)
	g.install()
	out := g.run("once")
	g.wantOnDisk("installed, never started")
	if !strings.Contains(out, ddPkg+": disk mounted (new image)") {
		t.Errorf("output %q", out)
	}
	p := ddMedia
	for _, seg := range strings.Split(ddPkg+ddRel, "/") {
		p += "/" + seg
		if g.read(p+".owner") != ddUID+":1078" || g.read(p+".mode") != "2770" || g.read(p+".label") != ddLabel {
			t.Errorf("%s: owner %q mode %q label %q", p, g.read(p+".owner"), g.read(p+".mode"), g.read(p+".label"))
		}
	}
	for _, layer := range []string{"/lower", "/upper"} {
		q := ddInner + layer
		if g.read(q+".owner") != ddUID+":1078" || g.read(q+".mode") != "2770" || g.read(q+".label") != ddLabel {
			t.Errorf("%s: owner %q mode %q label %q", q, g.read(q+".owner"), g.read(q+".mode"), g.read(q+".label"))
		}
	}
	log := g.read("/mount.log")
	if !strings.Contains(log, "ext4 noatime,data=journal,commit=3,discard "+ddInner) {
		t.Errorf("image mount: %q", log)
	}
	if !strings.Contains(log, "overlay lowerdir="+g.root+ddInner+"/lower,upperdir="+g.root+ddInner+"/upper,workdir="+
		g.root+ddInner+"/work,volatile "+ddOver) {
		t.Errorf("overlay mount: %q", log)
	}
	if g.read(ddDisk+"/dl.img.mode") != "600" {
		t.Errorf("image mode %q", g.read(ddDisk+"/dl.img.mode"))
	}
	if out := g.run("status"); !strings.Contains(out, ddPkg+": on its disk") {
		t.Errorf("status %q", out)
	}
	// the next pass has nothing to do
	if out := g.run("once"); strings.TrimSpace(out) != "" || g.calls("mke2fs.log") != 1 || g.calls("mount.log") != 2 {
		t.Errorf("second pass: output %q, %d mke2fs, %d mounts", out, g.calls("mke2fs.log"), g.calls("mount.log"))
	}
}

func TestDownloadDiskNeverUnderARunningGame(t *testing.T) {
	g := newDDGuest(t)
	g.install()
	g.launched()
	g.write("/running", ddUID+"\n")
	g.run("once")
	g.wantNoDisk("game running")
	if out := g.run("status"); !strings.Contains(out, ddPkg+": nothing done yet") {
		t.Errorf("status %q", out)
	}
	// it has exited: the folder holds only the game's index, the disk goes on
	g.remove("/running")
	g.run("once")
	g.wantOnDisk("game exited")
}

// A download that began in the plain folder stays there; a disk left from before is stale by then and goes.
func TestDownloadDiskLeavesAPlainDownloadAlone(t *testing.T) {
	g := newDDGuest(t)
	g.install()
	g.launched()
	g.run("once")
	g.wantOnDisk("first pass")
	// next boot (nothing mounted), and the plain folder has a package in flight
	g.write("/proc/self/mountinfo", "22 1 253:0 / / ro,relatime - ext4 /dev/root ro\n")
	g.write("/loops", "")
	g.write(ddLower+"/file_1/download/a.downloading", "partial")
	out := g.run("once")
	g.wantNoDisk("plain download under way")
	if !strings.Contains(out, "a download is under way in the plain folder") {
		t.Errorf("output %q", out)
	}
	if g.read(ddLower+"/file_1/download/a.downloading") != "partial" {
		t.Error("the plain download was touched")
	}
	// done and cleaned up by the game: only the index is left
	g.remove(ddLower + "/file_1")
	g.run("once")
	g.wantOnDisk("plain download finished")
	if g.calls("mke2fs.log") != 2 {
		t.Errorf("%d images made, want a new one after the stale one went", g.calls("mke2fs.log"))
	}
}

// After a stop of any kind the image is attached again as it is (the kernel replays its journal at mount), and the
// marker of the last volatile mount is taken away first.
func TestDownloadDiskComesBackAfterReboot(t *testing.T) {
	g := newDDGuest(t)
	g.install()
	g.launched()
	g.run("once")
	g.write(ddInner+"/upper/file_1/download/a.downloading", "in flight")
	g.write(ddInner+"/work/work/incompat/volatile/dirty", "")
	g.write("/proc/self/mountinfo", "22 1 253:0 / / ro,relatime - ext4 /dev/root ro\n")
	g.write("/loops", "")
	out := g.run("daemon")
	g.wantOnDisk("after reboot")
	if !strings.Contains(out, "disk mounted (kept image)") || g.calls("mke2fs.log") != 1 {
		t.Errorf("output %q, %d mke2fs", out, g.calls("mke2fs.log"))
	}
	if g.read(ddInner+"/upper/file_1/download/a.downloading") != "in flight" {
		t.Error("the download in flight is gone")
	}
	if g.exists(ddInner + "/work/work/incompat") {
		t.Error("the volatile marker is still there")
	}
}

func TestDownloadDiskUninstalled(t *testing.T) {
	g := newDDGuest(t)
	g.install()
	g.launched()
	g.run("once")
	g.wantOnDisk("installed")
	g.remove("/data/data/" + ddPkg)
	g.remove(ddMedia + "/" + ddPkg)
	out := g.run("once")
	g.wantNoDisk("uninstalled")
	if !strings.Contains(out, "not installed any more, disk removed") {
		t.Errorf("output %q", out)
	}
}

// App data cleared: the folder under the mount is gone. Whatever the image holds belongs to the app's earlier life.
func TestDownloadDiskAppDataCleared(t *testing.T) {
	g := newDDGuest(t)
	g.install()
	g.launched()
	g.run("once")
	g.write(ddInner+"/upper/file_1/x.json", "old task")
	g.remove(ddMedia + "/" + ddPkg)
	// not while the game runs
	g.write("/running", ddUID+"\n")
	g.run("once")
	if !g.mountedOn(ddOver) {
		t.Fatal("unmounted under a running game")
	}
	g.remove("/running")
	g.run("once")
	g.wantOnDisk("after the data was cleared")
	if g.exists(ddInner+"/upper/file_1") || g.calls("mke2fs.log") != 2 {
		t.Errorf("the old image was kept (%d mke2fs)", g.calls("mke2fs.log"))
	}
	if !g.exists(ddLower) {
		t.Error("the folder was not made again")
	}

	// the same found at boot: the data was cleared, then the instance was stopped before a pass saw it
	g.write(ddInner+"/upper/file_2/y.json", "task of the earlier life")
	g.remove(ddMedia + "/" + ddPkg)
	g.write("/proc/self/mountinfo", "22 1 253:0 / / ro,relatime - ext4 /dev/root ro\n")
	g.write("/loops", "")
	g.run("once")
	g.wantOnDisk("at the boot after the data was cleared")
	if g.exists(ddInner+"/upper/file_2") || g.calls("mke2fs.log") != 3 {
		t.Errorf("the old image was kept at boot (%d mke2fs)", g.calls("mke2fs.log"))
	}
}

func TestDownloadDiskBadImage(t *testing.T) {
	// does not mount: removed in this pass, a new one in the next
	g := newDDGuest(t)
	g.install()
	g.launched()
	g.run("once")
	g.write("/proc/self/mountinfo", "22 1 253:0 / / ro,relatime - ext4 /dev/root ro\n")
	g.write("/loops", "")
	g.write("/mount.fail", "ext4")
	out := g.run("once")
	g.wantNoDisk("image does not mount")
	if !strings.Contains(out, "the image does not mount (mount: failed), starting a new one") {
		t.Errorf("output %q", out)
	}
	g.remove("/mount.fail")
	g.run("once")
	g.wantOnDisk("new image")

	// marked with errors (its journal was aborted, e.g. /data ran full): not mounted at all
	g.write("/proc/self/mountinfo", "22 1 253:0 / / ro,relatime - ext4 /dev/root ro\n")
	g.write("/loops", "")
	g.write("/fsstate", "not clean with errors")
	n := g.calls("mount.log")
	out = g.run("once")
	if !strings.Contains(out, "the image has file system errors, starting a new one") {
		t.Errorf("output %q", out)
	}
	g.remove("/fsstate")
	g.run("once")
	g.wantOnDisk("after the image with errors")
	if g.calls("mount.log") != n+2 || g.calls("mke2fs.log") != 3 {
		t.Errorf("%d mounts since, %d mke2fs", g.calls("mount.log")-n, g.calls("mke2fs.log"))
	}

	// went read-only while mounted: replaced once the game is not running
	mi := strings.Replace(g.read("/proc/self/mountinfo"), ddInner+" rw,noatime", ddInner+" ro,noatime", 1)
	g.write("/proc/self/mountinfo", mi+"\n")
	g.write("/running", ddUID+"\n")
	g.run("once")
	if !g.mountedOn(ddOver) {
		t.Fatal("unmounted under a running game")
	}
	g.remove("/running")
	g.run("once")
	g.wantOnDisk("after the read-only image")
	if g.calls("mke2fs.log") != 4 {
		t.Errorf("%d mke2fs, want a new image", g.calls("mke2fs.log"))
	}
}

func TestDownloadDiskCannotBeMade(t *testing.T) {
	// no shared storage yet
	g := newDDGuest(t)
	g.install()
	g.launched()
	g.remove("/mnt/user")
	g.run("once")
	g.wantNoDisk("no shared storage")
	g.mkdir(ddView)

	// /data nearly full
	g.write("/free_kb", "2097151")
	g.run("once")
	g.wantNoDisk("less than 2 GB free")
	if out := g.run("status"); !strings.Contains(out, "less than 2 GB free on /data, no disk") {
		t.Errorf("status %q", out)
	}
	g.write("/free_kb", "2097152")

	// mke2fs fails: nothing is left behind
	g.write("/mke2fs.fail", "dl.img")
	g.run("once")
	g.wantNoDisk("mke2fs failed")
	g.remove("/mke2fs.fail")

	// the overlay does not mount: the image is not left mounted either
	g.write("/mount.fail", "overlay")
	g.run("once")
	if g.mountedOn(ddInner) || g.mountedOn(ddOver) {
		t.Errorf("after a failed overlay mount:\n%s", g.read("/proc/self/mountinfo"))
	}
	if st := g.run("status"); !strings.Contains(st, "cannot mount the disk on") || !strings.Contains(st, "(mount: failed)") {
		t.Errorf("status %q", st)
	}
	g.remove("/mount.fail")
	g.run("once")
	g.wantOnDisk("in the end")
}

func TestDownloadDiskGivesUpAfterThreeFailures(t *testing.T) {
	g := newDDGuest(t)
	g.install()
	g.launched()
	g.write("/mke2fs.fail", "dl.img")
	for i := 0; i < 3; i++ {
		g.run("once")
	}
	if n := g.calls("mke2fs.attempts"); n != 3 {
		t.Fatalf("%d mke2fs attempts in three passes", n)
	}
	want := "the disk failed 3 times, no more tries until the next boot (last: cannot make the image)"
	if st := g.run("status"); !strings.Contains(st, want) {
		t.Fatalf("status %q", st)
	}
	// later passes do not try, even once the cause is gone
	g.remove("/mke2fs.fail")
	for i := 0; i < 3; i++ {
		g.run("once")
	}
	g.wantNoDisk("given up")
	if n := g.calls("mke2fs.attempts"); n != 3 {
		t.Errorf("%d mke2fs attempts, want 3", n)
	}
	if st := g.run("status"); !strings.Contains(st, want) {
		t.Errorf("status %q", st)
	}
	// the next boot: the daemon clears the count and tries again
	g.run("daemon")
	g.wantOnDisk("after the next boot")
	if st := g.run("status"); !strings.Contains(st, ddPkg+": on its disk") {
		t.Errorf("status %q", st)
	}
}

// The game is uninstalled after the tries ran out. The failed image left no directory, yet the count must go, so the
// game installed again in the same boot gets its tries back.
func TestDownloadDiskUninstallAfterGivingUpForgetsFailures(t *testing.T) {
	g := newDDGuest(t)
	g.install()
	g.launched()
	g.write("/mke2fs.fail", "dl.img")
	for i := 0; i < 3; i++ {
		g.run("once")
	}
	if n := g.calls("mke2fs.attempts"); n != 3 {
		t.Fatalf("%d mke2fs attempts in three passes", n)
	}
	if !g.exists(ddBase + "/." + ddPkg + ".fails") {
		t.Fatal("no failure count after three failures")
	}
	g.remove("/data/data/" + ddPkg)
	g.remove(ddMedia + "/" + ddPkg)
	g.run("once")
	if g.exists(ddBase+"/."+ddPkg+".fails") || g.exists(ddBase+"/."+ddPkg+".note") {
		t.Error("the failure count outlived the uninstall")
	}
	// installed again, the cause gone: it tries again and the disk is there
	g.remove("/mke2fs.fail")
	g.install()
	g.launched()
	g.run("once")
	if n := g.calls("mke2fs.attempts"); n != 4 {
		t.Errorf("%d mke2fs attempts, want 4 after the reinstall", n)
	}
	g.wantOnDisk("reinstalled")
}

// Even without a disk directory after a failed image creation, off clears both files.
func TestDownloadDiskOffForgetsFailuresWithoutDisk(t *testing.T) {
	g := newDDGuest(t)
	g.install()
	g.launched()
	g.write("/mke2fs.fail", "dl.img")
	g.run("once")
	g.wantNoDisk("image creation failed")
	prefix := ddBase + "/." + ddPkg
	if !g.exists(prefix+".fails") || !g.exists(prefix+".note") {
		t.Fatal("missing failure count or note after a failure")
	}
	if st := g.run("status"); !strings.Contains(st, ddPkg+": cannot make the image") {
		t.Fatalf("status before off: %q", st)
	}
	g.run("off")
	if g.exists(prefix+".fails") || g.exists(prefix+".note") {
		t.Error("off left the failure count or note")
	}
	if st := g.run("status"); !strings.Contains(st, ddPkg+": nothing done yet") {
		t.Errorf("status after off: %q", st)
	}
}

func TestDownloadDiskFailureCountResetsOnSuccess(t *testing.T) {
	g := newDDGuest(t)
	g.install()
	g.launched()
	// two failures, a success, two more failures: still trying
	g.write("/mount.fail", "overlay")
	g.run("once")
	g.run("once")
	g.remove("/mount.fail")
	g.run("once")
	g.wantOnDisk("success after two failures")
	if g.exists(ddBase + "/." + ddPkg + ".fails") {
		t.Error("the count stays after a success")
	}
	g.write("/proc/self/mountinfo", "22 1 253:0 / / ro,relatime - ext4 /dev/root ro\n")
	g.write("/loops", "")
	g.write("/mount.fail", "overlay")
	g.run("once")
	g.run("once")
	g.remove("/mount.fail")
	g.run("once")
	g.wantOnDisk("two more failures do not end the tries")
}

func TestDownloadDiskGiveUpIsPerGame(t *testing.T) {
	g := newDDGuest(t)
	g.install()
	g.launched()
	// a second listed game, installed and launched
	other := ""
	for _, e := range ddList(t) {
		if e.pkg != ddPkg {
			other = e.pkg
			break
		}
	}
	if other == "" {
		t.Skip("one listed game only")
	}
	g.mkdir("/data/data/" + other)
	g.write("/data/data/"+other+".owner", "10195:10195")
	for _, e := range ddList(t) {
		if e.pkg != other {
			continue
		}
		p := ddMedia
		for _, seg := range strings.Split(other+"/"+e.rel, "/") {
			p += "/" + seg
			g.mkdir(p)
			g.write(p+".owner", "10195:1078")
			g.write(p+".mode", "2770")
			g.write(p+".label", ddLabel)
		}
	}
	// only the first game's images fail
	g.write("/mke2fs.fail", "/"+ddShortMain+"/")
	for i := 0; i < 4; i++ {
		g.run("once")
	}
	st := g.run("status")
	if !strings.Contains(st, ddPkg+": the disk failed 3 times") {
		t.Errorf("status %q", st)
	}
	if !strings.Contains(st, other+": on its disk") {
		t.Errorf("the other game is affected: %q", st)
	}
}

func TestDownloadDiskOff(t *testing.T) {
	g := newDDGuest(t)
	g.install()
	g.launched()
	g.run("once")
	g.write(ddInner+"/upper/index.json", `{"task":1}`)
	g.write(ddInner+"/upper/file_1/download/a.downloading", "in flight")

	// a running game keeps its disk
	g.write("/running", ddUID+"\n")
	out := g.run("off")
	g.wantOnDisk("off, game running")
	if !strings.Contains(out, "running, its disk stays until the next boot") {
		t.Errorf("output %q", out)
	}

	// otherwise the downloads in flight go back into the plain folder and the disk goes
	g.remove("/running")
	out = g.run("off")
	g.wantNoDisk("off")
	if !strings.Contains(out, ddPkg+": disk removed") {
		t.Errorf("output %q", out)
	}
	if g.read(ddLower+"/index.json") != `{"task":1}` || g.read(ddLower+"/file_1/download/a.downloading") != "in flight" {
		t.Errorf("plain folder: index %q, package %q", g.read(ddLower+"/index.json"), g.read(ddLower+"/file_1/download/a.downloading"))
	}

	// the same from an image that is not mounted (off at the boot after it was in use)
	g.run("once")
	g.wantNoDisk("a download now sits in the plain folder")
	g.remove(ddLower + "/file_1")
	g.run("once")
	g.wantOnDisk("on again")
	g.write(ddInner+"/upper/file_2/download/b.downloading", "second")
	g.write("/proc/self/mountinfo", "22 1 253:0 / / ro,relatime - ext4 /dev/root ro\n")
	g.write("/loops", "")
	g.run("off")
	g.wantNoDisk("off after a reboot")
	if g.read(ddLower+"/file_2/download/b.downloading") != "second" {
		t.Error("the download in the unmounted image was not copied back")
	}

	// the copy fails (unmount refused): the disk and what it holds stay
	g.remove(ddLower + "/file_2")
	g.run("once")
	g.write(ddInner+"/upper/file_3/c.downloading", "third")
	g.write("/umount.fail", ddOver)
	out = g.run("off")
	if !g.exists(ddInner+"/upper/file_3/c.downloading") || !strings.Contains(out, "disk in use, kept") {
		t.Errorf("after a refused unmount: output %q", out)
	}
}
