package emu

// What a normal stop records before it shuts the guest down (ModAVD/ModAVD#89). Arknights now and then fails to reload
// its assets after START ("[ResourceManager] Init failed"), judges its local resources invalid and downloads all
// 14 GB again on the next start. Why is not known: the guest storage may have handed it wrong data, the game may have
// broken its own index, or a download may have been cut off by a shutdown. End users do not look into the guest, so a
// stop leaves two pieces of evidence on the host, while the game is still in front and its download service still
// runs (before sendHome):
//
//   - whether Arknights (both packages) or Endfield, which uses the same downloader, has its HGDownloadService
//     running: an info line with what its record says (started or only bound, since when, its process, ...) and a
//     warning when it was started and not stopped yet or runs in the foreground, since the shutdown then cuts that
//     download off (a service that is only bound or left over need not be downloading; see logHGDownloads);
//   - the guest kernel log, saved to <root>\logs\mas_<i>-<YYYYMMDD-HHMMSS>-kernel.txt (at most shutdownKernelLogMax
//     bytes, the newest kept; the newest shutdownKernelLogKeep per instance), so storage errors of the session that
//     ends here survive the reboot that clears the guest's buffer. The problem report takes these files along; the name
//     deliberately does not match report.logName (the stamp is followed by -kernel), like -clocksource.txt.
//
// Both are best effort: each command has its own timeout, every problem is a log line, and the stop goes on. Only the
// normal path does this (adb usable, not Force, not a qemu that is still launching): a forced stop must be quick and a
// guest that is not up has nothing to tell.
//
// Time: this step comes right after prepare and counts against the graceful window, which runs until gracefulDeadline
// from the first look. It gets beforeShutdownBudget: at most beforeShutdownMax, and only what keeps Android's window at
// gracefulWindowMin even when the step hangs (runStop then waits for it budget + beforeShutdownGrace) and HOME, the
// wait after it and the sync before the shutdown command all take their full time afterwards. The existing worst case
// (prepare 4 s + HOME 2 + homeWait 2 + sync 2 => 14 s for Android) therefore stays as it was: a prepare that used more
// than 2 s of adbServerStartOnClose leaves this step less than beforeShutdownMin and it is skipped. The fallback after
// gracefulDeadline (fallbackKillTimeout) is not affected at all, since the graceful window still ends at
// gracefulDeadline. With a prepare that takes tens of ms (the usual case) the step may use about 3 s, and both commands
// are usually answered in well under one; Android's window then shrinks by what they really took.

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"modavd/internal/adb"
	"modavd/internal/logx"
	"modavd/internal/root"
)

const (
	// hgDownloadCommand lists the running services of the Hypergryph games: dumpsys activity services takes component
	// specs, and a plain word matches every service whose flattened component name (package/class) contains it, so
	// com.hypergryph.arknights also covers com.hypergryph.arknights.bilibili. One fixed command line, no variables or
	// pipes: the output is read here, on the host. Runs as shell (it holds DUMP), no su.
	hgDownloadCommand = "dumpsys activity services com.hypergryph.arknights com.hypergryph.endfield"
	// hgDownloadService is the downloader's service class (its simple name, matched case-insensitively).
	hgDownloadService = "HGDownloadService"
	// hgDownloadTimeout bounds hgDownloadCommand (answered in tens of ms by a guest that runs normally).
	hgDownloadTimeout = 1500 * time.Millisecond

	// shutdownKernelLogMax bounds a saved kernel log, header included; shutdownKernelLogKeep: saved per instance.
	shutdownKernelLogMax  = 4 << 20
	shutdownKernelLogKeep = 5
	shutdownKernelSuffix  = "-kernel.txt"
	// shutdownKernelMinTime: a kernel log read with less time left than this is not tried.
	shutdownKernelMinTime = 500 * time.Millisecond

	// gracefulWindowMin is what Android gets at least in the worst case of the graceful path (see TestGracefulBudget);
	// beforeShutdownBudget keeps it.
	gracefulWindowMin = 14 * time.Second
	// beforeShutdownMin: with a budget below this the step is skipped.
	beforeShutdownMin = time.Second
)

// beforeShutdownMax caps the step; beforeShutdownGrace is how much longer runStop waits for a step that overran its
// budget (its adb commands have their own timeouts, so this only guards against a hang, and against the decoding and
// the file write after the last command). Variables for tests.
var (
	beforeShutdownMax   = 3 * time.Second
	beforeShutdownGrace = time.Second
)

