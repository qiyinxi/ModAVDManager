//go:build windows

package update

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"modavd/internal/errs"
	"modavd/internal/win"
)

// A copy of this test binary as <root>\tools\modavd.exe, started as `modavd.exe mcp --root <root>`: the command line
// of a real MCP server, which the go test flags cannot follow (they would end at "mcp" and run every test). So the
// fixture runs from init, before the testing package parses anything. "serve" waits for the update's request the way
// `modavd mcp` does (WatchMCPExit) and exits 0 when it comes; "ignore" never looks.
const mcpFixtureEnv, mcpFixtureReadyEnv = "MODAVD_UPDATE_TEST_MCP", "MODAVD_UPDATE_TEST_MCP_READY"

func init() {
	mode := os.Getenv(mcpFixtureEnv)
	if mode == "" {
		return
	}
	var exit <-chan struct{}
	if mode == "serve" {
		exe, _ := os.Executable()
		if exit = WatchMCPExit(context.Background(), exe); exit == nil {
			os.Exit(3)
		}
	}
	if err := os.WriteFile(os.Getenv(mcpFixtureReadyEnv), nil, 0o600); err != nil {
		os.Exit(4)
	}
	select {
	case <-exit:
		os.Exit(0)
	case <-time.After(20 * time.Second):
		os.Exit(5)
	}
}

// mcpChild starts the fixture from this root's tools\modavd.exe.
func mcpChild(t *testing.T, u *Updater, mode string) *exec.Cmd {
	t.Helper()
	cleanupOccupancyRoot(t, u.l.root)
	cli := u.l.at("tools/modavd.exe")
	if !isFile(cli) {
		self, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		if err := copyFile(self, cli); err != nil {
			t.Fatal(err)
		}
	}
	ready := filepath.Join(t.TempDir(), "ready")
	cmd := exec.Command(cli, "mcp", "--root", u.l.root)
	cmd.Env = append(os.Environ(), mcpFixtureEnv+"="+mode, mcpFixtureReadyEnv+"="+ready)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait() })
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := os.Stat(ready); err == nil {
			return cmd
		}
		if time.Now().After(deadline) {
			t.Fatal("MCP fixture did not start")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func exitCodeWithin(t *testing.T, cmd *exec.Cmd, d time.Duration) int {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case <-done:
		return cmd.ProcessState.ExitCode()
	case <-time.After(d):
		t.Fatal("process did not exit")
		return -1
	}
}

// The real scan recognizes the server from its command line, and the server exits by itself once asked.
func TestRealMCPServerExitsWhenAsked(t *testing.T) {
	u, logs := mcpUpdater(t)
	child := mcpChild(t, u, "serve")
	uses, err := ownScan(u)(true)
	if err != nil || len(uses) != 1 || !uses[0].MCP || !uses[0].RootProgram || uses[0].ShutdownHelper ||
		uses[0].PID != uint32(child.Process.Pid) {
		t.Fatalf("server not recognized: %+v %v", uses, err)
	}
	started := time.Now()
	if err := u.stopMCP(uses); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(started); d > 10*time.Second {
		t.Fatalf("stopping took %v", d)
	}
	if code := exitCodeWithin(t, child, 5*time.Second); code != 0 {
		t.Fatalf("server ended with %d, not by its own exit", code)
	}
	if logs.contains("强制结束") || lexists(u.l.mcpExitDir()) {
		t.Fatalf("killed or left requests behind: %v", logs.lines)
	}
}

