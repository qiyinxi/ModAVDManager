package report

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"modavd/internal/root"
)

// ModAVD/ModAVD#89: Arknights now and then fails to reload its resources right after START on the title screen
// ("[ResourceManager] Init failed", DoReloadAllMainAssets in the stack), decides its local files are invalid and
// downloads the whole 14 GB again on the next start. It is rare on our machines and frequent on some users', so the
// problem package itself classifies each start of the game from the logcats it carries, lists what the guest's
// resource watch (modavd-reswatch) wrote at the moment of the failure, and carries the guest kernel logs modavd saved
// before each shutdown. collect-info.ps1 never had any of it (goOnlySections, goOnlyLine in the parity tests).

const sectionArknights = "明日方舟启动记录（按 logcat 归类）"

// stagedLogcat is a logcat emulatorLogs copied into the package; truncated: the file was longer than the copy when the
// copy ended (a running instance's logcat goes on being written), so what follows the copy's end is missing.
type stagedLogcat struct {
	instance, stamp, path string
	truncated             bool
}

var (
	// arkLogLine is logcat's threadtime format: date, time, pid, tid, level, tag, message.
	arkLogLine = regexp.MustCompile(`^(\d\d-\d\d) (\d\d:\d\d:\d\d\.\d{3})\s+(\d+)\s+(\d+) (\w) ([^:]*?)\s*: (.*)$`)
	// arkProcStart is the start of a main process of the game, the official server's or the bilibili one's (not
	// :GP7Service and the like: the package is followed by the comma).
	arkProcStart = regexp.MustCompile(`am_proc_start: \[0,(\d+),\d+,(com\.hypergryph\.arknights(?:\.bilibili)?),`)
	arkForcedBy  = regexp.MustCompile(`from pid (\d+)`)
	// The resource watch's block of an Init failed, "<package> Init failed scene begin …" to "<package> Init failed
	// scene end (took N ms)", matched loosely on the words. The end needs the Init failed as the begin does: the body
	// has free text (file names, the tail of the kernel log) where a lone "end" is no end of the block.
	arkWatchBegin = regexp.MustCompile(`(?i)\bbegin\b`)
	arkWatchEnd   = regexp.MustCompile(`(?i)\bInit failed\b.*\bend\b`)
)

const (
	arkWatchTag = "modavd-reswatch"
	// arkStackLines: the lines after an Init failed searched for the stack that says which kind it is.
	arkStackLines = 80
	// arkLongDownloadMs: a download service this long means the game was fetching more than a patch.
	arkLongDownloadMs = 60000
	// arkWatchBlocks / arkWatchBlockLines: the resource watch's blocks listed per instance (the newest) and the
	// lines listed of each.
	arkWatchBlocks     = 3
	arkWatchBlockLines = 40
	// arkMaxLine: a longer logcat line is cut (they are not meant to be that long; this bounds the memory).
	arkMaxLine = 64 << 10
	// arkShownLine: a resource watch line longer than this is cut in summary.txt.
	arkShownLine = 1000
	// arkShownItems: the Init faileds / download segments listed in one process's line.
	arkShownItems = 5
	// arkShownProcs: the processes listed per instance, the newest (the others are only counted).
	arkShownProcs = 30
	// arkCutWindow: a process whose last line is this close to the end of a cut copy was still running when the copy
	// ended. One quiet for longer had most likely exited (its death is not in the log the game's processes are read
	// from), so the copy's end says nothing about it.
	arkCutWindow = 2 * time.Minute
	// arkCtxLines: the lines read between two looks at the context (a running instance's logcat can be 100 MB).
	arkCtxLines = 1 << 16
)

// arkStampLayout is the time of a threadtime line (no year: only differences within a log are taken).
const arkStampLayout = "01-02 15:04:05.000"

type arkInitFailed struct{ time, kind string }

type arkDownload struct {
	start string
	ms    int64 // -1: the stop's duration was unreadable
	open  bool  // still running when the process ended
	eof   bool  // … at the end of the log
}

