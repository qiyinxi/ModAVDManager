package guest

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"modavd/internal/testutil"
)

// pfGuest is a fake guest for modavd-prefetch.sh under a POSIX sh: MODAVD_PREFETCH_ROOT is a temporary directory
// standing for /, with a fake /proc (uptime, meminfo, boot_id, <pid>/cmdline and stat), /dev/cpuset/top-app and
// /data/app. The tool at /data/local/tmp/modavd-prefetch is a script that logs its arguments to <root>/bin.log:
// record writes a manifest of <root>/rec.mb MB (default 100); replay prints the tool's summary line with the counts
// of <root>/replay.counts ("<files> <gone>", default "30 0") and exits with <root>/replay.rc (default 0); a --dry-run takes the counts of <root>/check.counts when there is one.
// Stubs on PATH: pgrep -f looks up <root>/procs (lines
// "<pid> <command line>"), nohup logs what it would start to <root>/nohup.log, nice runs the rest, getconf says 100,
// sleep returns at once.
type pfGuest struct {
	t           *testing.T
	sh, root    string
	script, bin string
	env         []string
}

const (
	pfPkg   = "com.hypergryph.arknights"
	pfOther = "com.miHoYo.hkrpg"
	pfDir   = "/data/local/modavd-prefetch"
)

func newPFGuest(t *testing.T) *pfGuest {
	t.Helper()
	testutil.SkipGuestShellOnWindows(t)
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	for _, tool := range []string{"awk", "sed", "tail", "head", "cut", "tr", "grep", "cat", "date", "rm", "mkdir", "chmod"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skip("no " + tool)
		}
	}
	base := testutil.TempDir(t)
	if strings.ContainsAny(base, " \t") {
		t.Skip("the temporary directory has a space in its path (the guest's never do)")
	}
	g := &pfGuest{t: t, sh: sh, root: filepath.ToSlash(filepath.Join(base, "root"))}
	bin := filepath.Join(base, "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	g.write("/proc/uptime", "1000.50 3000.00\n")
	g.write("/proc/meminfo", "MemTotal:        4000000 kB\nMemFree:          500000 kB\n")
	g.write("/proc/sys/kernel/random/boot_id", "boot-1\n")
	stub := func(name, body string) {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\nR=$MODAVD_PREFETCH_ROOT\n"+body+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	stub("pgrep", `[ "$1" = -f ] || { echo "pgrep: unexpected $*" >&2; exit 2; }
[ -f "$R/procs" ] || exit 1
while read -r pid cmd; do case "$cmd" in *"$2"*) echo "$pid" ;; esac; done < "$R/procs"
exit 0`)
	stub("nohup", `echo "$*" >> "$R/nohup.log"; exit 0`)
	stub("nice", `[ "$1" = -n ] && shift 2; exec "$@"`)
	stub("getconf", `echo 100`)
	stub("sleep", `exit 0`)
	g.env = append(os.Environ(), "MODAVD_PREFETCH_ROOT="+g.root, "MODAVD_PS_STUBS="+filepath.ToSlash(bin))

	g.bin = "/data/local/tmp/modavd-prefetch"
	g.write(g.bin, `#!/bin/sh
R=$MODAVD_PREFETCH_ROOT
echo "$*" >> "$R/bin.log"
case "$1" in
record)
    mb=$(cat "$R/rec.mb" 2>/dev/null); mb=${mb:-100}
    printf 'MODAVD-PREFETCH 1\npkg %s\nrecorded %s\npage 4096\nF 10 1 0 0 1 /x\n0 10\nEND 1 1 %s\n' "$2" "$(date +%s)" $((mb * 1048576)) > "$3"
    echo "record: wrote $3"
    ;;
