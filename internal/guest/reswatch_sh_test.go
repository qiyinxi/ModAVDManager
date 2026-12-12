package guest

import (
	"crypto/md5"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"modavd/internal/testutil"
)

// rwGuest is a fake guest for modavd-reswatch.sh under a POSIX sh (Git's on Windows): MODAVD_RESWATCH_ROOT is a
// temporary directory standing for /, with fake /proc/uptime, /proc/meminfo, /proc/pressure/memory and
// /proc/<pid>/cmdline. md5sum, stat -c '%s %Y', date, awk, sort and the rest are the real ones. Stubs on PATH:
//   - stat -c %u reads the owner from <path>.owner (the package's uid), other formats go to the real stat;
//   - pgrep -u <uid> and pgrep -f <text> look up <root>/procs, lines "<pid> <uid> <command line>" (no file: nothing
//     runs), -f by substring;
//   - logcat logs its arguments to <root>/logcat.args and prints <root>/logcat.out, then ends (one session);
//     logcat -b kernel prints "kernel via logcat";
//   - md5sum fails like the real one ("md5sum: <file>: <error>", exit 1) for a file whose path contains the first
//     word of a line of <root>/md5fail, the rest of that line being the error; otherwise it is the real one;
//   - dmesg prints <root>/dmesg; nohup logs what it would start to <root>/nohup.log and starts nothing.
//
// The script's /system/bin/log is not there: what it says is checked on its standard output, which carries the same
// lines.
type rwGuest struct {
	t          *testing.T
	sh, root   string
	script     string
	env        []string
	uptimeSecs int
}

const (
	rwPkg   = "com.hypergryph.arknights"
	rwBili  = "com.hypergryph.arknights.bilibili"
	rwUID   = "10194"
	rwPid   = "4242"
	rwBase  = "/data/local/tmp/modavd-reswatch"
	rwMedia = "/data/media/0/Android/data/" + rwPkg + "/files"
	rwFuse  = "/mnt/user/0/emulated/0/Android/data/" + rwPkg + "/files"
	rwGame  = "/proc/" + rwPid + "/root/storage/emulated/0/Android/data/" + rwPkg + "/files"
	// rwT is the mtime the test files get (seconds since the epoch)
	rwT = int64(1764400000)
	// rwArgs is how errwatch must call logcat
	rwArgs = "-v threadtime -b main -T 1 -s Unity:E"
)