// beforeShutdownBudget is the step's time when it starts elapsed after the first look: at most beforeShutdownMax, and
// no more than leaves Android gracefulWindowMin when the step hangs (beforeShutdownGrace on top of the budget) and
// HOME, the wait after it and the sync take their full time (see the header comment): 24 - 14 - 1 - 2 - 2 - 2 = 3 s
// minus elapsed. Below beforeShutdownMin (or negative) the step is skipped.
func beforeShutdownBudget(elapsed time.Duration) time.Duration {
	return min(beforeShutdownMax,
		gracefulDeadline-gracefulWindowMin-beforeShutdownGrace-homeTimeout-homeWait-shutdownSyncTimeout-elapsed)
}

// beforeShutdown runs step (stopOps.beforeShutdown) with its budget, elapsed after the first look, and waits for it at
// most budget + beforeShutdownGrace: a step that hangs is left behind and the stop goes on. errs.Canceled when ctx is
// canceled by the end of it (the stop then sends no HOME and no shutdown, like a cancel anywhere else); nil otherwise.
// A nil step (tests that do not care) does nothing.
func beforeShutdown(ctx context.Context, log *logx.Logger, i int, elapsed time.Duration, step func(budget time.Duration)) error {
	if step == nil {
		return nil
	}
	budget := beforeShutdownBudget(elapsed)
	if budget < beforeShutdownMin {
		log.Debugf("ModAVD 实例 %d 关机前前面已经用了 %.1f 秒，不再查下载和存内核日志", i, elapsed.Seconds())
		return nil
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		step(budget)
	}()
	timer := time.NewTimer(budget + beforeShutdownGrace)
	defer timer.Stop()
	select {
	case <-done:
	case <-ctx.Done():
	case <-timer.C:
		log.Debugf("ModAVD 实例 %d 关机前查下载、存内核日志 %.0f 秒内没做完，不等了，照常关机", i, budget.Seconds())
	}
	return stopCanceled(ctx, i)
}

// recordBeforeShutdown is the real step: the download check, then the kernel log with what is left of budget. run is
// a guest shell command line on the instance's private adb. Never fails: every problem is a log line.
func (m *Manager) recordBeforeShutdown(i int, budget time.Duration, run func(command string, timeout time.Duration) adb.Result,
	now func() time.Time) {
	started := time.Now()
	m.logHGDownloads(i, run(hgDownloadCommand, min(hgDownloadTimeout, budget)))
	left := budget - time.Since(started)
	if left < shutdownKernelMinTime {
		m.Log.Debugf("ModAVD 实例 %d 关机前没时间存内核日志了（剩 %.1f 秒）", i, left.Seconds())
		return
	}
	res := run(clocksourceKernelCommand, left)
	path, err := m.saveShutdownKernelLog(i, res, now())
	if err != nil {
		m.Log.Debugf("ModAVD 实例 %d 关机前的客体内核日志没存下: %v", i, err)
		return
	}
	m.Log.Debugf("ModAVD 实例 %d 关机前的客体内核日志已存到 %s", i, path)
}

// hgDownload is one running HGDownloadService (parseHGDownloads).
type hgDownload struct {
	Package        string // the package before "/" in the component
	Component      string // as dumpsys prints it, e.g. com.hypergryph.arknights/com.hg.sdk.HGDownloadService
	Foreground     bool   // isForeground=true in its record
	StartRequested bool   // startRequested=true in its record: started (startService) and not stopped since
	Bindings       int    // its "* IntentBindRecord" entries (intents it is bound with; 0: not bound)
	// Details are the record's lines that tell a service at work from one that is only bound or left over
	// (hgRecordDetailKeys), trimmed and cut short, in dump order.
	Details []string
}

// hgRecordDetailKeys start the lines of a ServiceRecord dump (ServiceRecord.dump, which dumpsys activity services
// prints for every record) that parseHGDownloads keeps in hgDownload.Details: its process, whether it is a
// foreground service, when it was created and last active, and whether it was started (startRequested, lastStartId;
// AOSP prints that line only for a service that was started at some point).
var hgRecordDetailKeys = []string{"app=", "isForeground=", "createTime=", "lastActivity=", "startRequested=",
	"restartCount=", "executeNesting="}

// hgDetailMax bounds one kept line of a record.
const hgDetailMax = 160