replay)
    counts="$R/replay.counts"
    case " $* " in *" --dry-run "*) [ -f "$R/check.counts" ] && counts="$R/check.counts" ;; esac
    set -- $(cat "$counts" 2>/dev/null)
    n=${1:-30}; gone=${2:-0}
    echo "replay: MemFree 400 -> 300 MB, Cached 100 -> 200 MB (kernel numbers, before / after)"
    echo "replay: pkg : $((n - gone)) of $n files, 40 ranges, 12.0 MB requested in 0.50 s (24 MB/s), skipped: gone $gone size 0 mtime 0, io errors 0, planned 12.0 MB"
    rc=$(cat "$R/replay.rc" 2>/dev/null); exit ${rc:-0}
    ;;
show) echo "show $2" ;;
esac
exit 0`)
	if err := os.Chmod(g.path(g.bin), 0o755); err != nil {
		t.Fatal(err)
	}
	b, err := Script(LaunchPrefetch)
	if err != nil {
		t.Fatal(err)
	}
	g.script = "/data/local/tmp/" + LaunchPrefetch
	g.write(g.script, string(b))
	return g
}

func (g *pfGuest) path(p string) string { return filepath.FromSlash(g.root + p) }

func (g *pfGuest) write(p, data string) {
	g.t.Helper()
	if err := os.MkdirAll(filepath.Dir(g.path(p)), 0o755); err != nil {
		g.t.Fatal(err)
	}
	if err := os.WriteFile(g.path(p), []byte(data), 0o644); err != nil {
		g.t.Fatal(err)
	}
}

func (g *pfGuest) read(p string) string {
	b, _ := os.ReadFile(g.path(p))
	return strings.TrimSpace(strings.ReplaceAll(string(b), "\r", ""))
}

func (g *pfGuest) exists(p string) bool {
	_, err := os.Stat(g.path(p))
	return err == nil
}

// manifest writes a manifest of mb MB recorded at the unix time rec.
func (g *pfGuest) manifest(pkg string, mb, rec int64) {
	g.write(pfDir+"/"+pkg+".pf", fmt.Sprintf("MODAVD-PREFETCH 1\npkg %s\nrecorded %d\npage 4096\nEND 1 1 %d\n", pkg, rec, mb*1048576))
}

// app installs pkg in /data/app (the Android 11+ layout) and runs its main process pid, started at uptime start s,
// in the foreground.
func (g *pfGuest) app(pkg, pid string, start int) {
	g.t.Helper()
	if err := os.MkdirAll(g.path("/data/app/~~r4nd==/"+pkg+"-x1y2==/lib"), 0o755); err != nil {
		g.t.Fatal(err)
	}
	g.process(pid, pkg, start)
	old := g.read("/dev/cpuset/top-app/cgroup.procs")
	g.write("/dev/cpuset/top-app/cgroup.procs", strings.TrimSpace(old+"\n"+pid)+"\n")
}

// process gives pid a command line and a stat line whose starttime (field 22) is start s at 100 ticks a second.
func (g *pfGuest) process(pid, cmdline string, start int) {
	g.write("/proc/"+pid+"/cmdline", cmdline+"\x00")
	g.write("/proc/"+pid+"/stat", fmt.Sprintf("%s (%s) S 1 1 0 0 -1 4194560 0 0 0 0 0 0 0 0 20 0 30 0 %d 1000 100\n",
		pid, cmdline, start*100))
}

func (g *pfGuest) run(args ...string) string {
	g.t.Helper()
	cmd := exec.Command(g.sh, append([]string{"-c", stubbedSh, "sh", g.root + g.script}, args...)...)
	cmd.Env = g.env
	b, _ := cmd.CombinedOutput()
	out := strings.ReplaceAll(string(b), "\r", "")
	g.t.Logf("%s: %s", strings.Join(args, " "), out)
	return out
}

func (g *pfGuest) binLog() string { return g.read("/bin.log") }

// The boot replays the manifest of the app seen last (of at least 32 MB), once per boot, and starts the watcher.
func TestPrefetchDaemonReplaysTheGamePlayedLast(t *testing.T) {
	g := newPFGuest(t)
	g.manifest(pfPkg, 300, 1000)
	g.manifest(pfOther, 200, 2000)
	g.manifest("de.jrpie.android.launcher", 2, 9000) // too small to be replayed
	g.write(pfDir+"/"+pfPkg+".seen", "5000\n")       // played after the other was recorded
	g.run("daemon")
	nohup := g.read("/nohup.log")
	if !strings.Contains(nohup, "boot-replay "+pfPkg) || strings.Count(nohup, "boot-replay") != 1 ||
		!strings.Contains(nohup, LaunchPrefetch+" watch") {
		t.Fatalf("started: %q", nohup)
	}
	if got := g.read(pfDir + "/.b.state"); got != "replaying "+pfPkg {
		t.Fatalf("state %q", got)
	}
	// the same boot again (an adopted instance): no second replay; the watcher is started only when none runs
	g.write("/procs", "4321 sh /data/local/tmp/"+LaunchPrefetch+" watch\n")
	g.run("daemon")
	if nohup2 := g.read("/nohup.log"); nohup2 != nohup {
		t.Fatalf("second daemon in the same boot started %q", strings.TrimPrefix(nohup2, nohup))
	}
	// a new boot replays again
	g.write("/proc/sys/kernel/random/boot_id", "boot-2\n")
	g.run("daemon")
	if n := strings.Count(g.read("/nohup.log"), "boot-replay "+pfPkg); n != 2 {
		t.Fatalf("new boot: %d replays", n)
	}
	// no manifest big enough: nothing to replay
	g.write("/proc/sys/kernel/random/boot_id", "boot-3\n")
	os.Remove(g.path(pfDir + "/" + pfPkg + ".pf"))
	os.Remove(g.path(pfDir + "/" + pfOther + ".pf"))
	g.run("daemon")
	if got := g.read(pfDir + "/.b.state"); !strings.HasPrefix(got, "none") {
		t.Fatalf("no manifest: state %q", got)
	}
	out := g.run("status")
	if !strings.Contains(out, "watchers: 4321") || !strings.Contains(out, "boot: none") ||
		!strings.Contains(out, "de.jrpie.android.launcher: 2 MB, recorded ") {
		t.Fatalf("status %q", out)
	}
}

func TestPrefetchBootReplay(t *testing.T) {
	g := newPFGuest(t)
	g.manifest(pfPkg, 300, 1000)
	g.run("daemon") // the per-boot markers
	g.run("boot-replay", pfPkg)
	if log := g.binLog(); log != "replay "+g.root+pfDir+"/"+pfPkg+".pf --method read" {
		t.Fatalf("tool called with %q", log)
	}
	if got := g.read(pfDir + "/.b.state"); got != "replayed "+pfPkg+": 30 of 30 files, 40 ranges, 12.0 MB requested in 0.50 s "+
		"(24 MB/s), skipped: gone 0 size 0 mtime 0, io errors 0, planned 12.0 MB" {
		t.Fatalf("state %q", got)
	}
	if !g.exists(pfDir + "/" + pfPkg + ".pf") {
		t.Fatal("manifest removed after a good replay")
	}
	if !strings.Contains(g.read(pfDir+"/"+pfPkg+".replay.log"), "skipped: gone 0") {
		t.Fatal("no replay log")
	}
	// a small guest reads at most 200 MB
	g.write("/proc/meminfo", "MemTotal:        2900000 kB\n")
	os.Remove(g.path("/bin.log"))
	g.run("boot-replay", pfPkg)
	if log := g.binLog(); !strings.HasSuffix(log, ".pf --method read --max-mb 200\nreplay "+g.root+pfDir+"/"+pfPkg+".pf --dry-run") {
		t.Fatalf("small guest: tool called with %q", log)
	}
	// there the part read is a sample: most of it changed but not most of the manifest (the dry run): kept
	g.write("/replay.counts", "30 16\n")
	g.write("/check.counts", "300 16\n")
	g.run("boot-replay", pfPkg)
	if !g.exists(pfDir + "/" + pfPkg + ".pf") {
		t.Fatal("small guest: manifest removed on what the capped replay saw")
	}
	if got := g.read(pfDir + "/.b.state"); !strings.HasPrefix(got, "replayed "+pfPkg+": 14 of 30 files,") {
		t.Fatalf("small guest: state %q", got)
	}
	// most of all of it changed: removed
	g.write("/check.counts", "300 200\n")
	g.run("boot-replay", pfPkg)
	if g.exists(pfDir + "/" + pfPkg + ".pf") {
		t.Fatal("small guest: stale manifest kept")
	}
	os.Remove(g.path("/check.counts"))
	g.write("/replay.counts", "30 0\n")
	g.manifest(pfPkg, 300, 1000)
	g.write("/proc/meminfo", "MemTotal:        4000000 kB\n")
	// most files changed since the recording: the manifest goes
	g.write("/replay.counts", "30 16\n")
	out := g.run("boot-replay", pfPkg)
	if g.exists(pfDir + "/" + pfPkg + ".pf") {
		t.Fatal("stale manifest kept")
	}
	if got := g.read(pfDir + "/.b.state"); got != "stale "+pfPkg+" (16 of 30 files changed)" || !strings.Contains(out, "manifest removed") {
		t.Fatalf("stale: state %q, out %q", got, out)
	}
	// the tool read only part of the plan (exit 4): partial, not replayed; nothing read (exit 5): failed
	g.manifest(pfPkg, 300, 1000)
	g.write("/replay.counts", "30 0\n")
	g.write("/replay.rc", "4\n")
	g.run("boot-replay", pfPkg)
	if got := g.read(pfDir + "/.b.state"); !strings.HasPrefix(got, "partial "+pfPkg+": 30 of 30 files,") {
		t.Fatalf("partial: state %q", got)
	}
	g.write("/replay.rc", "5\n")
	g.run("boot-replay", pfPkg)
	if got := g.read(pfDir + "/.b.state"); got != "failed "+pfPkg+" (exit 5)" {
		t.Fatalf("nothing read: state %q", got)
	}
	os.Remove(g.path("/replay.rc"))
	// half of them is not stale yet
	g.manifest(pfPkg, 300, 1000)
	g.write("/replay.counts", "30 15\n")
	g.run("boot-replay", pfPkg)
	if !g.exists(pfDir + "/" + pfPkg + ".pf") {
		t.Fatal("manifest removed at half the files changed")
	}
}

func TestPrefetchWatcherRecords(t *testing.T) {
	g := newPFGuest(t)
	// uptime 1000 s: started at 950 s is 50 s old, at 800 s 200 s
	g.app(pfPkg, "4242", 950)
	g.process("4243", pfPkg+":remote", 100) // a second process of the game: not the main one
	g.write("/dev/cpuset/top-app/cgroup.procs", "4242\n4243\n77\n")
	g.process("77", "com.android.systemui", 10) // in the foreground but part of the system image
	g.run("tick")
	if log := g.binLog(); log != "" {
		t.Fatalf("recorded too early: %q", log)
	}
	if seen := g.read(pfDir + "/" + pfPkg + ".seen"); seen == "" {
		t.Fatal("last-seen time not kept")
	}
	if g.exists(pfDir + "/com.android.systemui.seen") {
		t.Fatal("a system app was taken for a game")
	}
	g.process("4242", pfPkg, 800)
	g.run("tick")
	if log := g.binLog(); log != "record "+pfPkg+" "+g.root+pfDir+"/"+pfPkg+".pf" {
		t.Fatalf("record: %q", log)
	}
	if !g.exists(pfDir+"/"+pfPkg+".pf") || !strings.Contains(g.read(pfDir+"/"+pfPkg+".record.log"), "record: wrote") {
		t.Fatal("no manifest or record log")
	}
	// recorded once: the manifest is there
	g.run("tick")
	if n := strings.Count(g.binLog(), "record "); n != 1 {
		t.Fatalf("%d records", n)
	}
	// a record that wrote nothing is not tried again in the same boot, but in the next one
	g.app(pfOther, "5000", 100)
	g.write("/dev/cpuset/top-app/cgroup.procs", "5000\n")
	g.write("/rec.mb", "0\n")
	os.Remove(g.path("/bin.log"))
	g.run("tick")
	os.Remove(g.path(pfDir + "/" + pfOther + ".pf"))
	g.run("tick")
	if n := strings.Count(g.binLog(), "record "+pfOther); n != 1 {
		t.Fatalf("same boot: %d records", n)
	}
	g.write("/proc/sys/kernel/random/boot_id", "boot-2\n")
	g.run("tick")
	if n := strings.Count(g.binLog(), "record "+pfOther); n != 2 {
		t.Fatalf("next boot: %d records", n)
	}
}

// The app seen last is the one that came to the foreground last, also when it comes back after another (A, B, A).
func TestPrefetchSeenFollowsTheForeground(t *testing.T) {
	g := newPFGuest(t)
	g.app(pfPkg, "4242", 990)
	g.app(pfOther, "5000", 990)
	seen := func(pkg string) string { return g.read(pfDir + "/" + pkg + ".seen") }
	g.write("/dev/cpuset/top-app/cgroup.procs", "4242\n")
	g.run("tick")
	if seen(pfPkg) == "" {
		t.Fatal("A: not seen")
	}
	// staying in the foreground does not write it again
	g.write(pfDir+"/"+pfPkg+".seen", "1\n")
	g.run("tick")
	if got := seen(pfPkg); got != "1" {
		t.Fatalf("A again: seen rewritten to %q", got)
	}
	g.write("/dev/cpuset/top-app/cgroup.procs", "5000\n")
	g.run("tick")
	if got := seen(pfOther); got == "" || got == "1" {
		t.Fatalf("B: seen %q", got)
	}
	g.write(pfDir+"/"+pfOther+".seen", "2\n")
	g.write("/dev/cpuset/top-app/cgroup.procs", "4242\n")
	g.run("tick")
	if got := seen(pfPkg); got == "1" || got == "" {
		t.Fatalf("back to A: seen %q", got)
	}
	g.manifest(pfPkg, 300, 1000)
	g.manifest(pfOther, 300, 1000)
	if out := g.run("daemon"); !strings.Contains(g.read("/nohup.log"), "boot-replay "+pfPkg) {
		t.Fatalf("A, B, A: replays %q (%s)", g.read("/nohup.log"), out)
	}
}

func TestPrefetchCommands(t *testing.T) {
	g := newPFGuest(t)
	for _, args := range [][]string{{"record"}, {"replay", "nodot"}, {"clear", "../x.y"}, {"show", "/a.b"}} {
		if out := g.run(args...); !strings.Contains(out, "package name needed") {
			t.Errorf("%q: %q", args, out)
		}
	}
	if out := g.run("replay", pfPkg); !strings.Contains(out, "no manifest for "+pfPkg) || g.binLog() != "" {
		t.Fatalf("replay without manifest: %q, tool %q", out, g.binLog())
	}
	g.run("record", pfPkg, "--max-total-mb", "100")
	if log := g.binLog(); log != "record "+pfPkg+" "+g.root+pfDir+"/"+pfPkg+".pf --max-total-mb 100" {
		t.Fatalf("record: %q", log)
	}
	g.run("clear", pfPkg)
	if g.exists(pfDir+"/"+pfPkg+".pf") || g.exists(pfDir+"/"+pfPkg+".record.log") {
		t.Fatal("clear left files")
	}
	g.run("clear-all")
	if g.exists(pfDir) {
		t.Fatal("clear-all left the folder")
	}
	if out := g.run("nonsense"); !strings.Contains(out, "usage:") {
		t.Fatalf("usage: %q", out)
	}
}