func newRWGuest(t *testing.T) *rwGuest {
	t.Helper()
	testutil.SkipGuestShellOnWindows(t)
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	for _, tool := range []string{"md5sum", "stat", "awk", "sort", "grep", "cut", "tr", "head", "tail", "sed", "date", "cat",
		"mv", "rm", "mkdir"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skip("no " + tool)
		}
	}
	base := testutil.TempDir(t)
	if strings.ContainsAny(base, " \t") {
		t.Skip("the temporary directory has a space in its path (the guest's never do)")
	}
	// the script needs toybox's (GNU-style) stat -c; BSD stat on macOS has no -c
	if err := exec.Command("stat", "-c", "%s %Y %i %Z %y", base).Run(); err != nil {
		t.Skip("stat has no -c (not GNU or toybox stat)")
	}
	g := &rwGuest{t: t, sh: sh, root: filepath.ToSlash(filepath.Join(base, "root"))}
	bin := filepath.Join(base, "bin")
	for _, d := range []string{bin, g.path("/data/local/tmp"), g.path("/data/data"), g.path("/proc/sys/vm")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	g.setUptime(100)
	g.write("/proc/sys/kernel/random/boot_id", "boot-1\n")
	g.write("/proc/meminfo", "MemTotal:        8000000 kB\nMemFree:          100000 kB\nMemAvailable:    2000000 kB\n"+
		"Buffers:           10000 kB\nCached:          1500000 kB\nSwapCached:            0 kB\nSwapFree:        4000000 kB\n")
	g.write("/proc/pressure/memory", "some avg10=1.00 avg60=0.50 avg300=0.10 total=12345\nfull avg10=0.00 avg60=0.00 avg300=0.00 total=10\n")

	stub := func(name, body string) {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\nR=$MODAVD_RESWATCH_ROOT\n"+body+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// the stub directory is the first PATH entry (stubbedSh): without it, stat is the real one
	stub("stat", `if [ "$1" = -c ] && [ "$2" = %u ]; then
    [ -e "$3" ] || exit 1
    cut -d: -f1 "$3.owner" 2>/dev/null || echo 0
    exit 0
fi
PATH=${PATH#*:}
exec stat "$@"`)
	stub("pgrep", `[ -f "$R/procs" ] || exit 1
case "$1" in
-u) awk -v u="$2" '$2 == u { print $1 }' "$R/procs" ;;
-f) while read -r pid uid cmd; do case "$cmd" in *"$2"*) echo "$pid" ;; esac; done < "$R/procs" ;;
*) echo "pgrep: unexpected $*" >&2; exit 2 ;;
esac
exit 0`)
	stub("logcat", `if [ "$1" = -b ]; then echo "kernel via logcat"; exit 0; fi
echo "$*" >> "$R/logcat.args"
cat "$R/logcat.out" 2>/dev/null
exit 0`)
	stub("md5sum", `if [ -f "$R/md5fail" ]; then
    while read -r part err; do
        case "$1" in *"$part"*) echo "md5sum: $1: $err" >&2; exit 1 ;; esac
    done < "$R/md5fail"
fi
PATH=${PATH#*:}
exec md5sum "$@"`)
	stub("dmesg", `cat "$R/dmesg" 2>/dev/null; exit 0`)
	stub("nohup", `echo "$*" >> "$R/nohup.log"; exit 0`)
	g.env = append(os.Environ(), "MODAVD_RESWATCH_ROOT="+g.root, "MODAVD_PS_STUBS="+filepath.ToSlash(bin))

	b, err := Script(ResWatch)
	if err != nil {
		t.Fatal(err)
	}
	g.script = g.path("/data/local/tmp/modavd-reswatch.sh")
	if err := os.WriteFile(g.script, b, 0o644); err != nil {
		t.Fatal(err)
	}
	return g
}

func (g *rwGuest) path(p string) string { return filepath.FromSlash(g.root + p) }

func (g *rwGuest) write(p, data string) {
	g.t.Helper()
	if err := os.MkdirAll(filepath.Dir(g.path(p)), 0o755); err != nil {
		g.t.Fatal(err)
	}
	if err := os.WriteFile(g.path(p), []byte(data), 0o644); err != nil {
		g.t.Fatal(err)
	}
}

func (g *rwGuest) read(p string) string {
	b, _ := os.ReadFile(g.path(p))
	return strings.TrimSpace(strings.ReplaceAll(string(b), "\r", ""))
}

func (g *rwGuest) exists(p string) bool {
	_, err := os.Stat(g.path(p))
	return err == nil
}

func (g *rwGuest) remove(p string) {
	g.t.Helper()
	if err := os.RemoveAll(g.path(p)); err != nil {
		g.t.Fatal(err)
	}
}

// put writes a watched file as the view at dir sees it, with the mtime rwT+dt.
func (g *rwGuest) put(dir, name, data string, dt int64) {
	g.t.Helper()
	g.write(dir+"/"+name, data)
	mt := time.Unix(rwT+dt, 0)
	if err := os.Chtimes(g.path(dir+"/"+name), mt, mt); err != nil {
		g.t.Fatal(err)
	}
}

func (g *rwGuest) setUptime(s int) {
	g.uptimeSecs = s
	g.write("/proc/uptime", fmt.Sprintf("%d.25 %d.00\n", s, s*3))
}

// install makes the package's private data directory, which is how the script tells an installed app and its uid.
func (g *rwGuest) install(pkg, uid string) {
	g.t.Helper()
	if err := os.MkdirAll(g.path("/data/data/"+pkg), 0o755); err != nil {
		g.t.Fatal(err)
	}
	g.write("/data/data/"+pkg+".owner", uid+":"+uid)
}

// process makes a process: listed for pgrep, with its command line under /proc.
func (g *rwGuest) process(pid, uid, cmdline string) {
	g.t.Helper()
	old, _ := os.ReadFile(g.path("/procs"))
	g.write("/procs", string(old)+pid+" "+uid+" "+cmdline+"\n")
	g.write("/proc/"+pid+"/cmdline", strings.ReplaceAll(cmdline, " ", "\x00")+"\x00")
}

// files puts the same resource files into every given view.
func (g *rwGuest) files(views ...string) {
	for _, v := range views {
		g.put(v, "Bundles/a.idx", "index-a", 0)
		g.put(v, "Bundles/b.idx", "index-bb", 0)
		g.put(v, "Bundles/hot_update_list.json", `{"versionId":"1"}`, 0)
		g.put(v, "Bundles/persistent_res_list.json", `{"abInfos":[]}`, 0)
	}
}

// run runs `sh modavd-reswatch.sh <args>` and returns its output.
func (g *rwGuest) run(args ...string) string {
	g.t.Helper()
	cmd := exec.Command(g.sh, append([]string{"-c", stubbedSh, "sh", filepath.ToSlash(g.script)}, args...)...)
	cmd.Env = g.env
	b, _ := cmd.CombinedOutput()
	out := strings.ReplaceAll(string(b), "\r", "")
	g.t.Logf("%s: %s", strings.Join(args, " "), out) // shown when the test fails
	return out
}

func md5Of(s string) string {
	sum := md5.Sum([]byte(s))
	return hex.EncodeToString(sum[:])
}

func rwLines(out, part string) []string {
	var lines []string
	for _, l := range strings.Split(out, "\n") {
		if strings.Contains(l, part) {
			lines = append(lines, l)
		}
	}
	return lines
}

func TestResWatchNotInstalled(t *testing.T) {
	g := newRWGuest(t)
	g.files(rwMedia) // files left without the app (never happens, but nothing is read without it)
	if out := g.run("once"); strings.TrimSpace(out) != "" {
		t.Errorf("once: %q", out)
	}
	if g.exists(rwBase + "/" + rwPkg + ".state") {
		t.Error("state kept for a package that is not installed")
	}
	if out := g.run("status"); !strings.Contains(out, rwPkg+": not installed") || !strings.Contains(out, rwBili+": not installed") ||
		!strings.Contains(out, "watchers: \n") {
		t.Errorf("status %q", out)
	}
	// a resource error from a process that is gone: no listed package installed, no scene
	if out := g.run("onlog", "11-29 12:00:01.200  7777  7790 E Unity   : [ResourceManager] Init failed"); strings.TrimSpace(out) != "" {
		t.Errorf("onlog: %q", out)
	}
}

func TestResWatchPasses(t *testing.T) {
	g := newRWGuest(t)
	g.install(rwPkg, rwUID)
	g.put(rwMedia, "Bundles/a.idx", "AAAA", 0)
	g.put(rwMedia, "Bundles/b.idx", "BB", 0)
	g.put(rwMedia, "Bundles/hot_update_list.json", "{}", 0)

	// the baseline: every file, the missing one too
	out := g.run("once")
	for _, want := range []string{
		fmt.Sprintf("%s: baseline Bundles/a.idx size=4 mtime=%d md5=%s", rwPkg, rwT, md5Of("AAAA")),
		fmt.Sprintf("%s: baseline Bundles/b.idx size=2 mtime=%d md5=%s", rwPkg, rwT, md5Of("BB")),
		fmt.Sprintf("%s: baseline Bundles/hot_update_list.json size=2 mtime=%d md5=%s", rwPkg, rwT, md5Of("{}")),
		rwPkg + ": baseline Bundles/persistent_res_list.json MISSING",
	} {
		if !strings.Contains(out, "modavd-reswatch: "+want+"\n") {
			t.Errorf("baseline: no %q", want)
		}
	}
	if n := len(rwLines(out, "modavd-reswatch: ")); n != 4 {
		t.Errorf("baseline: %d lines", n)
	}
	if strings.Contains(out, rwBili) {
		t.Error("the package that is not installed was looked at")
	}

	// nothing changed: nothing said, and the state file is not written again
	st := g.path(rwBase + "/" + rwPkg + ".state")
	long := time.Unix(rwT-3600, 0)
	if err := os.Chtimes(st, long, long); err != nil {
		t.Fatal(err)
	}
	if out := g.run("once"); strings.TrimSpace(out) != "" {
		t.Errorf("unchanged: %q", out)
	}
	if fi, err := os.Stat(st); err != nil || !fi.ModTime().Equal(long) || g.exists(rwBase+"/"+rwPkg+".state.new") {
		t.Errorf("the state file was written by a pass that found nothing new: %v %v", fi, err)
	}

	// a change in size and mtime, with what it was before
	g.put(rwMedia, "Bundles/a.idx", "AAAAA", 5)
	out = g.run("once")
	want := fmt.Sprintf("%s: changed Bundles/a.idx size=5 mtime=%d md5=%s (was size=4 mtime=%d md5=%s)", rwPkg, rwT+5,
		md5Of("AAAAA"), rwT, md5Of("AAAA"))
	if strings.TrimSpace(out) != "modavd-reswatch: "+want {
		t.Errorf("changed: %q, want %q", out, want)
	}
	// the mtime alone
	g.put(rwMedia, "Bundles/a.idx", "AAAAA", 6)
	if out := g.run("once"); !strings.Contains(out, fmt.Sprintf("changed Bundles/a.idx size=5 mtime=%d md5=%s (was size=5 mtime=%d",
		rwT+6, md5Of("AAAAA"), rwT+5)) {
		t.Errorf("mtime changed: %q", out)
	}

	// gone, came, a new index
	g.remove(rwMedia + "/Bundles/b.idx")
	g.put(rwMedia, "Bundles/persistent_res_list.json", "[]", 7)
	g.put(rwMedia, "Bundles/c.idx", "C", 8)
	out = g.run("once")
	for _, want := range []string{
		fmt.Sprintf("%s: changed Bundles/b.idx MISSING (was size=2 mtime=%d md5=%s)", rwPkg, rwT, md5Of("BB")),
		fmt.Sprintf("%s: changed Bundles/persistent_res_list.json size=2 mtime=%d md5=%s (was MISSING)", rwPkg, rwT+7, md5Of("[]")),
		fmt.Sprintf("%s: changed Bundles/c.idx size=1 mtime=%d md5=%s (was MISSING)", rwPkg, rwT+8, md5Of("C")),
	} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q", want)
		}
	}
	if n := len(rwLines(out, "modavd-reswatch: ")); n != 3 {
		t.Errorf("%d lines", n)
	}
	// still gone: said once
	if out := g.run("once"); strings.TrimSpace(out) != "" {
		t.Errorf("unchanged again: %q", out)
	}
	if out := g.run("status"); !strings.Contains(out, rwPkg+": watching 5 files, 1 missing\n") {
		t.Errorf("status %q", out)
	}
	// nothing was written into the game's folders
	entries, _ := os.ReadDir(g.path(rwMedia + "/Bundles"))
	if len(entries) != 4 {
		t.Errorf("%d entries in Bundles", len(entries))
	}

	// uninstalled: the state goes
	g.remove("/data/data/" + rwPkg)
	if out := g.run("once"); !strings.Contains(out, rwPkg+": not installed any more") {
		t.Errorf("uninstalled: %q", out)
	}
	if g.exists(rwBase + "/" + rwPkg + ".state") {
		t.Error("state kept after the uninstall")
	}
}