// arkProc is one main process of the game, from its am_proc_start to the next one of the same package or the end of
// the file.
type arkProc struct {
	instance, pkg, pid, start string
	initFailed                []arkInitFailed
	downloads                 []arkDownload
	dlStart                   string
	dlOpen                    bool
	forceStop, forcedBy       string
	// stopStep: the last step the process had got to when the system wrote the Force stopping line (1-based into
	// steps(), 0 none). The system writes the line before it deals with the process, so a step can come after it:
	// what came after is not what the request found.
	stopStep int
	// The first time (with its date) of each step the game's own process got to (see steps): login is the SDK's (the official
	// server's "login with custom data" or the bilibili server's U8SDK login), gameLogin the game's own login (its
	// analytics event; only the time is kept, the line has the account in it), home the main screen.
	splash, load, update, login, gameLogin, home string
	last                                         string // the time (with the date) of its last line, or of the system's last about it
	cut                                          bool   // the logcat's copy ends inside this process
}

// arkStep is one step of a start of the game, in the order they come.
type arkStep struct{ name, time string }

// steps are the process's steps, in order (the time is empty for one it did not get to).
func (p *arkProc) steps() []arkStep {
	return []arkStep{
		{"Splash", p.splash}, {"开始加载", p.load}, {"检查更新返回", p.update},
		{"SDK 登录", p.login}, {"游戏登录", p.gameLogin}, {"主页", p.home},
	}
}

// progress is the last step the process got to (name empty: none).
func (p *arkProc) progress() (name, at string) {
	for _, s := range p.steps() {
		if s.time != "" {
			name, at = s.name, s.time
		}
	}
	return name, at
}

// reachedGameLogin: the game's own login or the main screen was reached (the latter implies the former, but the line
// may be gone from a log whose buffer rolled over).
func (p *arkProc) reachedGameLogin() bool { return p.gameLogin != "" || p.home != "" }

// stopAtGameLogin: the process had got to the game's own login (or the main screen) when the stop was requested.
func (p *arkProc) stopAtGameLogin() bool { return p.stopStep > arkGameLoginStep }

// arkGameLoginStep is the index of the game's login in steps().
const arkGameLoginStep = 4

// mergeInitFailed is the Init faileds of both copies, once each (by time); one both have is kept with its kind when
// one copy classified it and the other did not.
func mergeInitFailed(a, b []arkInitFailed) []arkInitFailed {
	out := append([]arkInitFailed(nil), a...)
	for _, f := range b {
		seen := false
		for i := range out {
			if out[i].time == f.time {
				seen = true
				if out[i].kind == "类型不明" {
					out[i].kind = f.kind
				}
			}
		}
		if !seen {
			out = append(out, f)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].time < out[j].time })
	return out
}

// info is how much a download record says: its stop and length (2), a stop with no length (1), or none (0).
func (d arkDownload) info() int {
	switch {
	case d.open:
		return 0
	case d.ms < 0:
		return 1
	}
	return 2
}

// mergeDownloads is the downloads of both copies, once each (by the start; one with no known start by its length);
// of one both have, the record that says more (the later copy when they say as much).
func mergeDownloads(a, b []arkDownload) []arkDownload {
	key := func(d arkDownload) string {
		if d.start == "" {
			return "?" + strconv.FormatInt(d.ms, 10)
		}
		return d.start
	}
	out := append([]arkDownload(nil), a...)
	for _, d := range b {
		seen := false
		for i := range out {
			if key(out[i]) == key(d) {
				seen = true
				if d.info() >= out[i].info() {
					out[i] = d
				}
			}
		}
		if !seen {
			out = append(out, d)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].start < out[j].start })
	return out
}

