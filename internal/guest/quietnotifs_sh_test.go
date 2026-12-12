package guest

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"modavd/internal/testutil"
)

// qnGuest is a fake guest for modavd-quietnotifs.sh under a POSIX sh (Git's on Windows). Its state is files in a
// temporary directory (MODAVD_QN_STATE). Stubs on PATH:
//   - cmd phone cc set-value -p <key> <value> writes cc.<key> (does nothing when cc.fail exists); get-value prints the
//     key, its type and the value the way the guest does, the stock value without an override. A guest that has
//     just booted is a file young holding K: the first K get-value calls print the stock value and a set-value
//     before them is dropped without a word, and gsm.sim.state is READY until then (LOADED afterwards);
//   - dumpsys netpolicy prints the inferred carrier policy, its warning and limit off once both thresholds are -2
//     (always the stock ones with policy.stuck), plus the line in user.policy when there is one;
//   - getprop gsm.sim.state prints the file sim.state when there is one (a SIM that never loads);
//   - sleep logs the call and moves the fake clock date +%s prints one second on.
type qnGuest struct {
	t          *testing.T
	sh, state  string
	scriptPath string
	env        []string
}

const qnStockPolicy = "  NetworkPolicy{template=NetworkTemplate: matchRule=CARRIER, matchSubscriberIds=[310260...], metered=YES " +
	"cycleRule=RecurrenceRule{start=2025-01-01T00:00Z end=null period=P1M} warningBytes=%W limitBytes=%L " +
	"lastWarningSnooze=-1 lastLimitSnooze=-1 lastRapidSnooze=-1 metered=true inferred=true}"

func newQNGuest(t *testing.T) *qnGuest {
	t.Helper()
	testutil.SkipGuestShellOnWindows(t)
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	for _, tool := range []string{"awk", "tr", "grep", "sed", "head", "cat", "rm"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skip("no " + tool)
		}
	}
	base := testutil.TempDir(t)
	if strings.ContainsAny(base, " \t") {
		t.Skip("the temporary directory has a space in its path (the guest's never do)")
	}
	g := &qnGuest{t: t, sh: sh, state: filepath.Join(base, "state")}
	bin := filepath.Join(base, "bin")
	for _, d := range []string{bin, g.state} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// young: the guest has not got further than K get-value calls yet (gets counts them)
	const young = `young() { k=$(cat "$Q/young" 2>/dev/null || echo 0); n=$(cat "$Q/gets" 2>/dev/null || echo 0); [ "$n" -lt "$k" ]; }
`
	stub := func(name, body string) {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\nQ=$MODAVD_QN_STATE\n"+young+body+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	stub("cmd", `case "$1 $2 $3" in
"phone cc set-value")
	[ "$4" = -p ] || { echo "not persistent: $*" >> "$Q/errors"; exit 1; }
	[ -e "$Q/cc.fail" ] && { echo "Previous value:"; exit 0; }
	young && { echo "Previous value:"; exit 0; }
	printf '%s\n' "$6" > "$Q/cc.$5"; echo "New value:"; exit 0 ;;
"phone cc get-value")
	case "$4" in
	data_rapid_notification_bool) type=BOOLEAN; v=true ;;
	*) type=LONG; v=-1 ;;
	esac
	young || { [ -e "$Q/cc.$4" ] && v=$(cat "$Q/cc.$4"); }
	echo $(( $(cat "$Q/gets" 2>/dev/null || echo 0) + 1 )) > "$Q/gets"
	printf '%-70s %-15s %s\n' "$4" "$type" "$v"; exit 0 ;;
esac
echo "cmd: unexpected $*" >> "$Q/errors"; exit 255`)
	stub("dumpsys", `[ "$1" = netpolicy ] || exit 1