// logHGDownloads logs what parseHGDownloads finds in hgDownloadCommand's result. Each HGDownloadService found is an
// info line with what its record says, so a log (or a problem report) tells afterwards whether it was at work or only
// bound; only one that was started and not stopped since, or that runs in the foreground, is also the warning that a
// download is cut off. A service that the game only keeps bound (or that was left running after its download) would
// otherwise make that warning at every stop with the game in front. The dump's format was checked on an Android 14
// guest (hgDumpGuest in the tests); with the game at its main screen and nothing to fetch, HGDownloadService was not
// among its services at all. How the downloader shows while it downloads is still to be seen (ModAVD/ModAVD#89).
func (m *Manager) logHGDownloads(i int, res adb.Result) {
	running, known := parseHGDownloads(res.Out)
	switch {
	case res.Code != 0 || !known:
		m.Log.Debugf("ModAVD 实例 %d 关机前查不了游戏是不是在下载: %s", i,
			orText(tail(strings.Join(strings.Fields(res.Out), " "), 200), fmt.Sprintf("退出码 %d", res.Code)))
	case len(running) == 0:
		m.Log.Debugf("ModAVD 实例 %d 关机时没有游戏在下载（没有 %s 在跑）", i, hgDownloadService)
	default:
		for _, d := range running {
			m.Log.Infof("ModAVD 实例 %d 关机时 %s 在跑：已启动 %v，前台服务 %v，绑定 %d 个；%s", i, d.Component,
				d.StartRequested, d.Foreground, d.Bindings, orText(strings.Join(d.Details, " | "), "记录里没有别的字段"))
			if d.StartRequested || d.Foreground {
				m.Log.Warnf("ModAVD 实例 %d 关机时 %s 正在下载（%s 在跑），这次下载会被打断", i, d.Package, hgDownloadService)
			}
		}
	}
}

// serviceRecordLine is a service in dumpsys activity services: "  * ServiceRecord{1a2b3c u0 pkg/.Class}" (the hash,
// the user, the short component, optionally more words before "}"). ActiveServices.ServiceDumper prints the records
// of the pending, restarting and destroying lists with a word before it ("  * Pending ServiceRecord{...}",
// "  * Restarting ...", "  * Destroy ..."): group 1 is that word, group 2 the component.
var serviceRecordLine = regexp.MustCompile(`^\s*\*\s*(?:(Pending|Restarting|Destroy)\s+)?ServiceRecord\{[0-9a-fA-F]+\s+u\d+\s+([^\s}]+)[^}]*\}`)

// parseHGDownloads reads hgDownloadCommand's output (ActiveServices' dump; the exact text differs between Android
// versions, so this only relies on the section headers, the ServiceRecord lines and a few "key=" lines of a record).
// known: it looks like that dump (its "ACTIVITY MANAGER SERVICES" header, a "... services:" section or "(nothing)");
// an error text is not. running: the HGDownloadService records of the active services. Those of the pending list
// (its process is not up yet, so nothing downloads), the restarting list and the destroying list do not count, by
// their word before ServiceRecord or by their section; one listed twice counts once.
func parseHGDownloads(out string) (running []hgDownload, known bool) {
	section := ""
	current := -1 // index in running of the record whose lines follow, -1 for none of interest
	for _, line := range outputLines(out) {
		trimmed := strings.TrimSpace(line)
		lower := strings.ToLower(trimmed)
		switch {
		case strings.HasPrefix(trimmed, "ACTIVITY MANAGER SERVICES") || trimmed == "(nothing)":
			known, current = true, -1
			continue
		case !strings.HasPrefix(trimmed, "*") && strings.HasSuffix(lower, "services:"):
			// "User 0 active services:", "Pending services:", "Restarting services:", "Destroying services:",
			// "Connection bindings to services:"
			known, section, current = true, lower, -1
			continue
		}
		if mm := serviceRecordLine.FindStringSubmatch(line); mm != nil {
			current = -1
			component := mm[2]
			if mm[1] != "" || !strings.Contains(strings.ToLower(component), strings.ToLower(hgDownloadService)) ||
				strings.Contains(section, "pending") || strings.Contains(section, "restarting") ||
				strings.Contains(section, "destroying") {
				continue
			}
			current = slices.IndexFunc(running, func(d hgDownload) bool { return d.Component == component })
			if current < 0 {
				pkg, _, _ := strings.Cut(component, "/")
				running = append(running, hgDownload{Package: pkg, Component: component})
				current = len(running) - 1
			}
			continue
		}
		if current < 0 {
			continue
		}
		d := &running[current]
		switch {
		case strings.HasPrefix(trimmed, "* IntentBindRecord"):
			d.Bindings++
			continue
		case strings.HasPrefix(trimmed, "* Client"):
			continue // a client under one of the record's bindings (AppBindRecord)
		case strings.HasPrefix(trimmed, "*"):
			current = -1 // another record
			continue
		}
		if strings.Contains(trimmed, "isForeground=true") {
			d.Foreground = true
		}
		if strings.Contains(trimmed, "startRequested=true") {
			d.StartRequested = true
		}
		for _, key := range hgRecordDetailKeys {
			if strings.HasPrefix(trimmed, key) {
				d.Details = append(d.Details, cutRunes(trimmed, hgDetailMax))
				break
			}
		}
	}
	return running, known
}

