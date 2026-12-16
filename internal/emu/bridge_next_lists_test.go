package emu

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"modavd/internal/adb"
	"modavd/internal/avd"
	"modavd/internal/engine"
	"modavd/internal/instsettings"
)

const b5ID = "01234567-89ab-cdef-0123-456789abcdef"

func b5FullList() string {
	var names []string
	for c := 'A'; c <= 'G'; c++ {
		names = append(names, "p"+string(c)+"."+strings.Repeat("x", 124))
	}
	return strings.Join(append(names, "o."+strings.Repeat("z", 122), "x.y"), ",")
}

func TestB5Wire(t *testing.T) {
	full := b5FullList()
	for _, tc := range []struct {
		values nextBridgeLists
		word   string
	}{
		{nextBridgeLists{"0", "0", "0"}, "1a0010010010d865a50ad523f0d"},
		{nextBridgeLists{"org.example", "org.fast,org.example", "org.chain"}, "1a00b014009a78c147d280a3026"},
		{nextBridgeLists{"o." + strings.Repeat("a", 88), "0", "0"}, "1a05a001001e369858a85685708"},
		{nextBridgeLists{"o." + strings.Repeat("a", 89), "0", "0"}, "1a05b0010015d1d67b9e8ba4e71"},
		{nextBridgeLists{"o." + strings.Repeat("a", 90), "0", "0"}, "1a05c001001ee3b6b8eb37d15ca"},
		{nextBridgeLists{full, full, full}, "1b400400400fd554501484ae265"},
	} {
		if got := tc.values.marker(tc.word[1]); got != tc.word || !validNextMarker(got) {
			t.Fatalf("marker %q, want %q", got, tc.word)
		}
		for _, old := range []string{"", tc.word, "1a00b014009a78c147d280a3026"} {
			if n := len(tc.values.script(b5ID, old)); n > 4000 {
				t.Fatalf("oversized command: %d", n)
			}
		}
	}
	for _, v := range []string{"", "0", "1c00b014009a78c147d280a3026", "1a000014009a78c147d280a3026", "1a401014009a78c147d280a3026", "1a00b014009a78c147d280a302X", "1a00b014009a78c147d280a302;"} {
		if validNextMarker(v) {
			t.Fatal("accepted invalid marker", v)
		}
	}
}

func TestB5Guards(t *testing.T) {
	s := nextBridgeTestSettings(t, "", map[string]string{instsettings.BridgeGamesEnv: "org.example"})
	boot := func(marker string) string { return b5ID + "\norg.example\n0\n0\n" + marker + "\nok" }
	for _, out := range []string{"", boot("bad"), boot("'; exit 0; #"), boot("") + "\nextra", strings.Replace(boot(""), "org.example", "org.example,bad", 1), strings.Replace(boot(""), "org.example", "", 1), strings.Replace(boot(""), "org.example", b5FullList()+"a", 1), strings.Replace(boot(""), b5ID, "wrong", 1)} {
		calls := 0
		if syncNextLists(s, b5ID, func(string) adb.Result { calls++; return adb.Result{Out: out} }) || calls != 1 {
			t.Fatalf("bad probe accepted or wrote: %q", out)
		}
	}
	if !syncNextLists(s, b5ID, func(script string) adb.Result {
		if strings.Contains(script, "setprop") {
			t.Fatal("identical boot rewritten")
		}
		return adb.Result{Out: strings.ReplaceAll(boot(""), "\n", "\r\n")}
	}) {
		t.Fatal("matching baseline rejected")
	}
	noShell := func(string) adb.Result { t.Fatal("unexpected shell"); return adb.Result{} }
	if syncNextLists(s, "bad; id", noShell) {
		t.Fatal("invalid ID")
	}
	for _, bad := range []string{"a.b;id", "a.b\nid", "a.b $(id)", "a.b'", "a.b,c.d", "*"} {
		s.BridgeGames = []string{bad}
		if syncNextLists(s, b5ID, noShell) {
			t.Fatal("invalid package", bad)
		}
	}
	s.BridgeGames = strings.Split(b5FullList()+"a", ",")
	if syncNextLists(s, b5ID, noShell) {
		t.Fatal("oversized list")
	}
	// The capability is intentionally still off. Even a stale caller's true
	// marker must not cause a shell request (the Manager has no ADB client).
	if engineCaps(engine.Next).Bridge {
		t.Fatal("Next bridge must remain opt-in work in progress")
	}
	inst := &avd.Instance{Engine: engine.Next, Config: avd.NewIni()}
	inst.Config.Set("image.sysdir.1", "system-images/android-37.0/google_apis_playstore/x86_64/")
	s.NextKernelSU = "on"
	(&Manager{}).setupNextBridgeLists(context.Background(), inst, s, setupAdopted, StartOptions{bridgeMarker: true}, b5ID)
}

// All external guest tools are shell functions. No SDK, device, Android
// property area or real /proc entry is touched, including on Linux.
const b5FakeShell = `
cat() { [ "$1" = /proc/sys/kernel/random/boot_id ] || exit 2; echo "$BOOT"; }
getenforce() { echo "$MODE"; }
sha256sum() {
  case "$1" in
    /system/lib64/libmodavd_bridge.so) echo "$SHIM  $1";;
    /system/lib64/libmodavd_gate_next.so) echo "$GATE  $1";;
    *) return 2;;
  esac
}
getprop() {
  case "$1" in
    -Z) [ "$2" = debug.modavd.bridge.current ] || return 2; echo "$LABEL";;
    sys.boot_completed) echo 1;;
    ro.dalvik.vm.native.bridge) echo "$ENTRY";;
    ro.boot.modavd.bridge.games) echo "$GAMES";;
    ro.boot.modavd.bridge.nosigsegv|ro.boot.modavd.bridge.chain) echo 0;;
    debug.modavd.bridge.*)
      if [ "$1" = "$BAD_READ" ]; then echo wrong; return; fi
      x=
      if [ -f "$1" ]; then IFS= read -r x < "$1"; fi
      echo "$x";;
    *) return 2;;
  esac
}
setprop() {
  case "$1" in
    debug.modavd.bridge.[ab].*|debug.modavd.bridge.current) ;;
    *) return 2;;
  esac
  [ "$1" != "$DENY" ] && [ "${#2}" -le 90 ] || return 1
  printf '%s\n' "$1" >> writes
  printf '%s\n' "$2" > "$1"
  if [ "$1" = "$RACE" ]; then BOOT=changed; fi
}
`