w=2147483648; l=-1
if [ ! -e "$Q/policy.stuck" ] && [ "$(cat "$Q/cc.data_warning_threshold_bytes_long" 2>/dev/null)" = -2 ] &&
	[ "$(cat "$Q/cc.data_limit_threshold_bytes_long" 2>/dev/null)" = -2 ]; then w=-1; l=-1; fi
echo "Restrict background: false"
echo "Metered ifaces: {eth0}"
echo '`+qnStockPolicy+`' | sed "s/%W/$w/; s/%L/$l/"
[ -e "$Q/user.policy" ] && cat "$Q/user.policy"
exit 0`)
	stub("getprop", `[ "$1" = gsm.sim.state ] || exit 1
[ -e "$Q/sim.state" ] && { cat "$Q/sim.state"; exit 0; }
if young; then echo READY; else echo LOADED; fi`)
	stub("date", `[ "$1" = +%s ] || exit 1
cat "$Q/clock" 2>/dev/null || echo 1000000`)
	stub("sleep", `echo s >> "$Q/sleeps"
echo $(( $(cat "$Q/clock" 2>/dev/null || echo 1000000) + 1 )) > "$Q/clock"`)
	g.env = append(os.Environ(), "MODAVD_QN_STATE="+filepath.ToSlash(g.state), "MODAVD_PS_STUBS="+filepath.ToSlash(bin),
		"MODAVD_QUIET_WAIT=3", "MODAVD_QUIET_CC_WAIT=3")
	b, err := Script(QuietNotifs)
	if err != nil {
		t.Fatal(err)
	}
	g.scriptPath = filepath.Join(base, QuietNotifs)
	if err := os.WriteFile(g.scriptPath, b, 0o644); err != nil {
		t.Fatal(err)
	}
	return g
}

func (g *qnGuest) touch(name, data string) {
	g.t.Helper()
	if err := os.WriteFile(filepath.Join(g.state, name), []byte(data), 0o644); err != nil {
		g.t.Fatal(err)
	}
}

func (g *qnGuest) remove(name string) { os.Remove(filepath.Join(g.state, name)) }

func (g *qnGuest) read(name string) string {
	b, _ := os.ReadFile(filepath.Join(g.state, name))
	return strings.TrimSpace(strings.ReplaceAll(string(b), "\r", ""))
}

// qnRunTimeout bounds one run of the script: a loop that does not end (a wait that is not a number of seconds, a
// round count that never gets there) fails the test in this time and not at go test's own limit. The longest runs
// (the default 12 s wait, 13 rounds of fake guest commands) take about 30 s on a busy CI machine, several side by
// side (ModAVD/ModAVD#403); the limit is for a run that does not end, not for a slow one.
const qnRunTimeout = 3 * time.Minute

// run runs the script (with the parts to do, none = data) and returns its output and exit code; the stubs must have
// seen no unexpected call.
func (g *qnGuest) run(parts ...string) (string, int) {
	g.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), qnRunTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, g.sh, append([]string{"-c", stubbedSh, "sh", filepath.ToSlash(g.scriptPath)}, parts...)...)
	cmd.Env = g.env
	cmd.WaitDelay = 5 * time.Second // a child of the killed sh may hold the pipe
	out, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		g.t.Fatalf("the script did not end within %v\n%s", qnRunTimeout, out)
	}
	code := 0
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		code = exit.ExitCode()
	} else if err != nil {
		g.t.Fatal(err)
	}
	if e := g.read("errors"); e != "" {
		g.t.Fatalf("unexpected stub calls: %s", e)
	}
	return strings.ReplaceAll(string(out), "\r", ""), code
}

func lastLine(out string) string {
	lines := strings.Split(strings.TrimSpace(out), "\n")
	return lines[len(lines)-1]
}

// A stock instance: the three carrier config overrides are written persistently and the policy follows. A second run
// (a retry) sets them again and ends the same way.
func TestQuietNotifsStock(t *testing.T) {
	g := newQNGuest(t)
	for run := 1; run <= 2; run++ {
		out, code := g.run()
		if code != 0 || lastLine(out) != "result: ok" {
			t.Fatalf("run %d: exit %d\n%s", run, code, out)
		}
		for key, want := range map[string]string{
			"cc.data_warning_threshold_bytes_long": "-2",
			"cc.data_limit_threshold_bytes_long":   "-2",
			"cc.data_rapid_notification_bool":      "false",
		} {
			if got := g.read(key); got != want {
				t.Errorf("run %d: %s = %q, want %q", run, key, got, want)
			}
		}
		if !strings.Contains(out, "policy: no data warning or limit") {
			t.Errorf("run %d: no policy line\n%s", run, out)
		}
	}
	if g.read("sleeps") != "" {
		t.Errorf("waited although the policy followed at once: %q", g.read("sleeps"))
	}
}

// A data warning the user set in Settings is a policy of its own (inferred=false): the system leaves it, and so does
// the check.
func TestQuietNotifsUserPolicyStays(t *testing.T) {
	g := newQNGuest(t)
	g.touch("user.policy", "  NetworkPolicy{template=NetworkTemplate: matchRule=CARRIER, warningBytes=5368709120 limitBytes=-1 metered=true inferred=false}\n")
	if out, code := g.run(); code != 0 || lastLine(out) != "result: ok" {
		t.Fatalf("exit %d\n%s", code, out)
	}
}

// A policy that does not follow within MODAVD_QUIET_WAIT seconds is a failure, after waiting for it.
func TestQuietNotifsPolicyStuck(t *testing.T) {
	g := newQNGuest(t)
	g.touch("policy.stuck", "")
	out, code := g.run()
	if code != 1 || lastLine(out) != "result: failed" ||
		!strings.Contains(out, "policy failed: warningBytes=2147483648 limitBytes=-1") {
		t.Fatalf("exit %d\n%s", code, out)
	}
	if got := strings.Count(g.read("sleeps"), "s"); got != 3 {
		t.Errorf("slept %d times, want 3", got)
	}
}

// set-value's own "New value" is not trusted: what get-value reads back is the check. Without the override the
// policy is not even looked at.
func TestQuietNotifsCarrierConfigNotSet(t *testing.T) {
	g := newQNGuest(t)
	g.touch("cc.fail", "")
	out, code := g.run()
	if code != 1 || lastLine(out) != "result: failed" ||
		!strings.Contains(out, "cc failed: data_warning_threshold_bytes_long=-1 (want -2)") ||
		!strings.Contains(out, "cc failed: data_rapid_notification_bool=true (want false)") ||
		strings.Contains(out, "policy") {
		t.Fatalf("exit %d\n%s", code, out)
	}
	g.remove("cc.fail")
	if out, code := g.run(); code != 0 || lastLine(out) != "result: ok" {
		t.Fatalf("retry: exit %d\n%s", code, out)
	}
}

// A guest that has just booted (ModAVD/ModAVD#263 on a device: the first 1-3 s the carrier config prints the stock
// values and drops a set-value, the SIM is not LOADED yet): set and read back are one round that repeats a second
// apart, until the guest is up.
func TestQuietNotifsJustBooted(t *testing.T) {
	// K get-value calls before it is up: 3 per round, so K = 3 means one lost round, K = 6 two
	for k, rounds := range map[string]int{"3": 2, "6": 3, "1": 2} {
		t.Run("K="+k, func(t *testing.T) {
			g := newQNGuest(t)
			g.touch("young", k)
			out, code := g.run()
			if code != 0 || lastLine(out) != "result: ok" {
				t.Fatalf("exit %d\n%s", code, out)
			}
			if want := fmt.Sprintf("cc wait: rounds=%d seconds=%d", rounds, rounds-1); !strings.Contains(out, want) {
				t.Errorf("no %q in\n%s", want, out)
			}
			if strings.Contains(out, "cc failed") {
				t.Errorf("a failed round is in the output\n%s", out)
			}
			if got := strings.Count(g.read("sleeps"), "s"); got != rounds-1 {
				t.Errorf("slept %d times, want %d", got, rounds-1)
			}
			for key, want := range map[string]string{
				"cc.data_warning_threshold_bytes_long": "-2",
				"cc.data_limit_threshold_bytes_long":   "-2",
				"cc.data_rapid_notification_bool":      "false",
			} {
				if got := g.read(key); got != want {
					t.Errorf("%s = %q, want %q", key, got, want)
				}
			}
		})
	}
	t.Run("up at once", func(t *testing.T) {
		g := newQNGuest(t)
		out, _ := g.run()
		if !strings.Contains(out, "cc wait: rounds=1 seconds=0") {
			t.Errorf("no first-round line in\n%s", out)
		}
	})
}

// A guest that never gets up (or MODAVD_QUIET_CC_WAIT of 2 s on a slow one) is a failure after the wait, and the wait
// has a limit: 2 s are 2 sleeps and 3 rounds, whatever the guest does.
func TestQuietNotifsNeverUp(t *testing.T) {
	g := newQNGuest(t)
	g.touch("young", "1000")
	g.env = append(g.env, "MODAVD_QUIET_CC_WAIT=2")
	out, code := g.run()
	// the limit by the script's own clock (the fake date and sleep); the wall clock only measures how fast the fake
	// guest's commands start (ModAVD/ModAVD#403)
	if got := g.read("clock"); got != "1000002" {
		t.Errorf("the script's clock ended at %q, want 2 s after 1000000", got)
	}
	if code != 1 || lastLine(out) != "result: failed" ||
		!strings.Contains(out, "cc failed: sim=READY (want LOADED)") ||
		!strings.Contains(out, "cc failed: data_warning_threshold_bytes_long=-1 (want -2)") ||
		strings.Contains(out, "cc wait:") || strings.Contains(out, "policy") {
		t.Fatalf("exit %d\n%s", code, out)
	}
	if got := strings.Count(g.read("sleeps"), "s"); got != 2 {
		t.Errorf("slept %d times, want 2", got)
	}
	if got := g.read("gets"); got != "9" {
		t.Errorf("get-value ran %s times, want 9 (3 rounds of 3)", got)
	}
	// nothing was stored by the dropped set-values
	if g.read("cc.data_warning_threshold_bytes_long") != "" {
		t.Error("dropped set-value stored")
	}
}

// An image whose SIM never gets LOADED (a system without one, or one that stays ABSENT) must not fail for ever: the
// values read back right, so when the wait is used up that decides, and the output says the SIM state and that the
// read-back did. It waits the whole time first, for a SIM that may still come up.
func TestQuietNotifsSimNeverLoaded(t *testing.T) {
	g := newQNGuest(t)
	g.touch("sim.state", "ABSENT\n")
	out, code := g.run()
	if code != 0 || lastLine(out) != "result: ok" ||
		!strings.Contains(out, "cc wait: rounds=4 seconds=3 sim=ABSENT") ||
		!strings.Contains(out, "cc: sim=ABSENT (not LOADED within 3 s), judged by the read-back") ||
		!strings.Contains(out, "cc: data_warning_threshold_bytes_long=-2") ||
		!strings.Contains(out, "policy: no data warning or limit") || !strings.Contains(out, "part data: ok") ||
		strings.Contains(out, "failed") {
		t.Fatalf("exit %d\n%s", code, out)
	}
	if got := strings.Count(g.read("sleeps"), "s"); got != 3 {
		t.Errorf("slept %d times, want 3 (the whole wait)", got)
	}
}

// Only a SIM that is not about to change lets the read-back decide: a part of gsm.sim.state (comma-separated, whole
// parts) that is READY or NOT_READY, or no state at all, is a SIM that may still come up, and the overrides set before
// it did are lost - so a failure (the next boot tries again), whatever the read-back says.
func TestQuietNotifsSimStillChanging(t *testing.T) {
	for _, sim := range []string{"READY", "NOT_READY", "", "ABSENT,READY", "NOT_READY,ABSENT", "READY,NOT_READY", "UNKNOWN,READY,ABSENT"} {
		t.Run("sim="+sim, func(t *testing.T) {
			g := newQNGuest(t)
			g.touch("sim.state", sim+"\n")
			out, code := g.run()
			shown := sim
			if shown == "" {
				shown = "?"
			}
			if code != 1 || lastLine(out) != "result: failed" ||
				!strings.Contains(out, "cc failed: sim="+shown+" (want LOADED)\n") ||
				!strings.Contains(out, "part data: failed\n") ||
				strings.Contains(out, "judged by the read-back") || strings.Contains(out, "cc wait:") || strings.Contains(out, "policy") {
				t.Fatalf("exit %d\n%s", code, out)
			}
			if got := strings.Count(g.read("sleeps"), "s"); got != 3 {
				t.Errorf("slept %d times, want 3 (the whole wait)", got)
			}
		})
	}
}

// A SIM that is settled without being loaded (none, unknown, waiting for a PIN, several slots none of which is
// READY / NOT_READY) is judged by the read-back, with the state of the last round said.
func TestQuietNotifsSimSettledNotLoaded(t *testing.T) {
	for _, sim := range []string{"ABSENT", "UNKNOWN", "PIN_REQUIRED", "ABSENT,ABSENT", "PIN_REQUIRED,ABSENT"} {
		t.Run("sim="+sim, func(t *testing.T) {
			g := newQNGuest(t)
			g.touch("sim.state", sim+"\n")
			out, code := g.run("data")
			if code != 0 || lastLine(out) != "result: ok" ||
				!strings.Contains(out, "cc wait: rounds=4 seconds=3 sim="+sim+"\n") ||
				!strings.Contains(out, "cc: sim="+sim+" (not LOADED within 3 s), judged by the read-back\n") ||
				!strings.Contains(out, "part data: ok\n") || strings.Contains(out, "failed") {
				t.Fatalf("exit %d\n%s", code, out)
			}
		})
	}
}

// A SIM with a LOADED part is loaded, whatever the other slots say: the normal way, no wait, no word about the SIM.
func TestQuietNotifsSimLoadedWithOtherParts(t *testing.T) {
	for _, sim := range []string{"LOADED", "LOADED,ABSENT", "ABSENT,LOADED", "LOADED,READY"} {
		t.Run("sim="+sim, func(t *testing.T) {
			g := newQNGuest(t)
			g.touch("sim.state", sim+"\n")
			out, code := g.run("data")
			if code != 0 || lastLine(out) != "result: ok" || !strings.Contains(out, "cc wait: rounds=1 seconds=0\n") ||
				strings.Contains(out, "judged by the read-back") || g.read("sleeps") != "" {
				t.Fatalf("exit %d, sleeps %q\n%s", code, g.read("sleeps"), out)
			}
		})
	}
}

// The SIM that comes up during the wait: the round that sees it counts, a read-back from before does not.
func TestQuietNotifsSimLoadsLate(t *testing.T) {
	g := newQNGuest(t)
	g.touch("young", "6") // READY for the first two rounds, LOADED from the third
	out, code := g.run()
	if code != 0 || lastLine(out) != "result: ok" || !strings.Contains(out, "cc wait: rounds=3 seconds=2\n") ||
		strings.Contains(out, "judged by the read-back") {
		t.Fatalf("exit %d\n%s", code, out)
	}
}

// Neither a SIM that is LOADED nor values that read back: failed, and the output says both.
func TestQuietNotifsSimNotLoadedAndNotReadBack(t *testing.T) {
	g := newQNGuest(t)
	g.touch("sim.state", "ABSENT\n")
	g.touch("cc.fail", "")
	out, code := g.run()
	if code != 1 || lastLine(out) != "result: failed" ||
		!strings.Contains(out, "cc failed: sim=ABSENT (want LOADED)") ||
		!strings.Contains(out, "cc failed: data_warning_threshold_bytes_long=-1 (want -2)") ||
		!strings.Contains(out, "part data: failed") || strings.Contains(out, "cc wait:") || strings.Contains(out, "policy") {
		t.Fatalf("exit %d\n%s", code, out)
	}
	g.remove("cc.fail")
	g.remove("sim.state")
	if out, code := g.run(); code != 0 || lastLine(out) != "result: ok" {
		t.Fatalf("retry: exit %d\n%s", code, out)
	}
}

// The two waits are seconds: anything that is not a short whole number is the default (12 s for the carrier config,
// 10 s for the policy), checked once at the start; before that a text there made the loops run for ever.
func TestQuietNotifsWaitsFromEnvironment(t *testing.T) {
	for _, bad := range []string{"abc", "-1", "99999", ""} {
		t.Run("CC_WAIT="+bad, func(t *testing.T) {
			t.Parallel()
			g := newQNGuest(t)
			g.touch("young", "1000")
			g.env = append(g.env, "MODAVD_QUIET_CC_WAIT="+bad)
			out, code := g.run("data")
			if code != 1 || lastLine(out) != "result: failed" {
				t.Fatalf("exit %d\n%s", code, out)
			}
			if got := strings.Count(g.read("sleeps"), "s"); got != 12 {
				t.Errorf("slept %d times, want the default 12", got)
			}
			// The wait by the script's own clock (the fake date and sleep), not by the wall clock: 13 rounds of fake
			// guest commands under Git's sh take about 30 s on a CI machine, several of these side by side
			// (ModAVD/ModAVD#403). A loop that does not end is qnRunTimeout's.
			if got := g.read("clock"); got != "1000012" {
				t.Errorf("the script's clock ended at %q, want 12 s after 1000000", got)
			}
		})
		t.Run("WAIT="+bad, func(t *testing.T) {
			t.Parallel()
			g := newQNGuest(t)
			g.touch("policy.stuck", "")
			g.env = append(g.env, "MODAVD_QUIET_WAIT="+bad)
			out, code := g.run("data")
			if code != 1 || !strings.Contains(out, "policy failed") {
				t.Fatalf("exit %d\n%s", code, out)
			}
			if got := strings.Count(g.read("sleeps"), "s"); got != 10 {
				t.Errorf("slept %d times, want the default 10", got)
			}
		})
	}
	t.Run("numbers are used", func(t *testing.T) {
		g := newQNGuest(t)
		g.touch("policy.stuck", "")
		g.env = append(g.env, "MODAVD_QUIET_WAIT=0")
		if out, code := g.run("data"); code != 1 || !strings.Contains(out, "policy failed") || g.read("sleeps") != "" {
			t.Fatalf("exit %d, sleeps %q\n%s", code, g.read("sleeps"), out)
		}
	})
}

// The script's argument is the part to do (the manager asks for "data"), and none means data: it says "part data: ok"
// when done.
func TestQuietNotifsParts(t *testing.T) {
	for _, args := range [][]string{nil, {"data"}} {
		g := newQNGuest(t)
		out, code := g.run(args...)
		if code != 0 || lastLine(out) != "result: ok" || !strings.Contains(out, "part data: ok\n") ||
			strings.Contains(out, "safety") {
			t.Fatalf("args %q: exit %d\n%s", args, code, out)
		}
		if g.read("cc.data_warning_threshold_bytes_long") != "-2" {
			t.Errorf("args %q: carrier config not set", args)
		}
	}
	// a part the script does not know is not run: nothing is set, and it has nothing to fail
	g := newQNGuest(t)
	if out, code := g.run("other"); code != 0 || strings.Contains(out, "part data") || g.read("gets") != "" {
		t.Errorf("exit %d, gets %q\n%s", code, g.read("gets"), out)
	}
}