// merge is one process read from two files: when the capture restarts within one boot, the new logcat replays the
// guest's ring buffer, so a process can be in both, each with a part of it (the main buffer rolled over at the start
// of the later one, or the earlier one ended before the process did). Each step is the earlier time of the two, the
// forced stop is the one a copy has (with the steps it had got to), the Init faileds and downloads are the ones of both
// (mergeInitFailed, mergeDownloads), and the end of the log is the later copy's.
func (p *arkProc) merge(nw *arkProc) *arkProc {
	m := *nw
	m.initFailed = mergeInitFailed(p.initFailed, nw.initFailed)
	m.downloads = mergeDownloads(p.downloads, nw.downloads)
	first := func(a, b string) string {
		if a == "" || b != "" && b < a {
			return b
		}
		return a
	}
	m.splash, m.load, m.update = first(p.splash, nw.splash), first(p.load, nw.load), first(p.update, nw.update)
	m.login, m.gameLogin, m.home = first(p.login, nw.login), first(p.gameLogin, nw.gameLogin), first(p.home, nw.home)
	switch {
	case p.forceStop != "" && nw.forceStop != "":
		switch {
		case p.forceStop == nw.forceStop:
			// the same request in both; a copy that lost the early steps saw fewer of them: the later of the two
			m.forcedBy, m.stopStep = p.forcedBy, max(p.stopStep, nw.stopStep)
			if m.forcedBy == "" {
				m.forcedBy = nw.forcedBy
			}
		case p.forceStop < nw.forceStop:
			// two requests (the later copy's buffer no longer has the first): the first, with its own sender and steps
			m.forceStop, m.forcedBy, m.stopStep = p.forceStop, p.forcedBy, p.stopStep
		}
	case p.forceStop != "":
		m.forceStop, m.forcedBy, m.stopStep = p.forceStop, p.forcedBy, p.stopStep
	}
	if m.forceStop != "" {
		// the copy with the request may have seen none of the steps before it: the merged steps say, by time. Only a
		// step strictly earlier counts: within one millisecond the order of the lines is lost (a copy that has both
		// lines took its snapshot by it).
		for i, st := range m.steps() {
			if st.time != "" && st.time < m.forceStop {
				m.stopStep = max(m.stopStep, i+1)
			}
		}
	}
	if p.last > m.last {
		m.last = p.last
	}
	return &m
}

// arkPending is an Init failed whose stack is still being read.
type arkPending struct {
	p    *arkProc
	i    int // into p.initFailed
	left int
}

func (p *arkProc) longDownload() bool {
	for _, d := range p.downloads {
		if d.open || d.ms >= arkLongDownloadMs {
			return true
		}
	}
	return false
}

// verdict: a reload failure (B: after START or after the update check) makes the game download everything again; any
// other Init failed is at start-up and goes away on a restart.
func (p *arkProc) verdict() string {
	var other bool
	for _, f := range p.initFailed {
		if strings.HasPrefix(f.kind, "B") {
			return "重载失败"
		}
		other = true
	}
	switch {
	case other:
		return "启动时初始化失败"
	case p.longDownload():
		return "长下载"
	case p.login != "" || p.reachedGameLogin():
		return "正常"
	}
	return "没到登录"
}

var arkVerdicts = []string{"正常", "重载失败", "启动时初始化失败", "长下载", "没到登录"}

// line is the process's line of summary.txt.
func (p *arkProc) line() string {
	head := p.instance + " " + p.start + " pid " + p.pid
	if strings.HasSuffix(p.pkg, ".bilibili") {
		head += "（bilibili 服）"
	}
	parts := []string{p.verdict()}
	if len(p.initFailed) > 0 {
		var fails []string
		for _, f := range p.initFailed {
			fails = append(fails, arkClock(f.time)+" "+f.kind)
		}
		parts = append(parts, "Init failed "+shownItems(fails))
	}
	if len(p.downloads) > 0 {
		var ds []string
		for _, d := range p.downloads {
			start := orQuestion(arkClock(d.start))
			switch {
			case d.open && d.eof:
				ds = append(ds, start+" 到日志结束没停")
			case d.open:
				ds = append(ds, start+" 到进程结束没停")
			case d.ms < 0:
				ds = append(ds, start+" 时长读不出")
			default:
				ds = append(ds, start+" "+formatN(float64(d.ms)/1000, 1)+" 秒")
			}
		}
		parts = append(parts, "下载 "+shownItems(ds))
	}
	last, lastAt := p.progress()
	if last != "" {
		parts = append(parts, "进度："+last+" "+arkClock(lastAt))
	}
	if p.forceStop != "" {
		var notes []string
		if p.forcedBy != "" {
			notes = append(notes, "pid "+p.forcedBy+" 发起")
		}
		if p.stopStep > 0 {
			notes = append(notes, "此时已到"+p.steps()[p.stopStep-1].name)
		}
		by := ""
		if len(notes) > 0 {
			by = "（" + strings.Join(notes, "，") + "）"
		}
		parts = append(parts, "强停请求 "+arkClock(p.forceStop)+by)
	}
	if p.login != "" {
		parts = append(parts, "登录 "+arkClock(p.login))
	}
	if p.gameLogin != "" {
		parts = append(parts, "游戏登录 "+arkClock(p.gameLogin))
	}
	if p.home != "" {
		parts = append(parts, "主页 "+arkClock(p.home))
	}
	s := head + "：" + strings.Join(parts, "；")
	if p.cut {
		s += "（这份 logcat 拷进问题包时截断在这个进程里，后面的记录没有）"
	}
	return s
}