// A server that does not exit is ended by the scanned PID, after the wait; a PID whose creation time no longer
// matches is left alone.
func TestRealMCPServerKilledAfterWait(t *testing.T) {
	u, logs := mcpUpdater(t)
	child := mcpChild(t, u, "ignore")
	uses, err := ownScan(u)(true)
	if err != nil || len(uses) != 1 || !uses[0].MCP {
		t.Fatalf("server not recognized: %+v %v", uses, err)
	}
	live, ok := win.FindProcess(uint32(child.Process.Pid))
	if !ok || live.Created == 0 {
		t.Fatal("no fixture identity")
	}
	fastClock := func() (func() time.Time, func(time.Duration)) {
		clock := time.Unix(1, 0)
		return func() time.Time { return clock }, func(d time.Duration) { clock = clock.Add(d) }
	}

	reused := live
	reused.Created++
	now, sleep := fastClock()
	if err := u.stopMCPServers([]processUse{{PID: reused.PID, Name: reused.Name, RootProgram: true, MCP: true, proc: reused}}, now, sleep); err != nil {
		t.Fatal(err)
	}
	if !live.Alive() {
		t.Fatal("a reused PID was ended")
	}

	now, sleep = fastClock()
	if err := u.stopMCPServers(uses, now, sleep); err != nil {
		t.Fatal(err)
	}
	if code := exitCodeWithin(t, child, 5*time.Second); code != 1 || !logs.contains("强制结束") {
		t.Fatalf("server not ended by its PID: exit %d, %v", code, logs.lines)
	}
}

// The whole install: the server of this root is stopped instead of refusing the update, and the swap goes on.
func TestInstallStopsMCPServer(t *testing.T) {
	withSettings(t, SourceGitHub, "")
	r := writeRoot(t, 36, nil)
	f := newSources(t, 37, zipOf(t, 37, pkgFiles(37, nil), false))
	u := f.updater(r)
	child := mcpChild(t, u, "serve")
	u.scan = ownScan(u)
	st, err := u.Install(context.Background())
	if err != nil || !st.Updated || read(t, r, "sdk/emulator/emulator.exe") != "emulator mas-37" {
		t.Fatalf("install beside an MCP server: %+v %v", st, err)
	}
	if code := exitCodeWithin(t, child, 5*time.Second); code != 0 {
		t.Fatalf("server ended with %d", code)
	}
	assertStartLocks(t, r, false)
}

// A server started again while the locks were taken is stopped under them.
func TestLockForSwapStopsMCPStartedAgain(t *testing.T) {
	withSettings(t, SourceGitHub, "")
	r := writeRoot(t, 36, nil)
	f := newSources(t, 37, zipOf(t, 37, pkgFiles(37, nil), false))
	u := f.updater(r)
	cleanupOccupancyRoot(t, r.Dir)
	var child *exec.Cmd
	scans := 0
	u.scan = func(programs bool) ([]processUse, error) {
		scans++
		if scans == 2 {
			// the final scan, under the locks
			assertStartLocks(t, r, true)
			child = mcpChild(t, u, "serve")
		}
		return ownScan(u)(programs)
	}
	unlock, err := u.lockForSwap("装")
	if err != nil {
		t.Fatalf("lockForSwap: %v", err)
	}
	unlock()
	if scans != 3 || child == nil {
		t.Fatalf("scans = %d", scans)
	}
	if code := exitCodeWithin(t, child, 5*time.Second); code != 0 {
		t.Fatalf("server ended with %d", code)
	}
}

// Another modavd command line of the root still refuses the update, with the message that no longer asks for MCP
// clients to be closed.
func TestInstallStillRefusesOtherCLI(t *testing.T) {
	withSettings(t, SourceGitHub, "")
	r := writeRoot(t, 36, nil)
	cleanupOccupancyRoot(t, r.Dir)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cli := filepath.Join(r.Dir, "tools/modavd.exe")
	if err := copyFile(self, cli); err != nil {
		t.Fatal(err)
	}
	child := occupancyChild(t, cli)
	f := newSources(t, 37, zipOf(t, 37, pkgFiles(37, nil), false))
	u := f.updater(r)
	u.scan = ownScan(u)
	st, err := u.Install(context.Background())
	if errs.CodeOf(err) != errs.Busy || st.Updated || st.Phase != phaseStaged {
		t.Fatalf("install beside another CLI: %+v %v", st, err)
	}
	if p, ok := win.FindProcess(uint32(child.Process.Pid)); !ok || !p.Alive() {
		t.Fatal("the other CLI was ended")
	}
}
