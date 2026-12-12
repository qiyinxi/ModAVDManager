package update

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"modavd/internal/errs"
	"modavd/internal/logx"
)

func TestMCPServerRecognition(t *testing.T) {
	u := &Updater{l: layout{root: t.TempDir()}}
	other := t.TempDir()
	cli := u.l.at("tools/modavd.exe")
	cases := []struct {
		name, image string
		args        []string
		want        bool
	}{
		{"mcp", cli, []string{cli, "mcp"}, true},
		{"macOS program name", u.l.at("tools/modavd"), []string{"modavd", "mcp"}, true},
		{"root before the command", cli, []string{cli, "--root", u.l.root, "mcp"}, true},
		{"root after the command", cli, []string{cli, "mcp", "--root", u.l.root}, true},
		{"root with =", cli, []string{cli, "--root=" + u.l.root, "mcp"}, true},
		{"root with a stray quote", cli, []string{cli, "mcp", "--root", u.l.root + `"`}, true},
		{"single dash root", cli, []string{cli, "-root", u.l.root, "mcp"}, true},
		{"global switches", cli, []string{cli, "--json", "mcp", "--quiet=true", "--verbose=false"}, true},
		{"another root's program", filepath.Join(other, "tools", "modavd.exe"), []string{cli, "mcp"}, false},
		{"another root's program serving this root", filepath.Join(other, "tools", "modavd.exe"), []string{cli, "mcp", "--root", u.l.root}, false},
		{"the manager program", u.l.at("ModAVD.exe"), []string{cli, "mcp"}, false},
		{"another root", cli, []string{cli, "mcp", "--root", other}, false},
		{"neighbor root prefix", cli, []string{cli, "mcp", "--root", u.l.root + "-other"}, false},
		{"relative root", cli, []string{cli, "mcp", "--root", "."}, false},
		{"root without value", cli, []string{cli, "mcp", "--root"}, false},
		{"another command", cli, []string{cli, "list"}, false},
		{"no command", cli, []string{cli, "--json"}, false},
		{"no arguments", cli, []string{cli}, false},
		{"unreadable argv", cli, nil, false},
		{"help", cli, []string{cli, "mcp", "--help"}, false},
		{"help first", cli, []string{cli, "-h", "mcp"}, false},
		{"positional argument", cli, []string{cli, "mcp", "extra"}, false},
		{"twice", cli, []string{cli, "mcp", "mcp"}, false},
		{"double dash", cli, []string{cli, "--", "mcp"}, false},
		{"bad switch value", cli, []string{cli, "--json=maybe", "mcp"}, false},
		{"unknown option", cli, []string{cli, "mcp", "--port", "1"}, false},
		{"logcat helper", cli, []string{cli, "__logcat", u.l.root, "0", "123", "456"}, false},
		{"bootwatch helper", cli, []string{cli, "__bootwatch", u.l.root, "0", "123", "456"}, false},
	}
	if runtime.GOOS == "windows" {
		cases = append(cases, struct {
			name, image string
			args        []string
			want        bool
		}{"case insensitive root", strings.ToUpper(cli), []string{cli, "mcp", "--root", strings.ToUpper(u.l.root)}, true})
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := u.mcpServer(c.image, c.args); got != c.want {
				t.Fatalf("mcpServer(%q, %q) = %v, want %v", c.image, c.args, got, c.want)
			}
			if u.shutdownHelper(c.image, c.args) && c.want {
				t.Fatal("an MCP server is also a shutdown helper")
			}
		})
	}
}

// fakeMCP is an MCP server process. exits: it ends by itself once asked (the file holds its creation time).
type fakeMCP struct {
	t        *testing.T
	root     string
	pid      uint32
	started  time.Time
	exits    bool
	image    string
	imageErr error
	killErr  error

	mu     sync.Mutex
	killed bool
	waited time.Duration
}

func (f *fakeMCP) asked() bool {
	b, err := os.ReadFile(mcpExitPath(f.root, f.pid))
	return err == nil && string(b) == startStamp(f.started)
}

func (f *fakeMCP) Alive() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return !f.killed && !(f.exits && f.asked())
}

func (f *fakeMCP) Wait(d time.Duration) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.waited = d
	return f.killed
}

func (f *fakeMCP) Kill() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.killErr != nil {
		return f.killErr
	}
	f.killed = true
	return nil
}

func (f *fakeMCP) ImagePath() (string, error) { return f.image, f.imageErr }
func (f *fakeMCP) StartedAt() time.Time       { return f.started }

func (f *fakeMCP) use() processUse {
	return processUse{PID: f.pid, Name: "modavd.exe", RootProgram: true, MCP: true, proc: f}
}

