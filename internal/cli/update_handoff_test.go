//go:build windows

package cli

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"modavd/internal/errs"
	"modavd/internal/root"
	"modavd/internal/update"
)

const cliHandoffID update.HandoffID = "0123456789abcdef0123456789abcdef"

// handoffHarness: a root in a temp dir, and recording fakes for the three hand-off steps.
func handoffHarness(t *testing.T) (*harness, *root.Root, *[]string) {
	t.Helper()
	r := &root.Root{Dir: t.TempDir()}
	h := newHarness()
	h.resolve = func(string) (*root.Root, error) { return r, nil }
	var calls []string
	h.waitExit = func(ctx context.Context, pid int, timeout time.Duration) bool {
		calls = append(calls, "wait "+itoa(pid)+" "+timeout.String())
		return true
	}
	h.updateInstall = func(ctx context.Context, u *update.Updater) (*update.Status, error) {
		calls = append(calls, "install")
		return &update.Status{Updated: true, CurrentVersion: "v0.40.0", Message: "已更新到 0.40.0", Notices: []string{}}, nil
	}
	h.reopen = func(exe string, args []string) error {
		calls = append(calls, "reopen "+exe+" "+strings.Join(args, " "))
		return nil
	}
	return h, r, &calls
}

func TestUpdateHandoffRejectsInvalidIDBeforeInstall(t *testing.T) {
	for _, args := range [][]string{
		{"update", "install", "--handoff-id", string(cliHandoffID)},
		{"update", "check", "--handoff-id", string(cliHandoffID)},
		{"update", "install", "--reopen", `C:\ModAVD\ModAVD.exe`, "--handoff-id", "../bad"},
	} {
		h, _, calls := handoffHarness(t)
		if res := h.run(t, nil, args...); res.code != 2 || len(*calls) != 0 {
			t.Fatalf("args %v: code %d, calls %v", args, res.code, *calls)
		}
	}
}

func TestUpdateHandoffReopenFailureDiscardsOnlyOwnResult(t *testing.T) {
	h, r, _ := handoffHarness(t)
	other, err := update.NewHandoffID()
	if err != nil {
		t.Fatal(err)
	}
	if err := update.SaveHandoff(r, update.NewHandoffResult(other, nil, nil, time.Now())); err != nil {
		t.Fatal(err)
	}
	h.reopen = func(string, []string) error { return errors.New("cannot start") }
	res := h.run(t, nil, "update", "install", "--reopen", `C:\ModAVD\ModAVD.exe`, "--handoff-id", string(cliHandoffID))
	if res.code != 0 || !strings.Contains(res.stderr, "cannot start") {
		t.Fatalf("install result changed: %+v", res)
	}
	if update.TakeHandoff(r, cliHandoffID, time.Now()) != nil {
		t.Fatal("failed restart left a result")
	}
	if update.TakeHandoff(r, other, time.Now()) == nil {
		t.Fatal("failed restart discarded another result")
	}
}

func TestUpdateHandoffGeneratesDistinctIDsForRetries(t *testing.T) {
	h, r, _ := handoffHarness(t)
	var ids []update.HandoffID
	h.reopen = func(_ string, args []string) error {
		if len(args) != 3 || args[0] != "--no-window" || args[1] != update.HandoffArg {
			t.Fatalf("restart args: %q", args)
		}
		id, err := update.ParseHandoffID(args[2])
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
		return nil
	}
	for range 2 {
		if res := h.run(t, nil, "update", "install", "--reopen", `C:\ModAVD\ModAVD.exe`, "--reopen-arg", "--no-window"); res.code != 0 {
			t.Fatalf("exit %d", res.code)
		}
	}
	if ids[0] == ids[1] {
		t.Fatal("retry reused the previous handoff ID")
	}
	for _, id := range ids {
		if result := update.TakeHandoff(r, id, time.Now()); result == nil || result.ID != id {
			t.Fatalf("missing matching result for %s: %+v", id, result)
		}
	}
}