func TestResWatchScene(t *testing.T) {
	g := newRWGuest(t)
	g.install(rwPkg, rwUID)
	g.process(rwPid, rwUID, rwPkg)
	g.process("4300", rwUID, rwPkg+":pushservice")
	g.files(rwMedia, rwFuse, rwGame)
	var kernel []string
	for k := 1; k <= 50; k++ {
		kernel = append(kernel, fmt.Sprintf("[  %d.000000] kernel line %d", k, k))
	}
	g.write("/dmesg", strings.Join(kernel, "\n")+"\n")
	g.run("once")

	// one logcat session: an unrelated error, the resource error and the stack under it
	g.write("/logcat.out", "11-29 12:00:00.100  4242  4300 E Unity   : NullReferenceException: Object reference not set\n"+
		"11-29 12:00:01.200  4242  4300 E Unity   : [ResourceManager] Init failed\n"+
		"11-29 12:00:01.201  4242  4300 E Unity   :   at DoReloadAllMainAssets ()\n")
	out := g.run("readlog")
	if args := g.read("/logcat.args"); args != rwArgs {
		t.Errorf("logcat %q, want %q", args, rwArgs)
	}
	if n := len(rwLines(out, "Init failed scene begin")); n != 1 {
		t.Fatalf("%d scenes", n)
	}
	if !strings.Contains(out, "modavd-reswatch: "+rwPkg+" Init failed scene begin gamepid="+rwPid+
		" trigger: 11-29 12:00:01.200  4242  4300 E Unity   : [ResourceManager] Init failed\n") {
		t.Error("begin line")
	}
	if !strings.Contains(out, "modavd-reswatch: "+rwPkg+" Init failed scene end (took 0 ms)\n") ||
		!strings.HasSuffix(strings.TrimSpace(out), "scene end (took 0 ms)") {
		t.Error("end line, or not last")
	}
	for _, view := range []string{"media", "fuse", "game"} {
		for name, data := range map[string]string{"Bundles/a.idx": "index-a", "Bundles/b.idx": "index-bb",
			"Bundles/hot_update_list.json": `{"versionId":"1"}`, "Bundles/persistent_res_list.json": `{"abInfos":[]}`} {
			want := fmt.Sprintf("%s scene %s %s size=%d mtime=%d md5=%s, last pass: same\n", rwPkg, view, name, len(data), rwT, md5Of(data))
			if !strings.Contains(out, want) {
				t.Errorf("no %q", want)
			}
		}
	}
	if strings.Contains(out, "DIFFER") || g.exists("/proc/sys/vm/drop_caches") {
		t.Error("a difference where all is the same, or the page cache dropped")
	}
	if !strings.Contains(out, "same in every view and as at the last pass, page cache not dropped") {
		t.Error("no line saying all is the same")
	}
	if !strings.Contains(out, rwPkg+" scene meminfo: MemTotal: 8000000 kB MemFree: 100000 kB MemAvailable: 2000000 kB "+
		"Cached: 1500000 kB SwapFree: 4000000 kB") {
		t.Error("meminfo line")
	}
	if !strings.Contains(out, rwPkg+" scene pressure/memory: some avg10=1.00") {
		t.Error("pressure line")
	}
	if k := rwLines(out, " scene kernel: "); len(k) != 40 || !strings.HasSuffix(k[0], "kernel line 11") ||
		!strings.HasSuffix(k[39], "kernel line 50") {
		t.Errorf("kernel lines: %d %q", len(k), k)
	}
	for _, l := range strings.Split(out, "\n") {
		if len(l) > 1000+len("modavd-reswatch: ") {
			t.Errorf("line of %d bytes", len(l))
		}
	}
	if s := g.run("status"); !strings.Contains(s, rwPkg+": watching 4 files, 0 missing; last scene at ") {
		t.Errorf("status %q", s)
	}

	// 5 s later, again: no second scene
	g.setUptime(105)
	out = g.run("onlog", "11-29 12:00:06.000  4242  4300 E Unity   : Failed to deserialize manifest")
	if strings.Contains(out, "scene begin") || !strings.Contains(out, "again within 10 s of the last scene, not recorded") {
		t.Errorf("within 10 s: %q", out)
	}
	// the same line once more (a logcat restarted with -T 1 repeats it): nothing at all
	g.setUptime(130)
	if out := g.run("onlog", "11-29 12:00:06.000  4242  4300 E Unity   : Failed to deserialize manifest"); strings.TrimSpace(out) != "" {
		t.Errorf("repeated line: %q", out)
	}

	// later, and the FUSE view reads other bytes of the same size and mtime: the page cache is dropped and
	// /data/media read again
	g.put(rwFuse, "Bundles/a.idx", "index-X", 0)
	out = g.run("onerror", rwPkg)
	if !strings.Contains(out, "Init failed scene begin gamepid="+rwPid+" trigger: by hand") {
		t.Error("no scene")
	}
	want := fmt.Sprintf("%s scene fuse Bundles/a.idx size=7 mtime=%d md5=%s, last pass: DIFFERENT with the same size and mtime "+
		"(last pass size=7 mtime=%d md5=%s at ", rwPkg, rwT, md5Of("index-X"), rwT, md5Of("index-a"))
	if !strings.Contains(out, want) {
		t.Errorf("no %q", want)
	}
	if !strings.Contains(out, fmt.Sprintf("%s scene Bundles/a.idx views DIFFER: media=%s fuse=%s game=%s", rwPkg,
		md5Of("index-a"), md5Of("index-X"), md5Of("index-a"))) {
		t.Error("views DIFFER line")
	}
	if g.read("/proc/sys/vm/drop_caches") != "1" {
		t.Errorf("drop_caches %q", g.read("/proc/sys/vm/drop_caches"))
	}
	if !strings.Contains(out, fmt.Sprintf("%s scene after drop_caches Bundles/a.idx md5=%s (before %s)", rwPkg, md5Of("index-a"),
		md5Of("index-a"))) || len(rwLines(out, "scene after drop_caches")) != 4 {
		t.Error("md5 after drop_caches")
	}
	// the scene leaves the state alone: the next pass has nothing new on /data/media
	if out := g.run("once"); strings.TrimSpace(out) != "" {
		t.Errorf("pass after the scene: %q", out)
	}
	// nothing was written into the game's folders
	for _, v := range []string{rwMedia, rwFuse, rwGame} {
		if entries, _ := os.ReadDir(g.path(v + "/Bundles")); len(entries) != 4 {
			t.Errorf("%s: %d entries", v, len(entries))
		}
	}
}