type logLines struct {
	mu    sync.Mutex
	lines []string
}

func (l *logLines) sink(_ logx.Level, msg string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lines = append(l.lines, msg)
}

func (l *logLines) contains(s string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, line := range l.lines {
		if strings.Contains(line, s) {
			return true
		}
	}
	return false
}

func mcpUpdater(t *testing.T) (*Updater, *logLines) {
	logs := &logLines{}
	u := &Updater{l: layout{root: t.TempDir()}, Log: logx.New(logs.sink)}
	return u, logs
}

// noMCPStop is waitUntilUnused's stopMCP where no MCP server is expected.
func noMCPStop(t *testing.T) func([]processUse) error {
	return func(servers []processUse) error {
		t.Fatalf("stopped %+v as MCP servers", servers)
		return nil
	}
}

func TestStopMCPServers(t *testing.T) {
	for _, c := range []struct {
		name      string
		exits     bool
		image     string // "" = this root's CLI
		imageErr  error
		killErr   error
		wantKill  bool
		wantWait  time.Duration
		wantCode  string
		wantSleep bool
	}{
		{name: "exits when asked", exits: true},
		{name: "ended after the wait", wantKill: true, wantWait: mcpStopWait, wantSleep: true},
		{name: "PID now names another process", imageErr: errors.New("gone"), wantWait: mcpStopWait, wantSleep: true},
		{name: "PID now runs another program", image: "other.exe", wantWait: mcpStopWait, wantSleep: true},
		{name: "kill fails", killErr: errors.New("denied"), wantWait: mcpStopWait, wantSleep: true, wantCode: errs.Busy},
	} {
		t.Run(c.name, func(t *testing.T) {
			u, logs := mcpUpdater(t)
			image := c.image
			if image == "" {
				image = u.l.at("tools/modavd.exe")
			}
			f := &fakeMCP{t: t, root: u.l.root, pid: 4242, started: time.Unix(1700000000, 123456789), exits: c.exits,
				image: image, imageErr: c.imageErr, killErr: c.killErr}
			start := time.Unix(1, 0)
			clock := start
			slept := false
			err := u.stopMCPServers([]processUse{f.use()}, func() time.Time { return clock }, func(d time.Duration) {
				if d <= 0 || d > 250*time.Millisecond {
					t.Fatalf("invalid sleep %v", d)
				}
				if !f.asked() {
					t.Fatal("waiting before the server was asked to exit")
				}
				slept = true
				clock = clock.Add(d)
			})
			if errs.CodeOf(err) != c.wantCode || f.killed != c.wantKill || clock.Sub(start) != c.wantWait || slept != c.wantSleep {
				t.Fatalf("err=%v killed=%v waited=%v slept=%v", err, f.killed, clock.Sub(start), slept)
			}
			if c.wantKill && (f.waited != mcpKillWait || !logs.contains("秒内没有退出，强制结束它")) {
				t.Fatalf("kill not waited for or not logged: %v %v", f.waited, logs.lines)
			}
			if !logs.contains("关掉这个根目录开着的 MCP 服务（pid 4242）") {
				t.Fatalf("stop not logged: %v", logs.lines)
			}
			if lexists(u.l.mcpExitDir()) {
				t.Fatal("exit requests left behind")
			}
		})
	}
}

func TestWaitUntilUnusedStopsMCP(t *testing.T) {
	mcp := processUse{PID: 101, Name: "modavd.exe", RootProgram: true, MCP: true}
	again := processUse{PID: 102, Name: "modavd.exe", RootProgram: true, MCP: true}
	helper := processUse{PID: 111, Name: "emulator.exe", ShutdownHelper: true}
	qemu := processUse{PID: 333, Name: "qemu-system-x86_64.exe"}
	other := processUse{PID: 555, Name: "modavd.exe", RootProgram: true}
	failed := errs.New(errs.Busy, "stop failed")
	for _, c := range []struct {
		name      string
		states    [][]processUse
		stopErr   error
		wantStops int
		wantCode  string
		wantPID   string
	}{
		{name: "stopped", states: [][]processUse{{mcp}, nil}, wantStops: 1},
		{name: "beside a helper", states: [][]processUse{{mcp, helper}, {helper}, nil}, wantStops: 1},
		{name: "not stopped beside an instance", states: [][]processUse{{mcp, qemu}}, wantCode: errs.Busy, wantPID: "333"},
		{name: "not stopped beside another program", states: [][]processUse{{other, mcp}}, wantCode: errs.Busy, wantPID: "555"},
		{name: "started again blocks", states: [][]processUse{{mcp}, {again}}, wantStops: 1, wantCode: errs.Busy, wantPID: "102"},
		{name: "stop fails", states: [][]processUse{{mcp}}, stopErr: failed, wantStops: 1, wantCode: errs.Busy},
	} {
		t.Run(c.name, func(t *testing.T) {
			scans, stops := 0, 0
			clock := time.Unix(1, 0)
			err := waitUntilUnused("装", func(bool) ([]processUse, error) {
				scans++
				return c.states[min(scans-1, len(c.states)-1)], nil
			}, func(servers []processUse) error {
				stops++
				if len(servers) != 1 || servers[0].PID != 101 {
					t.Fatalf("stopped %+v", servers)
				}
				return c.stopErr
			}, func() time.Time { return clock }, func(d time.Duration) { clock = clock.Add(d) })
			if errs.CodeOf(err) != c.wantCode || stops != c.wantStops {
				t.Fatalf("err=%v stops=%d", err, stops)
			}
			if c.stopErr != nil && err != c.stopErr {
				t.Fatalf("stop error not returned: %v", err)
			}
			if c.wantPID != "" && !strings.Contains(err.Error(), "pid "+c.wantPID) {
				t.Fatalf("remaining occupant missing from %v", err)
			}
		})
	}
}