func TestUpdateHandoffOptionsOnlyWithInstall(t *testing.T) {
	for _, args := range [][]string{
		{"update", "check", "--after-pid", "5"},
		{"update", "--handoff-id", string(cliHandoffID), "--reopen", `C:\x\ModAVD.exe`},
		{"update", "prepare", "--reopen-arg", "--no-window"},
		{"update", "install", "--reopen-arg", "--no-window"},
		{"update", "install", "--handoff-id", string(cliHandoffID), "--reopen", `ModAVD.exe`},
		{"update", "install", "--after-pid", "-1"},
	} {
		h, _, calls := handoffHarness(t)
		res := h.run(t, nil, append(args, "--json")...)
		if res.code != 2 || len(*calls) != 0 {
			t.Errorf("%v: exit %d, calls %v, stderr %q", args, res.code, *calls, res.stderr)
		}
	}
}

func TestUpdateHandoffWaitsInstallsThenReopens(t *testing.T) {
	h, r, calls := handoffHarness(t)
	exe := `C:\ModAVD\ModAVD.exe`
	res := h.run(t, nil, "update", "install", "--after-pid", "4242", "--handoff-id", string(cliHandoffID), "--reopen", exe,
		"--reopen-arg", "--root", "--reopen-arg", `C:\ModAVD`, "--reopen-arg", "--no-window", "--json")
	if res.code != 0 {
		t.Fatalf("exit %d: %s %s", res.code, res.stdout, res.stderr)
	}
	want := []string{"wait 4242 " + update.AfterPIDWait.String(), "install", "reopen " + exe + ` --root C:\ModAVD --no-window --update-handoff ` + string(cliHandoffID)}
	if !slices.Equal(*calls, want) {
		t.Fatalf("calls %v, want %v", *calls, want)
	}
	if d := envelope(t, res.stdout)["data"].(map[string]any); d["updated"] != true || d["current_version"] != "v0.40.0" {
		t.Errorf("data %v", d)
	}
	got := update.TakeHandoff(r, cliHandoffID, time.Now())
	if got == nil || !got.OK || !got.Updated || got.Version != "v0.40.0" || got.Message != "已更新到 0.40.0" || got.Error != nil {
		t.Fatalf("handoff %+v", got)
	}
	if update.TakeHandoff(r, cliHandoffID, time.Now()) != nil {
		t.Error("the result was not removed when taken")
	}
}

// The manager does not exit: nothing is installed, the result says so and the manager is still started (a second
// launch only brings up the running one's window), so the user is never left without one.
func TestUpdateHandoffManagerStillRunning(t *testing.T) {
	h, r, calls := handoffHarness(t)
	h.waitExit = func(ctx context.Context, pid int, timeout time.Duration) bool {
		*calls = append(*calls, "wait")
		return false
	}
	res := h.run(t, nil, "update", "install", "--after-pid", "4242", "--handoff-id", string(cliHandoffID), "--reopen", `C:\ModAVD\ModAVD.exe`, "--json")
	if res.code != errs.ExitCode(errs.New(errs.Busy, "")) {
		t.Fatalf("exit %d: %s", res.code, res.stdout)
	}
	if !slices.Equal(*calls, []string{"wait", `reopen C:\ModAVD\ModAVD.exe --update-handoff ` + string(cliHandoffID)}) {
		t.Fatalf("calls %v", *calls)
	}
	got := update.TakeHandoff(r, cliHandoffID, time.Now())
	if got == nil || got.OK || got.Error == nil || got.Error.Code != errs.Busy || !strings.Contains(got.Message, "4242") {
		t.Fatalf("handoff %+v", got)
	}
}