// Without the game's main process the scene has two views; a file changed on disk since the last pass counts as a
// difference; dmesg giving nothing, the kernel log comes from logcat.
func TestResWatchSceneWithoutGame(t *testing.T) {
	g := newRWGuest(t)
	g.install(rwPkg, rwUID)
	g.files(rwMedia, rwFuse)
	g.remove("/proc/pressure")
	g.run("once")
	g.put(rwMedia, "Bundles/hot_update_list.json", `{"versionId":"2"}`, 3)
	g.put(rwFuse, "Bundles/hot_update_list.json", `{"versionId":"2"}`, 3)
	// logged by a process that is gone by now
	out := g.run("onlog", "11-29 12:00:01.200  7777  7790 E Unity   : [ResourceManager] Init failed")
	if !strings.Contains(out, rwPkg+" Init failed scene begin gamepid=none trigger: 11-29 12:00:01.200  7777  7790 E Unity   : "+
		"[ResourceManager] Init failed (process 7777 gone)") {
		t.Error("begin line")
	}
	if len(rwLines(out, " scene game ")) != 0 || len(rwLines(out, " scene fuse ")) != 4 || len(rwLines(out, " scene media ")) != 4 {
		t.Error("views")
	}
	if !strings.Contains(out, fmt.Sprintf("%s scene media Bundles/hot_update_list.json size=17 mtime=%d md5=%s, last pass: DIFFERENT "+
		"(last pass size=17 mtime=%d md5=%s at ", rwPkg, rwT+3, md5Of(`{"versionId":"2"}`), rwT, md5Of(`{"versionId":"1"}`))) {
		t.Error("changed file")
	}
	if strings.Contains(out, "views DIFFER") || g.read("/proc/sys/vm/drop_caches") != "1" {
		t.Error("views differ, or the page cache not dropped")
	}
	if strings.Contains(out, "pressure/memory") || !strings.Contains(out, rwPkg+" scene kernel: kernel via logcat") {
		t.Error("pressure or kernel lines")
	}

	// the FUSE view not there at all: skipped and said so, not taken for a difference
	g.setUptime(200)
	g.run("once")
	g.remove("/mnt/user")
	out = g.run("onerror", rwPkg)
	if !strings.Contains(out, rwPkg+" scene: no fuse view, "+rwFuse+" not there") || len(rwLines(out, " scene fuse ")) != 0 ||
		strings.Contains(out, "DIFFER") {
		t.Errorf("no FUSE view: %q", out)
	}
}