// cutRunes is s cut to at most n runes, "…" marking a cut.
func cutRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}

// saveShutdownKernelLog writes the kernel log in res (clocksourceKernelCommand's result) to
// <logs>\mas_<i>-<now>-kernel.txt: a comment line, a line on what was cut when it did not fit, an empty line, then the
// log (LF), at most shutdownKernelLogMax bytes in all, the newest part kept. Then keeps the newest
// shutdownKernelLogKeep of instance i.
func (m *Manager) saveShutdownKernelLog(i int, res adb.Result, now time.Time) (string, error) {
	if res.Code != 0 || strings.TrimSpace(res.Out) == "" {
		return "", fmt.Errorf("logcat -b kernel -d: %s", orText(tail(res.Out, 200), fmt.Sprintf("退出码 %d", res.Code)))
	}
	b := shutdownKernelLogContent(i, res.Out, now, shutdownKernelLogMax)
	dir := m.Root.LogsDir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	path := filepath.Join(dir, root.AvdName(i)+"-"+now.Format("20060102-150405")+shutdownKernelSuffix)
	if err := os.WriteFile(path, b, 0o644); err != nil {
		return "", err
	}
	pruneInstanceLogs(dir, i, shutdownKernelSuffix, shutdownKernelLogKeep)
	return path, nil
}

// shutdownKernelLogContent is the file saveShutdownKernelLog writes, at most limit bytes: when the log does not fit,
// its oldest part is cut at a line start (or, in one huge line, at a character start) and a second comment line says
// how many bytes were cut.
func shutdownKernelLogContent(i int, out string, now time.Time, limit int) []byte {
	full := strings.ReplaceAll(out, "\r\n", "\n")
	head := fmt.Sprintf("# 实例 %d 关机前的客体内核日志，读于 %s；来源 adb shell %s\n", i, now.Format(time.RFC3339),
		clocksourceKernelCommand)
	const note = "# 原文 %d 字节，超过上限 %d 字节，截掉了最旧的 %d 字节\n"
	var b strings.Builder
	b.WriteString(head)
	if len(head)+1+len(full) <= limit {
		b.WriteString("\n")
		b.WriteString(full)
		return []byte(b.String())
	}
	// room for the log: the note is sized for len(full) bytes cut, which no real cut exceeds
	room := max(limit-len(head)-len(fmt.Sprintf(note, len(full), limit, len(full)))-1, 0)
	start := len(full) - room
	// at a line start already (the line before ends right before it): that whole line fits and stays
	if start > 0 && full[start-1] != '\n' {
		if nl := strings.IndexByte(full[start:], '\n'); nl >= 0 && start+nl+1 < len(full) {
			start += nl + 1
		} else {
			for start < len(full) && (full[start]&0xC0) == 0x80 {
				start++
			}
		}
	}
	fmt.Fprintf(&b, note, len(full), limit, start)
	b.WriteString("\n")
	b.WriteString(full[start:])
	return []byte(b.String())
}

// pruneInstanceLogs keeps the newest keep files <instance i>-<YYYYMMDD-HHMMSS><suffix> in dir (by the time in the
// name); best effort. pruneClocksourceLogs is the same for -clocksource.txt.
func pruneInstanceLogs(dir string, i int, suffix string, keep int) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	re := regexp.MustCompile(`^` + regexp.QuoteMeta(root.AvdName(i)) + `-[0-9]{8}-[0-9]{6}` + regexp.QuoteMeta(suffix) + `$`)
	var names []string
	for _, e := range entries {
		if e.Type().IsRegular() && re.MatchString(e.Name()) {
			names = append(names, e.Name())
		}
	}
	sort.Sort(sort.Reverse(sort.StringSlice(names)))
	for _, n := range names[min(keep, len(names)):] {
		os.Remove(filepath.Join(dir, n))
	}
}