func TestUpdateHandoffInstallFailsStillReopens(t *testing.T) {
	h, r, calls := handoffHarness(t)
	h.updateInstall = func(ctx context.Context, u *update.Updater) (*update.Status, error) {
		*calls = append(*calls, "install")
		return &update.Status{CurrentVersion: "v0.39.0", Notices: []string{}},
			errs.New(errs.Busy, "0.40.0 已下载并核对好，但现在不能换上").WithAdvice("关掉实例再装")
	}
	res := h.run(t, nil, "update", "install", "--after-pid", "7", "--handoff-id", string(cliHandoffID), "--reopen", `C:\ModAVD\ModAVD.exe`, "--json")
	if res.code != 5 {
		t.Fatalf("exit %d", res.code)
	}
	if len(*calls) != 3 || (*calls)[2] != `reopen C:\ModAVD\ModAVD.exe --update-handoff `+string(cliHandoffID) {
		t.Fatalf("calls %v", *calls)
	}
	got := update.TakeHandoff(r, cliHandoffID, time.Now())
	if got == nil || got.OK || got.Updated || got.Version != "v0.39.0" || got.Error.Advice != "关掉实例再装" ||
		got.Message != "0.40.0 已下载并核对好，但现在不能换上" {
		t.Fatalf("handoff %+v", got)
	}
}

