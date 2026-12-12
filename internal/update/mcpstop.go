package update

// An update stops this root's MCP servers (`tools\modavd.exe mcp`, started by an AI assistant) instead of refusing
// them (ModAVD/ModAVD#461): the swap replaces the program they run, and their client starts the new one with its next
// call. A server is asked to exit through a file it polls, .update\mcp-exit\<pid>, holding its process creation time
// (a leftover file of an earlier process with the same PID does not match). It then shuts down the way it does at EOF
// (internal/mcp: file-writing calls finish first, within its shutdownWait). One that has not exited by mcpStopWait is
// ended by the PID recorded in the scan, after checking that PID still names the same process running this root's
// program. Other modavd command lines still block the update.

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"modavd/internal/errs"
	"modavd/internal/host"
)

const (
	mcpExitDirName = "mcp-exit"
	// mcpExitPoll is how often a server looks for its request.
	mcpExitPoll = 500 * time.Millisecond
	// mcpStopWait is a little longer than the server's own shutdown (internal/mcp shutdownWait 30 s plus shutdownGrace
	// 2 s) and its polling.
	mcpStopWait = 40 * time.Second
	// mcpKillWait is how long a server that was ended is waited for before the next scan.
	mcpKillWait = 5 * time.Second
)

// mcpProcess is what stopping a server needs of its process (host.Process). Every call checks that the PID still names
// the scanned process (its creation time).
type mcpProcess interface {
	Alive() bool
	Wait(time.Duration) bool
	Kill() error
	ImagePath() (string, error)
	StartedAt() time.Time
}

func (l layout) mcpExitDir() string { return filepath.Join(l.dir(), mcpExitDirName) }

func mcpExitPath(rootDir string, pid uint32) string {
	return filepath.Join(rootDir, updateDirName, mcpExitDirName, strconv.FormatUint(uint64(pid), 10))
}

func startStamp(t time.Time) string { return strconv.FormatInt(t.UnixNano(), 10) }

// rootCLI: path is this root's command-line program (tools\modavd.exe; tools/modavd on macOS).
func (u *Updater) rootCLI(path string) bool {
	p := realOrSame(path)
	for _, rel := range []string{"tools/modavd.exe", "tools/modavd"} {
		if strings.EqualFold(p, realOrSame(u.l.at(rel))) {
			return true
		}
	}
	return false
}

// mcpServer recognizes `modavd mcp` run from this root's tools\modavd.exe: before and after the command name only the
// global options --json / --quiet / --verbose and --root, which must name this root (absolute; without it the server
// still runs this root's program, which the swap replaces). Anything else (another command, --help, positional
// arguments, a relative or different --root, another root's program) is not one.
func (u *Updater) mcpServer(image string, args []string) bool {
	if len(args) < 2 || !u.rootCLI(image) {
		return false
	}
	command := false
	for i := 1; i < len(args); i++ {
		a := args[i]
		if len(a) < 2 || a[0] != '-' || a == "--" {
			if command || a != "mcp" {
				return false
			}
			command = true
			continue
		}
		name, value, has := strings.Cut(strings.TrimPrefix(strings.TrimPrefix(a, "-"), "-"), "=")
		switch name {
		case "root":
			if !has {
				if i++; i >= len(args) {
					return false
				}
				value = args[i]
			}
			// Same trimming as the command line (`--root "D:\ModAVD\"` arrives as `D:\ModAVD"`).
			value = strings.Trim(strings.TrimSpace(value), `"`)
			if !filepath.IsAbs(value) || !strings.EqualFold(realOrSame(value), realOrSame(u.l.root)) {
				return false
			}
		case "json", "quiet", "verbose":
			if has {
				if _, err := strconv.ParseBool(value); err != nil {
					return false
				}
			}
		default:
			return false
		}
	}
	return command
}

// stopMCPServers asks servers (MCP uses of one scan) to exit, waits for them, and ends the ones still running after
// mcpStopWait. The requests are removed again before it returns.
func (u *Updater) stopMCPServers(servers []processUse, now func() time.Time, sleep func(time.Duration)) error {
	var names []string
	for _, p := range servers {
		names = append(names, fmt.Sprintf("pid %d", p.PID))
	}
	u.Log.Infof("关掉这个根目录开着的 MCP 服务（%s），AI 助手下次调用时会用上新版", strings.Join(names, "、"))
	dir := u.l.mcpExitDir()
	defer os.RemoveAll(dir)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return errs.Wrap(errs.Internal, err, "通知 MCP 服务退出失败，什么都没动: "+err.Error())
	}
	for _, p := range servers {
		if err := os.WriteFile(mcpExitPath(u.l.root, p.PID), []byte(startStamp(p.proc.StartedAt())), 0o644); err != nil {
			return errs.Wrap(errs.Internal, err, "通知 MCP 服务退出失败，什么都没动: "+err.Error())
		}
	}
	deadline := now().Add(mcpStopWait)
	left := servers
	for {
		var alive []processUse
		for _, p := range left {
			if p.proc.Alive() {
				alive = append(alive, p)
			}
		}
		left = alive
		if len(left) == 0 {
			return nil
		}
		wait := deadline.Sub(now())
		if wait <= 0 {
			break
		}
		sleep(min(250*time.Millisecond, wait))
	}
	for _, p := range left {
		// The PID is the scan's; ImagePath and Kill fail or do nothing when it now names another process.
		image, err := p.proc.ImagePath()
		if err != nil || !u.rootCLI(image) {
			continue
		}
		u.Log.Warnf("MCP 服务（pid %d）%.0f 秒内没有退出，强制结束它", p.PID, mcpStopWait.Seconds())
		if err := p.proc.Kill(); err != nil {
			return swapBlocked("结束 MCP 服务（pid %d）失败（%v），什么都没动", p.PID, err)
		}
		p.proc.Wait(mcpKillWait)
	}
	return nil
}

func (u *Updater) stopMCP(servers []processUse) error {
	return u.stopMCPServers(servers, time.Now, time.Sleep)
}

// WatchMCPExit is the MCP server's side (`modavd mcp`, exe its program): a channel closed when an update of the root
// whose tools directory holds exe asks this process to exit. nil when exe is not in a root's tools directory or this
// process's creation time is unknown (an update cannot recognize such a server; it keeps refusing to run beside it).
func WatchMCPExit(ctx context.Context, exe string) <-chan struct{} {
	tools := filepath.Dir(realOrSame(exe))
	if !strings.EqualFold(filepath.Base(tools), "tools") {
		return nil
	}
	pid := uint32(os.Getpid())
	self, ok := host.FindProcess(pid)
	if !ok || self.StartedAt().IsZero() {
		return nil
	}
	return watchMCPExit(ctx, filepath.Dir(tools), pid, self.StartedAt(), mcpExitPoll)
}

func watchMCPExit(ctx context.Context, rootDir string, pid uint32, started time.Time, every time.Duration) <-chan struct{} {
	ch := make(chan struct{})
	path, stamp := mcpExitPath(rootDir, pid), startStamp(started)
	go func() {
		t := time.NewTicker(every)
		defer t.Stop()
		for {
			if b, err := os.ReadFile(path); err == nil && strings.TrimSpace(string(b)) == stamp {
				close(ch)
				return
			}
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
		}
	}()
	return ch
}