// arkClock is the time of day of a stamp ("MM-DD HH:MM:SS.mmm"): the times are kept with their dates (to compare
// them across midnight), the summary shows the clock as the logcat has it.
func arkClock(stamp string) string {
	if len(stamp) > 6 && stamp[5] == ' ' {
		return stamp[6:]
	}
	return stamp
}

func orQuestion(s string) string {
	if s == "" {
		return "?"
	}
	return s
}

// shownItems joins at most arkShownItems of items.
func shownItems(items []string) string {
	if len(items) <= arkShownItems {
		return strings.Join(items, "、")
	}
	return strings.Join(items[:arkShownItems], "、") + fmt.Sprintf(" 等共 %d 处", len(items))
}

// arkWatchBlock is one block of the resource watch: its lines as they are in the logcat.
type arkWatchBlock struct {
	file   string
	line   int    // of the begin line, 1-based
	key    string // the begin line as it is (with its time): the same block replayed into a later file has it too
	lines  []string
	more   int  // lines past arkWatchBlockLines
	closed bool // its end line was seen
}

// better: of two copies of one block, b has more of it.
func (b *arkWatchBlock) better(than *arkWatchBlock) bool {
	if b.closed != than.closed {
		return b.closed
	}
	return len(b.lines)+b.more > len(than.lines)+than.more
}

// arkScan is what one pass over an instance's logcats found.
type arkScan struct {
	procs  []*arkProc
	blocks []*arkWatchBlock // the newest arkWatchBlocks
	// procSeen / blockSeen: what earlier files had (a process by its start and pid, into procs; a block by its key),
	// for the copies a restarted capture replays (score).
	procSeen  map[string]int
	blockSeen map[string]bool
}

// addProcs adds one file's processes; a process an earlier file had is kept once, the two copies merged.
func (s *arkScan) addProcs(procs []*arkProc) {
	if s.procSeen == nil {
		s.procSeen = map[string]int{}
	}
	for _, p := range procs {
		if p.start == "" {
			s.procs = append(s.procs, p)
			continue
		}
		key := p.start + " " + p.pid
		if i, ok := s.procSeen[key]; ok {
			s.procs[i] = s.procs[i].merge(p)
			continue
		}
		s.procSeen[key] = len(s.procs)
		s.procs = append(s.procs, p)
	}
}

// keepBlock keeps b among the newest arkWatchBlocks; a block an earlier file had is kept once, the copy with more of
// it, and not again when it is no longer among the newest.
func (s *arkScan) keepBlock(b *arkWatchBlock) {
	if s.blockSeen == nil {
		s.blockSeen = map[string]bool{}
	}
	if s.blockSeen[b.key] {
		for i, old := range s.blocks {
			if old.key == b.key && b.better(old) {
				s.blocks[i] = b
			}
		}
		return
	}
	s.blockSeen[b.key] = true
	s.blocks = append(s.blocks, b)
	if len(s.blocks) > arkWatchBlocks {
		s.blocks = s.blocks[1:]
	}
}