// A process of another app logging the same message is not ours.
func TestResWatchOtherApp(t *testing.T) {
	g := newRWGuest(t)
	g.install(rwPkg, rwUID)
	g.process("5555", "10300", "com.other.game")
	g.files(rwMedia)
	g.run("once")
	if out := g.run("onlog", "11-29 12:00:01.200  5555  5560 E Unity   : [ResourceManager] Init failed"); strings.TrimSpace(out) != "" {
		t.Errorf("other app: %q", out)
	}
	// and the bilibili package's own process is told apart from the other one
	g.install(rwBili, "10195")
	g.process("6000", "10195", rwBili)
	g.put("/data/media/0/Android/data/"+rwBili+"/files", "Bundles/a.idx", "b", 0)
	out := g.run("onlog", "11-29 12:00:02.200  6000  6010 E Unity   : [ResourceManager] Init failed")
	if !strings.Contains(out, rwBili+" Init failed scene begin gamepid=6000") || strings.Contains(out, rwPkg+" Init failed") {
		t.Errorf("bilibili: %q", out)
	}
}

func TestResWatchDaemon(t *testing.T) {
	g := newRWGuest(t)
	g.install(rwPkg, rwUID)
	g.files(rwMedia)
	g.run("once")
	// nothing running: both loops started, and the next pass is a baseline again
	g.run("daemon")
	script := filepath.ToSlash(g.script)
	if log := g.read("/nohup.log"); log != "setsid sh "+script+" watch\nsetsid sh "+script+" errwatch" {
		t.Errorf("started %q", log)
	}
	if g.exists(rwBase + "/" + rwPkg + ".state") {
		t.Error("the last state kept")
	}
	// both running (an instance adopted after a start): nothing started again, the state stays
	g.remove("/nohup.log")
	g.run("once")
	g.process("900", "0", "sh "+script+" watch")
	g.process("901", "0", "sh "+script+" errwatch")
	g.run("daemon")
	if g.exists("/nohup.log") || !g.exists(rwBase+"/"+rwPkg+".state") {
		t.Errorf("started again: %q", g.read("/nohup.log"))
	}
	if out := g.run("status"); !strings.Contains(out, "watchers: 900 \n") || !strings.Contains(out, "errwatch: 901 \n") {
		t.Errorf("status %q", out)
	}
	// their subshells (errwatch's pipeline, a $(...) of the watcher; on a guest they have the loop's command line)
	// are not named: one loop each
	g.process("902", "0", "sh "+script+" errwatch")
	g.write("/proc/902/stat", "902 (sh) S 901 901 0 0 -1 4194560 0 0\n")
	g.process("903", "0", "sh "+script+" watch")
	g.write("/proc/903/stat", "903 (sh) R 900 900 0 0 -1 4194560 0 0\n")
	if out := g.run("status"); !strings.Contains(out, "watchers: 900 \n") || !strings.Contains(out, "errwatch: 901 \n") {
		t.Errorf("status with subshells %q", out)
	}
}