func TestScanRetriesSkipMCPServers(t *testing.T) {
	mcp := processUse{PID: 101, Name: "modavd.exe", RootProgram: true, MCP: true}
	scans := 0
	uses, err := scanWithProgramRetries(true, func(bool) ([]processUse, error) {
		scans++
		return []processUse{mcp}, nil
	}, func(time.Duration) { t.Fatal("waited for an MCP server to exit by itself") })
	if err != nil || scans != 1 || len(uses) != 1 {
		t.Fatalf("scans=%d uses=%+v err=%v", scans, uses, err)
	}
}

func TestProgramsInUseLeavesOutMCPServers(t *testing.T) {
	mcp := processUse{PID: 101, Name: "modavd.exe", RootProgram: true, MCP: true}
	other := processUse{PID: 555, Name: "modavd.exe", RootProgram: true}
	helper := processUse{PID: 111, Name: "modavd.exe", RootProgram: true, ShutdownHelper: true}
	for _, c := range []struct {
		name string
		uses []processUse
		want string
	}{
		{"only an MCP server", []processUse{mcp, helper}, ""},
		{"another program too", []processUse{mcp, other}, "modavd.exe（pid 555）"},
	} {
		t.Run(c.name, func(t *testing.T) {
			u := &Updater{l: layout{root: t.TempDir()}}
			u.scan = func(bool) ([]processUse, error) { return c.uses, nil }
			got, err := u.ProgramsInUse()
			if err != nil || strings.Join(got, "、") != c.want {
				t.Fatalf("ProgramsInUse = %q, %v; want %q", got, err, c.want)
			}
		})
	}
}

func TestProcessesBlockedNoLongerAsksForMCPClients(t *testing.T) {
	err := processesBlocked("装", []processUse{{PID: 555, Name: "modavd.exe"}})
	if errs.CodeOf(err) != errs.Busy || strings.Contains(err.Error(), "MCP") || !strings.Contains(err.Error(), "modavd.exe（pid 555）") {
		t.Fatalf("message: %v", err)
	}
}

func TestWatchMCPExit(t *testing.T) {
	dir := t.TempDir()
	started := time.Unix(1700000000, 5)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ch := watchMCPExit(ctx, dir, 77, started, 5*time.Millisecond)
	closed := func(wait time.Duration) bool {
		select {
		case <-ch:
			return true
		case <-time.After(wait):
			return false
		}
	}
	if closed(50 * time.Millisecond) {
		t.Fatal("closed without a request")
	}
	if err := os.MkdirAll(filepath.Join(dir, updateDirName, mcpExitDirName), 0o755); err != nil {
		t.Fatal(err)
	}
	// Another process's request, and a leftover one for an earlier process with this PID.
	if err := os.WriteFile(mcpExitPath(dir, 78), []byte(startStamp(started)), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(mcpExitPath(dir, 77), []byte(startStamp(started.Add(-time.Second))), 0o644); err != nil {
		t.Fatal(err)
	}
	if closed(50 * time.Millisecond) {
		t.Fatal("closed by another process's request")
	}
	if err := os.WriteFile(mcpExitPath(dir, 77), []byte(startStamp(started)), 0o644); err != nil {
		t.Fatal(err)
	}
	if !closed(5 * time.Second) {
		t.Fatal("the request was not seen")
	}
}

func TestWatchMCPExitOutsideRoot(t *testing.T) {
	if ch := WatchMCPExit(context.Background(), filepath.Join(t.TempDir(), "bin", "modavd.exe")); ch != nil {
		t.Fatal("a program outside a tools directory watches for requests")
	}
}