// arkQuickHead is the time and pid of a threadtime line without the regexp (it runs on every line).
func arkQuickHead(line string) (stamp, pid string, ok bool) {
	if len(line) < 20 || line[2] != '-' || line[5] != ' ' || line[8] != ':' || line[11] != ':' || line[14] != '.' {
		return "", "", false
	}
	i := 18
	for i < len(line) && line[i] == ' ' {
		i++
	}
	j := i
	for j < len(line) && line[j] >= '0' && line[j] <= '9' {
		j++
	}
	if j == i {
		return "", "", false
	}
	return line[:18], line[i:j], true
}

// arkNear: last is within arkCutWindow before end; true when either time is unreadable or last is after end (a year
// turning over): the note is then kept, as before there was this test.
func arkNear(last, end string) bool {
	l, err1 := time.Parse(arkStampLayout, last)
	e, err2 := time.Parse(arkStampLayout, end)
	if err1 != nil || err2 != nil {
		return true
	}
	return e.Sub(l) <= arkCutWindow
}

// arkScanFile reads one staged logcat once, line by line, classifying the game's processes as the classification
// script checked against real problem packages for ModAVD/ModAVD#89 does (but for its guess from the length of the
// Awake frame: normal starts measured within 20 ms of its threshold) and keeping the resource watch's blocks.
func arkScanFile(ctx context.Context, s *arkScan, instance string, lf stagedLogcat) error {
	f, err := root.OpenShared(lf.path)
	if err != nil {
		return err
	}
	defer f.Close()
	r := bufio.NewReaderSize(f, 256<<10)
	open := map[string]*arkProc{} // by package
	var procs []*arkProc          // this file's, in order
	var pending []arkPending
	var block *arkWatchBlock
	name := filepath.Base(lf.path)
	lastStamp := "" // of the file's last threadtime line
	n := 0
	scanLine := func(line string) {
		n++
		if stamp, pid, ok := arkQuickHead(line); ok {
			lastStamp = stamp
			for _, p := range open {
				if p.pid == pid {
					p.last = stamp
				}
			}
		}
		started := ""
		var m []string
		if strings.Contains(line, "am_proc_start") {
			if m = arkProcStart.FindStringSubmatch(line); m != nil {
				started = m[2]
			}
		}
		// the stacks of the Init faileds before this line; a new process of the package ends its window
		if len(pending) > 0 {
			kept := pending[:0]
			for _, pd := range pending {
				if pd.p.pkg == started {
					continue
				}
				if kind, done := arkStackKind(line); done {
					if kind != "" {
						pd.p.initFailed[pd.i].kind = kind
					}
					continue
				}
				if pd.left--; pd.left > 0 {
					kept = append(kept, pd)
				}
			}
			pending = kept
		}
		if started != "" {
			p := &arkProc{instance: instance, pkg: started, pid: m[1]}
			if lm := arkLogLine.FindStringSubmatch(line); lm != nil {
				p.start = lm[1] + " " + lm[2]
				p.last = p.start
			}
			if old := open[started]; old != nil {
				old.finish(false)
			}
			open[started] = p
			procs = append(procs, p)
		}
		if !arkInteresting(line) {
			return
		}
		lm := arkLogLine.FindStringSubmatch(line)
		var stamp, lpid, tag, msg string
		if lm != nil {
			stamp, lpid, tag, msg = lm[1]+" "+lm[2], lm[3], lm[6], lm[7]
		}
		// the resource watch: its own tag, or the tag's name in a line that is not threadtime
		if tag == arkWatchTag || lm == nil && strings.Contains(line, arkWatchTag) {
			text := msg
			if lm == nil {
				text = line
			}
			switch {
			case strings.Contains(text, "Init failed") && arkWatchBegin.MatchString(text):
				if block != nil {
					s.keepBlock(block)
				}
				block = &arkWatchBlock{file: name, line: n, key: line}
				block.add(line)
			case block != nil:
				block.add(line)
				if arkWatchEnd.MatchString(text) {
					block.closed = true
					s.keepBlock(block)
					block = nil
				}
			}
		}
		if lm != nil {
			for _, p := range open {
				p.see(stamp, lpid, tag, msg, &pending)
			}
		}
	}
	var readErr error
	for lines := 0; ; lines++ {
		if lines%arkCtxLines == arkCtxLines-1 {
			if readErr = ctx.Err(); readErr != nil {
				break
			}
		}
		raw, err := readLogLine(r)
		if len(raw) > 0 {
			scanLine(strings.TrimRight(string(raw), "\r\n"))
		}
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			readErr = err
			break
		}
	}
	// what was read is kept on an error too
	if block != nil {
		s.keepBlock(block)
	}
	for _, p := range open {
		p.finish(true)
		// a cut copy ends inside the processes still running then, not inside the ones that had gone quiet
		if lf.truncated && arkNear(p.last, lastStamp) {
			p.cut = true
		}
	}
	s.addProcs(procs)
	return readErr
}