// off stops the pass loop, the logcat loop and its logcat, nothing else. Real processes (sleep) stand for them.
func TestResWatchOff(t *testing.T) {
	g := newRWGuest(t)
	code := `R=$MODAVD_RESWATCH_ROOT
sleep 30 & a=$!; sleep 30 & b=$!; sleep 30 & c=$!; sleep 30 & d=$!
printf '%s\n' "$a 0 sh /data/local/tmp/modavd-reswatch.sh watch" "$b 0 sh /data/local/tmp/modavd-reswatch.sh errwatch" \
    "$c 0 logcat ` + rwArgs + `" "$d 0 logcat -v threadtime" > "$R/procs"
sh "$1" off
sleep 1
for p in $a $b $c $d; do if kill -0 $p 2>/dev/null; then echo "alive $p"; else echo "gone $p"; fi; done
echo "pids $a $b $c $d"
kill $a $b $c $d 2>/dev/null
wait`
	cmd := exec.Command(g.sh, "-c", stubbedSh, "sh", "-c", code, "sh", filepath.ToSlash(g.script))
	cmd.Env = g.env
	b, _ := cmd.CombinedOutput()
	out := strings.ReplaceAll(string(b), "\r", "")
	t.Logf("%s", out)
	var pids []string
	for _, l := range strings.Split(out, "\n") {
		if rest, ok := strings.CutPrefix(l, "pids "); ok {
			pids = strings.Fields(rest)
		}
	}
	if len(pids) != 4 {
		t.Fatalf("no pids: %q", out)
	}
	for k, want := range []string{"gone", "gone", "gone", "alive"} {
		if !strings.Contains(out, want+" "+pids[k]+"\n") {
			t.Errorf("process %d (%s): want %s", k, pids[k], want)
		}
	}
	if !strings.Contains(out, "modavd-reswatch: stopped") {
		t.Error("no stopped line")
	}
}