type b5Fixture struct {
	t                                                  *testing.T
	sh, dir, mode, label, entry, shim, deny, bad, race string
}

func newB5Fixture(t *testing.T) *b5Fixture {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no POSIX shell")
	}
	return &b5Fixture{t: t, sh: sh, dir: t.TempDir(), mode: "Enforcing", label: "u:object_r:debug_prop:s0", entry: nextShimName, shim: nextBridgeProfile().Files[0].SHA256}
}

func (f *b5Fixture) run(script string) adb.Result {
	f.t.Helper()
	cmd := exec.Command(f.sh, "-s")
	cmd.Dir = f.dir
	cmd.Env = append(os.Environ(), "BOOT="+b5ID, "MODE="+f.mode, "LABEL="+f.label, "ENTRY="+f.entry, "GAMES=0", "SHIM="+f.shim, "GATE="+nextBridgeProfile().Files[1].SHA256, "DENY="+f.deny, "BAD_READ="+f.bad, "RACE="+f.race)
	cmd.Stdin = strings.NewReader(b5FakeShell + script + "\n")
	out, err := cmd.CombinedOutput()
	code := 0
	if err != nil {
		code = 1
	}
	return adb.Result{Code: code, Out: strings.TrimSpace(string(out))}
}

func (f *b5Fixture) read(name string) string {
	f.t.Helper()
	data, err := os.ReadFile(filepath.Join(f.dir, name))
	if err != nil {
		f.t.Fatal(err)
	}
	return strings.TrimSpace(string(data))
}

func TestB5Publish(t *testing.T) {
	f := newB5Fixture(t)
	const current = nextLivePrefix + ".current"
	const first = "1a00b014009a78c147d280a3026"
	s := nextBridgeTestSettings(t, "bridge_games = [\"org.example\"]\nndk_fast_sigsegv = [\"org.fast\", \"org.example\"]\nndk_direct_chain = [\"org.chain\"]\n", nil)
	if !syncNextLists(s, b5ID, f.run) || f.read(current) != first {
		t.Fatal("did not publish first bank")
	}
	writes := f.read("writes")
	if !strings.HasSuffix(writes, "\n"+current) || strings.Count(writes, "\n") != 3 {
		t.Fatal("marker not last", writes)
	}
	if !syncNextLists(s, b5ID, f.run) || f.read("writes") != writes {
		t.Fatal("repeated edit rewrote properties")
	}
	f.bad = nextLivePrefix + ".a.games.0"
	if syncNextLists(s, b5ID, f.run) || f.read("writes") != writes {
		t.Fatal("corrupt read confirmed")
	}
	f.bad = ""
	full := b5FullList()
	s = nextBridgeTestSettings(t, "", map[string]string{instsettings.BridgeGamesEnv: full, instsettings.NDKFastSigsegvEnv: full, instsettings.NDKDirectChainEnv: full})
	if !syncNextLists(s, b5ID, f.run) || f.read(current) != "1b400400400fd554501484ae265" {
		t.Fatal("full second bank")
	}
	for _, key := range nextListNames {
		if got := f.read(nextLivePrefix + ".b." + key + ".11"); got != full[990:] {
			t.Fatal("last chunk", got)
		}
	}
	s = nextBridgeTestSettings(t, "", nil)
	if !syncNextLists(s, b5ID, f.run) || f.read(current) != "1a0010010010d865a50ad523f0d" {
		t.Fatal("auto must clear every list")
	}
}

func TestB5FailureBeforeCommit(t *testing.T) {
	f := newB5Fixture(t)
	const current = nextLivePrefix + ".current"
	const old = "1a0010010010d865a50ad523f0d"
	if err := os.WriteFile(filepath.Join(f.dir, current), []byte(old+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	s := nextBridgeTestSettings(t, "bridge_games = [\"org.example\"]\n", nil)
	fail := func() {
		t.Helper()
		if syncNextLists(s, b5ID, f.run) || f.read(current) != old {
			t.Fatal("unexpected success or earlier bank lost")
		}
	}
	f.mode = "Permissive"
	fail()
	f.mode = "Enforcing"
	f.label = "u:object_r:default_prop:s0"
	fail()
	f.label = "u:object_r:debug_prop:s0"
	f.entry = "libndk_translation.so"
	fail()
	f.entry = nextShimName
	f.shim = "stale"
	fail()
	f.shim = nextBridgeProfile().Files[0].SHA256
	if _, err := os.Stat(filepath.Join(f.dir, "writes")); !os.IsNotExist(err) {
		t.Fatal("probe failure wrote a property")
	}
	f.deny = nextLivePrefix + ".b.nosigsegv.0"
	fail()
	f.deny = current
	fail()
	f.deny = ""
	f.bad = nextLivePrefix + ".b.games.0"
	fail()
	f.bad = ""
	f.race = nextLivePrefix + ".b.chain.0"
	fail()
	f.race = ""
	if !syncNextLists(s, b5ID, f.run) {
		t.Fatal("retry after interrupted stage")
	}
}