// readLogLine is one line with its newline; a line longer than arkMaxLine is cut there (the rest is skipped).
func readLogLine(r *bufio.Reader) ([]byte, error) {
	var out []byte
	for {
		b, err := r.ReadSlice('\n')
		if len(out) < arkMaxLine {
			out = append(out, b[:min(len(b), arkMaxLine-len(out))]...)
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		if len(out) == 0 && err != nil {
			return nil, err
		}
		return out, err
	}
}

// arkInteresting: the line may matter to a process or to the resource watch (the cheap test before the regexp).
func arkInteresting(line string) bool {
	return strings.Contains(line, "Init failed") || strings.Contains(line, "login with custom data") ||
		strings.Contains(line, "HGDownloadService") || strings.Contains(line, "Force stopping ") ||
		strings.Contains(line, arkWatchTag) ||
		strings.Contains(line, "u8sdk begin to call login") || strings.Contains(line, `"action":"login"`) ||
		strings.Contains(line, "HomeMainState:OnEnter") || strings.Contains(line, "SplashController:Start") ||
		strings.Contains(line, "_LoadInitialAssetsImpl") || strings.Contains(line, "GetLatestGame():Action.execute():result")
}

// arkStackKind reads a line after an Init failed: the kind when it names one, done when the search ends there (a kind,
// or the next Init failed).
func arkStackKind(line string) (kind string, done bool) {
	switch {
	case strings.Contains(line, "DoReloadAllMainAssets"):
		return "B（点开始后的重载）", true
	case strings.Contains(line, "OnCheckPassed"):
		return "B2（检查更新后的重载）", true
	case strings.Contains(line, "SysInit"), strings.Contains(line, "GetAndroidSOCOrModelName"):
		return "A-重试", true
	case strings.Contains(line, "_DoInitInAwake"):
		return "A（Awake）", true
	case strings.Contains(line, "Init failed"):
		return "", true
	}
	return "", false
}

// see applies one threadtime line to the process: the game's own lines by its pid, the system's about its package.
func (p *arkProc) see(stamp, lpid, tag, msg string, pending *[]arkPending) {
	if lpid == p.pid {
		switch {
		case strings.Contains(msg, "[ResourceManager] Init failed"):
			p.initFailed = append(p.initFailed, arkInitFailed{time: stamp, kind: "类型不明"})
			*pending = append(*pending, arkPending{p: p, i: len(p.initFailed) - 1, left: arkStackLines - 1})
		case p.login == "" && (strings.Contains(msg, "login with custom data") ||
			tag == "U8SDK" && strings.Contains(msg, "u8sdk begin to call login")):
			p.login = stamp
		case p.gameLogin == "" && strings.Contains(msg, "setData") && strings.Contains(msg, `"action":"login"`):
			// only the time: the line carries the account
			p.gameLogin = stamp
		case p.home == "" && strings.Contains(msg, "Torappu.UI.Home.HomeMainState:OnEnter()"):
			p.home = stamp
		case p.splash == "" && strings.Contains(msg, "Torappu.SplashController:Start()"):
			p.splash = stamp
		case p.load == "" && strings.Contains(msg, "_LoadInitialAssetsImpl"):
			p.load = stamp
		case p.update == "" && strings.Contains(msg, "GetLatestGame():Action.execute():result"):
			p.update = stamp
		}
	}
	service := p.pkg + "/"
	about := func() { p.last = stamp } // a line of the system's about the process
	switch {
	case tag == "am_foreground_service_start" && strings.Contains(msg, service) && strings.Contains(msg, "HGDownloadService"):
		about()
		if p.dlOpen {
			// a start without its stop: keep the one before, its length unknown
			p.downloads = append(p.downloads, arkDownload{start: p.dlStart, ms: -1})
		}
		p.dlStart, p.dlOpen = stamp, true
	case tag == "am_foreground_service_stop" && strings.Contains(msg, service) && strings.Contains(msg, "HGDownloadService"):
		about()
		// [user,component,...,duration ms (the ninth),...]
		ms := int64(-1)
		if fields := strings.Split(strings.Trim(msg, "[] "), ","); len(fields) > 8 {
			if v, err := strconv.ParseInt(strings.TrimSpace(fields[8]), 10, 64); err == nil {
				ms = v
			}
		}
		start := ""
		if p.dlOpen {
			start = p.dlStart
		}
		p.downloads = append(p.downloads, arkDownload{start: start, ms: ms})
		p.dlStart, p.dlOpen = "", false
	case p.forceStop == "" && strings.HasPrefix(msg, "Force stopping "+p.pkg+" "):
		about()
		p.forceStop = stamp
		for i, st := range p.steps() {
			if st.time != "" {
				p.stopStep = i + 1
			}
		}
		if m := arkForcedBy.FindStringSubmatch(msg); m != nil {
			p.forcedBy = m[1]
		}
	}
}

// finish closes the process (eof: at the end of the log, not at the next start of the package): a download still
// running is one that did not stop.
func (p *arkProc) finish(eof bool) {
	if p.dlOpen {
		p.downloads = append(p.downloads, arkDownload{start: p.dlStart, open: true, eof: eof})
		p.dlStart, p.dlOpen = "", false
	}
}

func (b *arkWatchBlock) add(line string) {
	if len(b.lines) >= arkWatchBlockLines {
		b.more++
		return
	}
	if len(line) > arkShownLine {
		line = strings.ToValidUTF8(line[:arkShownLine], "") + "…"
	}
	b.lines = append(b.lines, strings.ToValidUTF8(line, "�"))
}

// arknightsLaunches is the section: each start of the game in the logcats copied into the package, one line, and a
// count per instance; then the resource watch's blocks.
func (c *collector) arknightsLaunches() error {
	c.section(sectionArknights)
	byInstance := map[string][]stagedLogcat{}
	var names []string
	for _, lf := range c.stagedLogcats {
		key := strings.ToLower(lf.instance)
		if _, ok := byInstance[key]; !ok {
			names = append(names, lf.instance)
		}
		byInstance[key] = append(byInstance[key], lf)
	}
	sortCulture(names)
	type result struct {
		name string
		scan arkScan
	}
	var results []result
	found := false
	for _, n := range names {
		files := byInstance[strings.ToLower(n)]
		// the time in the name is the boot time: by name, ascending, is oldest first
		sort.SliceStable(files, func(i, j int) bool { return cultureCompare(files[i].stamp, files[j].stamp) < 0 })
		r := result{name: n}
		for _, lf := range files {
			if err := c.ctx.Err(); err != nil {
				return err
			}
			if err := arkScanFile(c.ctx, &r.scan, n, lf); err != nil {
				if c.ctx.Err() != nil {
					return c.ctx.Err()
				}
				c.L("  读 " + filepath.Base(lf.path) + " 失败：" + errText(err))
			}
		}
		if len(r.scan.procs) > 0 {
			found = true
		}
		results = append(results, r)
	}
	switch {
	case len(c.stagedLogcats) == 0:
		// nothing was read (no logcat, or the emulator logs' section failed before copying one): not "none in them"
		c.L("没有拷进问题包的 logcat，没法归类")
	case !found:
		c.L("logcat 里没有明日方舟的启动记录")
	default:
		c.L("每个游戏主进程一行（时间是 logcat 原文的客体时间，没有换算；重载失败的下次启动会整包重下，见 ModAVD/ModAVD#89）：")
		for _, r := range results {
			if len(r.scan.procs) == 0 {
				continue
			}
			count := map[string]int{}
			var forced, forcedLogin int
			if skip := len(r.scan.procs) - arkShownProcs; skip > 0 {
				c.L(fmt.Sprintf("  %s：更早的 %d 个进程不逐个列，只算进合计", r.name, skip))
			}
			for i, p := range r.scan.procs {
				if i >= len(r.scan.procs)-arkShownProcs {
					c.L("  " + p.line())
				}
				count[p.verdict()]++
				if p.forceStop != "" {
					forced++
					if p.stopAtGameLogin() {
						forcedLogin++
					}
				}
			}
			var parts []string
			for _, v := range arkVerdicts {
				parts = append(parts, fmt.Sprintf("%s %d", v, count[v]))
			}
			c.L("  " + r.name + " 合计：" + strings.Join(parts, "、"))
			if forced > 0 {
				c.L(fmt.Sprintf("  %s 被请求强停 %d 个，其中请求时已到游戏登录的 %d 个", r.name, forced, forcedLogin))
			}
		}
	}
	header := false
	for _, r := range results {
		for _, b := range r.scan.blocks {
			if !header {
				c.L(fmt.Sprintf("客体资源守护（%s）记下的 Init failed 现场（每个实例最近 %d 块，每块最多 %d 行，原样）：", arkWatchTag, arkWatchBlocks, arkWatchBlockLines))
				header = true
			}
			c.L(fmt.Sprintf("  %s：%s 第 %d 行起", r.name, b.file, b.line))
			for _, l := range b.lines {
				c.L("    " + l)
			}
			if b.more > 0 {
				c.L(fmt.Sprintf("    ……这块后面还有 %d 行没列，见 logs\\%s", b.more, b.file))
			}
			if !b.closed {
				c.L("    ……没有 end 行（日志在这里结束，或下一块开始了）")
			}
		}
	}
	return nil
}

// ---- 关机前存下的客体内核日志 ------------------------------------------------------------------------------------

// kernelLogName is logs\<instance>-<time>-kernel.txt, the guest's kernel log modavd saves before each shutdown
// (ModAVD/ModAVD#89). The -kernel after the time keeps it out of logName, as -clocksource does.
var kernelLogName = regexp.MustCompile(`(?i)^(.+)-[0-9]{8}-[0-9]{6}-kernel\.txt$`)

// kernelLogsKeep: saved kernel logs taken per instance, the newest by the time in the name.
const kernelLogsKeep = 3

// kernelLogMaxBytes: each is at most 4 MiB as written; a larger one is cut to that (a variable for the tests).
var kernelLogMaxBytes int64 = 4 << 20

// kernelLogs copies the newest kernelLogsKeep kernel logs saved before shutdown of each instance into logs\ of the
// package, outside the log cap like the thread dumps, with one line per instance (names: the instances the emulator
// logs were looked for).
func (c *collector) kernelLogs(logDir string, all []fs.FileInfo, names []string) {
	byInstance := map[string][]fs.FileInfo{}
	shown := append([]string(nil), names...)
	for _, f := range all {
		m := kernelLogName.FindStringSubmatch(f.Name())
		if m == nil || !c.opt.includesName(m[1]) || !f.Mode().IsRegular() {
			continue
		}
		key := strings.ToLower(m[1])
		byInstance[key] = append(byInstance[key], f)
		if !containsFold(shown, m[1]) {
			shown = append(shown, m[1])
		}
	}
	sortCulture(shown)
	for _, n := range shown {
		files := byInstance[strings.ToLower(n)]
		if len(files) == 0 {
			c.L(n + "：关机前的内核日志没有")
			continue
		}
		sort.SliceStable(files, func(i, j int) bool { return cultureCompare(files[i].Name(), files[j].Name()) > 0 })
		taken := 0
		for k, f := range files {
			if k == kernelLogsKeep {
				break
			}
			if _, _, err := c.copyBounded(filepath.Join(logDir, f.Name()), filepath.Join(c.stage, root.LogsDir, f.Name()), min(f.Size(), kernelLogMaxBytes)); err != nil {
				c.L("  复制 " + f.Name() + " 失败：" + errText(err))
				continue
			}
			taken++
		}
		c.L(fmt.Sprintf("%s：关机前的内核日志 %d 份（取最新 %d 份）", n, taken, kernelLogsKeep))
	}
}