// The rate limit holds within one boot: after a reboot (another boot_id) a scene at about the same uptime is
// recorded, though BASE kept the last one.
func TestResWatchSceneAfterReboot(t *testing.T) {
	g := newRWGuest(t)
	g.install(rwPkg, rwUID)
	g.files(rwMedia)
	g.run("once")
	g.setUptime(110)
	if out := g.run("onerror", rwPkg); !strings.Contains(out, "Init failed scene begin") {
		t.Fatalf("first scene: %q", out)
	}
	g.setUptime(115)
	g.write("/proc/sys/kernel/random/boot_id", "boot-2\n")
	if out := g.run("onerror", rwPkg); !strings.Contains(out, "Init failed scene begin") || strings.Contains(out, "again within") {
		t.Errorf("after a reboot: %q", out)
	}
	// and within that boot the limit holds again
	g.setUptime(118)
	if out := g.run("onerror", rwPkg); strings.Contains(out, "scene begin") || !strings.Contains(out, "again within 10 s") {
		t.Errorf("same boot: %q", out)
	}
}

// A read error is a finding, not a view to leave out: /data/media failing to read sets off the page cache drop and
// the reread, and the error is in the line. A view that root may not read (permission) is left out and said so.
func TestResWatchSceneUnreadable(t *testing.T) {
	g := newRWGuest(t)
	g.install(rwPkg, rwUID)
	g.process(rwPid, rwUID, rwPkg)
	g.files(rwMedia, rwFuse, rwGame)
	g.run("once")
	g.write("/md5fail", rwMedia+"/Bundles/a.idx Input/output error\n")
	out := g.run("onerror", rwPkg)
	if !strings.Contains(out, fmt.Sprintf("%s scene media Bundles/a.idx size=7 mtime=%d md5=unreadable(Input/output_error), last pass: "+
		"UNREADABLE (last pass md5=%s)", rwPkg, rwT, md5Of("index-a"))) {
		t.Error("media unreadable line")
	}
	if strings.Contains(out, "same in every view") || strings.Contains(out, "views DIFFER") || g.read("/proc/sys/vm/drop_caches") != "1" {
		t.Error("taken for all the same, or the views for different, or the page cache not dropped")
	}
	if !strings.Contains(out, rwPkg+" scene after drop_caches Bundles/a.idx md5=unreadable(Input/output_error) (before unreadable(Input/output_error))") {
		t.Error("reread line")
	}

	// the FUSE view refused for want of permission: not compared, said so, nothing dropped
	g.setUptime(200)
	g.remove("/proc/sys/vm/drop_caches")
	g.write("/md5fail", "/mnt/user/ Permission denied\n")
	out = g.run("onerror", rwPkg)
	if n := len(rwLines(out, "unreadable(Permission_denied), last pass: unreadable, not compared (no permission)")); n != 4 {
		t.Errorf("%d FUSE lines not compared", n)
	}
	if !strings.Contains(out, "same in every view and as at the last pass, page cache not dropped; not readable for want of permission: "+
		"fuse:Bundles/hot_update_list.json fuse:Bundles/persistent_res_list.json fuse:Bundles/a.idx fuse:Bundles/b.idx") ||
		g.exists("/proc/sys/vm/drop_caches") {
		t.Error("summary, or the page cache dropped")
	}
}