func TestUpdateHandoffErrorWithoutStatusKeepsFailure(t *testing.T) {
	t.Setenv("LOCALAPPDATA", t.TempDir())
	h, r, _ := handoffHarness(t)
	if err := os.WriteFile(filepath.Join(r.Dir, "modavd-manifest.json"), []byte(`{"version":"v0.39.0"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	h.updateInstall = func(context.Context, *update.Updater) (*update.Status, error) {
		return nil, errs.New(errs.Busy, "现在不能换上").WithAdvice("关掉实例再装")
	}
	res := h.run(t, nil, "update", "install", "--after-pid", "7", "--handoff-id", string(cliHandoffID), "--reopen", `C:\ModAVD\ModAVD.exe`, "--json")
	if res.code != 5 {
		t.Fatalf("exit %d", res.code)
	}
	got := update.TakeHandoff(r, cliHandoffID, time.Now())
	if got == nil || got.OK || got.Version != "" {
		t.Fatalf("handoff without install status: %+v", got)
	}
	u := update.New(r, nil, update.Options{})
	st := u.Status()
	if st.CurrentVersion != "v0.39.0" {
		t.Fatalf("installed version %q", st.CurrentVersion)
	}
	if failure := u.LastManagerFailure(st); failure == nil || failure.Message != "现在不能换上" || failure.Advice != "关掉实例再装" {
		t.Fatalf("saved failure: %+v", failure)
	}
}

// Without --reopen nothing is left for a manager and nothing is started; plain install neither waits.
func TestUpdateInstallWithoutReopen(t *testing.T) {
	h, r, calls := handoffHarness(t)
	if res := h.run(t, nil, "update", "install", "--after-pid", "9", "--json"); res.code != 0 {
		t.Fatalf("exit %d", res.code)
	}
	if !slices.Equal(*calls, []string{"wait 9 " + update.AfterPIDWait.String(), "install"}) {
		t.Fatalf("calls %v", *calls)
	}
	*calls = nil
	if res := h.run(t, nil, "update", "install", "--json"); res.code != 0 {
		t.Fatalf("exit %d", res.code)
	}
	if !slices.Equal(*calls, []string{"install"}) {
		t.Fatalf("calls %v", *calls)
	}
	if update.TakeHandoff(r, cliHandoffID, time.Now()) != nil {
		t.Error("a result was left without --reopen")
	}
}

func TestUpdateHandoffGateIsOwnedBeforeWaitAndReleasedBeforeRestart(t *testing.T) {
	h, r, _ := handoffHarness(t)
	h.waitExit = func(context.Context, int, time.Duration) bool {
		if !update.HandoffReady(r, cliHandoffID) {
			t.Fatal("wait began without ownership")
		}
		return true
	}
	h.updateInstall = func(context.Context, *update.Updater) (*update.Status, error) {
		if !update.HandoffReady(r, cliHandoffID) {
			t.Fatal("install lost ownership")
		}
		return &update.Status{Updated: true}, nil
	}
	h.reopen = func(string, []string) error {
		release, updating, err := update.ManagerStart(r)
		if err != nil || updating {
			t.Fatalf("restart gate not released: %v %v", updating, err)
		}
		release()
		if update.TakeHandoff(r, cliHandoffID, time.Now()) == nil {
			t.Fatal("restart did not find its own result")
		}
		return nil
	}
	if res := h.run(t, nil, "update", "install", "--after-pid", "4242", "--reopen", `C:\ModAVD\ModAVD.exe`, "--handoff-id", string(cliHandoffID)); res.code != 0 {
		t.Fatalf("handoff: %+v", res)
	}
}

func TestUpdateHandoffCancellationReleasesGateWithoutInstallingOrReopening(t *testing.T) {
	h, r, calls := handoffHarness(t)
	waiting := make(chan struct{})
	h.waitExit = func(ctx context.Context, _ int, _ time.Duration) bool { close(waiting); <-ctx.Done(); return false }
	done := make(chan result, 1)
	go func() {
		done <- h.run(t, nil, "update", "install", "--after-pid", "4242", "--reopen", `C:\ModAVD\ModAVD.exe`, "--handoff-id", string(cliHandoffID))
	}()
	select {
	case <-waiting:
	case <-time.After(time.Second):
		t.Fatal("no wait")
	}
	if err := update.CancelHandoff(r, cliHandoffID); err != nil {
		t.Fatal(err)
	}
	select {
	case res := <-done:
		if res.code != errs.ExitCode(errs.New(errs.Canceled, "")) {
			t.Fatalf("cancel: %+v", res)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("cancel did not end wait")
	}
	if len(*calls) != 0 || update.TakeHandoff(r, cliHandoffID, time.Now()) != nil {
		t.Fatalf("canceled handoff had side effects: %v", *calls)
	}
	release, updating, err := update.ManagerStart(r)
	if err != nil || updating {
		t.Fatalf("canceled gate remained: %v %v", updating, err)
	}
	release()
}

func TestCompetingHandoffDoesNotInstallRestartOrClearOwner(t *testing.T) {
	h, r, calls := handoffHarness(t)
	other := update.HandoffID(strings.Repeat("b", 32))
	g, err := update.BeginHandoff(r, other)
	if err != nil {
		t.Fatal(err)
	}
	defer g.Close()
	res := h.run(t, nil, "update", "install", "--after-pid", "4242", "--reopen", `C:\ModAVD\ModAVD.exe`, "--handoff-id", string(cliHandoffID))
	if res.code != errs.ExitCode(errs.New(errs.Busy, "")) || len(*calls) != 0 || !update.HandoffReady(r, other) {
		t.Fatalf("competing owner disturbed: %+v %v", res, *calls)
	}
}

// The manager canceled and exited before this command started: its exit must not read as "go ahead".
func TestUpdateHandoffCanceledBeforeStartNeverInstalls(t *testing.T) {
	h, r, calls := handoffHarness(t)
	if err := update.CancelHandoff(r, cliHandoffID); err != nil {
		t.Fatal(err)
	}
	res := h.run(t, nil, "update", "install", "--after-pid", "4242", "--reopen", `C:\ModAVD\ModAVD.exe`, "--handoff-id", string(cliHandoffID))
	if res.code != errs.ExitCode(errs.New(errs.Canceled, "")) {
		t.Fatalf("cancel: %+v", res)
	}
	for _, c := range *calls {
		if c == "install" || strings.HasPrefix(c, "reopen") {
			t.Fatalf("canceled hand-off had side effects: %v", *calls)
		}
	}
	if update.TakeHandoff(r, cliHandoffID, time.Now()) != nil {
		t.Fatal("canceled hand-off left a result")
	}
}