// A rewrite to the same size within the same second (written elsewhere, renamed over) is seen by a pass, and a scene
// before that pass says the file was rewritten rather than taking it for bytes gone bad. The manifests are read
// before the indexes.
func TestResWatchRewriteSameSecond(t *testing.T) {
	g := newRWGuest(t)
	g.install(rwPkg, rwUID)
	g.files(rwMedia)
	g.run("once")
	g.put(rwMedia, "Bundles/hot_update_list.json.tmp", `{"versionId":"9"}`, 0)
	if err := os.Rename(g.path(rwMedia+"/Bundles/hot_update_list.json.tmp"), g.path(rwMedia+"/Bundles/hot_update_list.json")); err != nil {
		t.Fatal(err)
	}
	out := g.run("onerror", rwPkg)
	want := fmt.Sprintf("%s scene media Bundles/hot_update_list.json size=17 mtime=%d md5=%s, last pass: DIFFERENT with the same size "+
		"and mtime, but rewritten since (id ", rwPkg, rwT, md5Of(`{"versionId":"9"}`))
	if !strings.Contains(out, want) {
		t.Errorf("no %q", want)
	}
	if i, j := strings.Index(out, "scene media Bundles/persistent_res_list.json"), strings.Index(out, "scene media Bundles/a.idx"); i < 0 ||
		j < 0 || i > j {
		t.Error("an index read before a manifest")
	}
	out = g.run("once")
	if !strings.Contains(out, fmt.Sprintf("%s: changed Bundles/hot_update_list.json size=17 mtime=%d md5=%s (was md5=%s; rewritten with "+
		"the same size and mtime: id ", rwPkg, rwT, md5Of(`{"versionId":"9"}`), md5Of(`{"versionId":"1"}`))) || len(rwLines(out, "changed")) != 1 {
		t.Errorf("pass after the rewrite: %q", out)
	}

	// other bytes with everything else as at the last pass: the strong signal
	st := g.read(rwBase + "/" + rwPkg + ".state")
	g.write(rwBase+"/"+rwPkg+".state", strings.Replace(st, md5Of("index-a"), md5Of("something else"), 1)+"\n")
	g.setUptime(200)
	out = g.run("onerror", rwPkg)
	if !strings.Contains(out, "scene media Bundles/a.idx size=7 mtime="+fmt.Sprint(rwT)+" md5="+md5Of("index-a")+
		", last pass: DIFFERENT with the same size, mtime, inode and ctime (last pass") {
		t.Errorf("same size, mtime, inode and ctime: %q", out)
	}
}

// errwatch starts no logcat while none of the games is installed, and does once one is.
func TestResWatchErrwatchIdle(t *testing.T) {
	g := newRWGuest(t)
	run := func() {
		code := `sh "$1" errwatch > /dev/null 2>&1 & e=$!
sleep 1
kill $e
wait $e 2>/dev/null
exit 0`
		cmd := exec.Command(g.sh, "-c", stubbedSh, "sh", "-c", code, "sh", filepath.ToSlash(g.script))
		cmd.Env = g.env
		if b, err := cmd.CombinedOutput(); err != nil {
			t.Logf("%s: %v", b, err)
		}
	}
	run()
	if g.exists("/logcat.args") {
		t.Errorf("logcat started with nothing installed: %q", g.read("/logcat.args"))
	}
	g.install(rwBili, "10195")
	run()
	if args := g.read("/logcat.args"); args != rwArgs {
		t.Errorf("logcat %q, want %q", args, rwArgs)
	}
}
