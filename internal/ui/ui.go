// Package ui is the server side of the ModAVD desktop manager (ModAVD.exe): a local HTTP server that serves the
// embedded page (web/) and the API described in API.md over emu.Manager, and decides when the manager exits.
//
// One server manages one root. Every request must carry our own Host (127.0.0.1 or localhost with our port), so a
// DNS-rebound name never reaches the API; /api/* also needs the login cookie and, unless GET, our own Origin. Long
// operations (create, start, stop, install, disk-compact) run as jobs and report through the event stream (/api/events). The manager
// boots instances with their window only and has no restart: headless boots, and switching between the two, are not
// its to do (the CLI boots headless; a running instance is never switched).
//
// Lifetime: the server exits once its window is gone (the browser app process it started exited, or no event stream has
// been connected for IdleExit) and the running jobs are done. With the tray icon (Options.Tray, bosskey.go) it stays
// in the tray instead, until 退出 in the icon's menu.
package ui

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"net"
	"net/http"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"modavd/internal/bootscreen"
	"modavd/internal/emu"
	"modavd/internal/errs"
	"modavd/internal/logx"
	"modavd/internal/root"
	"modavd/internal/update"
)

// StartRequest is an instance for Run to start, and the app (package or package/activity) to open on it afterwards.
type StartRequest struct {
	Index  int
	Launch string
}

// StartRefusedError is the error of Run when Options.Start was not accepted: no job was begun.
type StartRefusedError struct {
	Index int
	Err   error
}

func (e *StartRefusedError) Error() string { return e.Err.Error() }
func (e *StartRefusedError) Unwrap() error { return e.Err }

// Options of Run.
type Options struct {
	Root *root.Root
	// Log is the manager's own log (ModAVD.exe writes it to <root>\logs\modavd-ui.log); nil discards.
	Log *logx.Logger
	// Addr to listen on, "127.0.0.1:<port>"; "" = "127.0.0.1:0" (a free port).
	Addr string
	// OpenWindow opens the page after listening: Edge app mode on Windows, the
	// default browser on macOS, or Chrome app mode when ChromeWindow is set.
	OpenWindow bool
	// ChromeWindow uses Chrome's app mode on macOS instead of its default browser.
	ChromeWindow bool
	// Dev also serves web/dev/ (the page's mock backend).
	Dev bool
	// Ready, when set, is called once the server listens with its address ("http://127.0.0.1:<port>/") and the login
	// token; the launcher keeps both in its state file so a second launch can reopen a window.
	Ready func(baseURL, token string)
	// IdleExit: exit after this long without any event stream connected; 0 = 60 s, negative = never.
	IdleExit time.Duration
	// Reopen is how the CLI starts this manager again after 设置 → 更新 swapped the new version in (update_apply.go);
	// nil: the manager cannot update itself (更新 is refused, checking still works).
	Reopen *Reopen
	// HandoffID is set only by the CLI's restart after one update.
	HandoffID update.HandoffID
	// Tray puts the manager's icon in the notification area and registers the instances' boss keys (bosskey.go;
	// Windows only, ignored elsewhere). The manager then stays after its window closed, in the tray, until 退出 in the
	// icon's menu (or the process is told to end).
	Tray bool
	// Start, when set, starts that instance with its window as soon as the server listens, the same job as POST
	// /api/instances/{i}/start (ModAVD.exe --start). A request the manager does not accept (an update is being handed
	// over, the instance is busy ...) ends Run with *StartRefusedError, the manager does not stay up for nothing; one
	// that is accepted is a job whose outcome (the app that could not be opened included) is on its page.
	Start *StartRequest

	// Test hooks.
	newTray        newTrayFunc // the tray of Tray; nil = the real one
	prepareUpdate  func(ctx context.Context, lg *logx.Logger, progress func(update.Progress)) (*update.Status, error)
	cliVersion     func(exe string) (string, error)
	programsInUse  func() ([]string, error)
	spawn          func(exe string, args []string, logPath string) (alive func() bool, err error)
	handoffReady   func(id update.HandoffID) bool
	newBackend     func(log *logx.Logger) backend
	newDiagBackend func(log *logx.Logger) diagBackend
	token          string
	web            fs.FS
	openPath       func(path string) error
	launch         func(url string) (*Window, error)
	removeOld      func(log *logx.Logger) // removeOldEdgeProfiles on AppDataDir
	proxyEvery     time.Duration
}

const (
	cookieBase       = "modavd_ui"
	defaultAddr      = "127.0.0.1:0"
	defaultIdleExit  = 60 * time.Second
	pollInterval     = 3 * time.Second
	pingInterval     = 15 * time.Second
	exitTick         = time.Second
	windowCloseGrace = 5 * time.Second
	// An Edge process that exits this soon after launch handed the window to an Edge already running on the same
	// profile; that window is not ours to wait for, so the event-stream rule decides instead.
	edgeHandoffWindow = 10 * time.Second
	// How long a stop waits for the start job it cancelled to return before stopping anyway.
	startStopWait = 15 * time.Second
	// How long Run waits for jobs after its context ended (the process is going away).
	jobDrainOnCancel = 10 * time.Second
)

// server is one running manager. Fields above mu never change after newServer.
type server struct {
	root       *root.Root
	log        *logx.Logger // the file log
	mgr        backend      // requests outside jobs; its messages also go to the event stream
	poll       backend      // the instance poller: file log only, it runs every few seconds
	newBackend func(log *logx.Logger) backend
	diag       diagBackend                        // requests outside jobs (component status, license, config text)
	newDiag    func(log *logx.Logger) diagBackend // one per diagnostic job, with the job's logger
	token      string
	dev        bool
	files      map[string]*staticFile
	openPath   func(path string) error
	frame      func(rootDir, serial string, format uint32, reuse func(sharedFrame) bool) (sharedFrame, error)
	launch     func(url string) (*Window, error)
	removeOld  func(log *logx.Logger)
	mux        *http.ServeMux

	readDisplayRotation func(context.Context, int, string, func(displayRotation))

	pollEvery, pingEvery, exitEvery, idleExit, closeGrace, stopWait, proxyEvery time.Duration

	// ctx ends with the server (event streams, screenshot captures); jobCtx only when Run's own context ends, since
	// a closed window waits for running jobs.
	ctx       context.Context
	cancel    context.CancelFunc
	jobCtx    context.Context
	jobCancel context.CancelFunc

	port int // set once before serving

	hub   *hub
	jobs  jobTable
	shots shotCache
	check checkCache
	upd   *updatePanel // update.go
	marks *proxyMarks  // proxy.go

	// 设置 → 更新 (update_apply.go): how we come back, the steps, and the exit the hand-off asks for
	reopen        *Reopen
	prepareUpdate func(ctx context.Context, lg *logx.Logger, progress func(update.Progress)) (*update.Status, error)
	cliVersion    func(exe string) (string, error)
	programsInUse func() ([]string, error)
	spawn         func(exe string, args []string, logPath string) (alive func() bool, err error)
	handoffReady  func(id update.HandoffID) bool
	exitReq       chan struct{}
	exitOnce      sync.Once
	// handingOff: the CLI has taken the swap; no job may start any more (startJob), the manager is about to exit
	handingOff atomic.Bool

	// the tray icon and boss keys (bosskey.go); tray and boss are nil without them. Set before serving.
	tray         trayHost
	boss         *bossKeys
	bossKick     chan struct{}
	trayExit     chan struct{} // closed by 退出 in the icon's menu
	trayExitOnce sync.Once
	toggleMu     sync.Mutex // one tray action or exit cleanup at a time
	base         string     // "http://127.0.0.1:<port>/", set once before serving

	trayStopped    bool                                      // protected by toggleMu
	managerWindows func(toggle bool) (found bool, err error) // queries the Edge profile, never a launch PID
	closeWindow    func() error
	windowPID      uint32          // Wails child process, when the current manager window uses it
	windowDone     <-chan struct{} // closed when that child exits
	windowMu       sync.Mutex
	windowClosing  bool // protected by toggleMu: the manager is exiting, no window opens any more
}

func newServer(opt Options) (*server, error) {
	if opt.Root == nil {
		return nil, errs.New(errs.Usage, "没有指定 ModAVD 根目录")
	}
	lg := opt.Log
	if lg == nil {
		lg = logx.Nop()
	}
	newBackend := opt.newBackend
	if newBackend == nil {
		r := opt.Root
		newBackend = func(l *logx.Logger) backend { return managerBackend{emu.New(r, l)} }
	}
	newDiagBackend := opt.newDiagBackend
	if newDiagBackend == nil {
		r := opt.Root
		newDiagBackend = func(l *logx.Logger) diagBackend { return newRealDiagBackend(r, l) }
	}
	token := opt.token
	if token == "" {
		b := make([]byte, 32)
		if _, err := rand.Read(b); err != nil {
			return nil, errs.Wrap(errs.Internal, err, "生成登录令牌失败")
		}
		token = hex.EncodeToString(b)
	}
	web := opt.web
	if web == nil {
		sub, err := fs.Sub(embedded, "web")
		if err != nil {
			return nil, errs.Wrap(errs.Internal, err, "页面文件没有打包进程序")
		}
		web = sub
	}
	files, err := loadStatic(web)
	if err != nil {
		return nil, errs.Wrap(errs.Internal, err, "读不出打包的页面文件")
	}
	// the boot screen's pictures are the Go package's own files, served beside the page's assets (js/bootview.js)
	art, err := loadStatic(bootscreen.ArtFS())
	if err != nil {
		return nil, errs.Wrap(errs.Internal, err, "读不出打包的开机画面美术")
	}
	for name, f := range art {
		files["assets/boot/"+name] = f
	}
	idle := opt.IdleExit
	if idle == 0 {
		idle = defaultIdleExit
	}
	s := &server{
		root:       opt.Root,
		log:        lg,
		poll:       newBackend(lg),
		newBackend: newBackend,
		diag:       newDiagBackend(lg),
		newDiag:    newDiagBackend,
		token:      token,
		dev:        opt.Dev,
		files:      files,
		openPath:   opt.openPath,
		launch:     opt.launch,
		removeOld:  opt.removeOld,
		pollEvery:  pollInterval,
		pingEvery:  pingInterval,
		exitEvery:  exitTick,
		idleExit:   idle,
		closeGrace: windowCloseGrace,
		stopWait:   startStopWait,
		proxyEvery: proxyEvery,
		hub:        newHub(),
		marks:      newProxyMarks(),
		frame:      shmFrame,

		managerWindows:      func(toggle bool) (bool, error) { return changeManagerWindows(opt.Root.Dir, toggle) },
		closeWindow:         func() error { return closeManagerWindows(opt.Root.Dir) },
		readDisplayRotation: watchDisplayRotation,
	}
	if s.openPath == nil {
		s.openPath = shellOpen
	}
	if s.launch == nil {
		s.launch = func(url string) (*Window, error) { return LaunchWindowLogged(opt.Root.Dir, url, lg) }
		if opt.ChromeWindow {
			s.launch = LaunchChromeWindow
		}
	}
	s.managerWindows = func(toggle bool) (bool, error) {
		s.windowMu.Lock()
		pid := s.windowPID
		s.windowMu.Unlock()
		if pid != 0 {
			return changeWailsWindows(pid, toggle)
		}
		return changeManagerWindows(opt.Root.Dir, toggle)
	}
	s.closeWindow = func() error {
		s.windowMu.Lock()
		pid := s.windowPID
		s.windowMu.Unlock()
		if pid != 0 {
			return closeWailsWindows(pid)
		}
		return closeManagerWindows(opt.Root.Dir)
	}
	if s.removeOld == nil {
		s.removeOld = func(l *logx.Logger) { removeOldEdgeProfiles(AppDataDir(), opt.Root.Dir, l) }
	}
	if opt.proxyEvery > 0 {
		s.proxyEvery = opt.proxyEvery
	}
	s.upd = &updatePanel{handoff: update.TakeHandoff(opt.Root, opt.HandoffID, time.Now())}
	if h := s.upd.handoff; h != nil {
		lg.Infof("上次在设置里点的更新：%s", h.Message)
	}
	s.reopen, s.prepareUpdate, s.cliVersion, s.programsInUse, s.spawn =
		opt.Reopen, opt.prepareUpdate, opt.cliVersion, opt.programsInUse, opt.spawn
	if s.programsInUse == nil {
		r := opt.Root
		s.programsInUse = func() ([]string, error) { return update.New(r, nil, update.Options{}).ProgramsInUse() }
	}
	if s.prepareUpdate == nil {
		r := opt.Root
		s.prepareUpdate = func(ctx context.Context, l *logx.Logger, progress func(update.Progress)) (*update.Status, error) {
			return update.New(r, l, update.Options{Progress: progress}).PrepareHandoff(ctx)
		}
	}
	if s.cliVersion == nil {
		s.cliVersion = realCLIVersion
	}
	if s.spawn == nil {
		s.spawn = realSpawn
	}
	s.handoffReady = opt.handoffReady
	if s.handoffReady == nil {
		s.handoffReady = func(id update.HandoffID) bool { return update.HandoffReady(opt.Root, id) }
	}
	s.exitReq = make(chan struct{})
	s.bossKick = make(chan struct{}, 1)
	s.mgr = newBackend(lg.Tee(s.eventLogSink("")))
	s.ctx, s.cancel = context.WithCancel(context.Background())
	s.jobCtx, s.jobCancel = context.WithCancel(context.Background())
	s.routes()
	return s, nil
}

// Run serves until the lifetime rules say to exit (see the package comment) or ctx ends (running jobs are then
// cancelled). The error is for startup only: errs.PortConflict when the address cannot be bound.
func Run(ctx context.Context, opt Options) error {
	s, err := newServer(opt)
	if err != nil {
		return err
	}
	defer s.cancel()
	defer s.jobCancel()

	addr := opt.Addr
	if addr == "" {
		addr = defaultAddr
	}
	host, _, err := net.SplitHostPort(addr)
	if err != nil || host != "127.0.0.1" {
		return errs.Newf(errs.Usage, "管理器只能监听 127.0.0.1（给的是 %s）", addr)
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return listenError(addr, err)
	}
	s.port = ln.Addr().(*net.TCPAddr).Port
	s.base = fmt.Sprintf("http://127.0.0.1:%d/", s.port)
	if opt.Tray {
		newTray := opt.newTray
		if newTray == nil {
			newTray = realNewTray
		}
		s.startTray(newTray)
	}

	srv := &http.Server{
		Handler:           s,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       90 * time.Second,
		ErrorLog:          log.New(logWriter{s.log}, "", 0),
	}
	served := make(chan struct{})
	go func() {
		defer close(served)
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			s.log.Errorf("管理器的 HTTP 服务出错: %v", err)
		}
	}()
	go s.pollLoop()
	go s.proxyLoop()
	cleanUploads(s.log)

	base := s.base
	s.log.Infof("管理器已启动: %s（根目录 %s）", base, s.root.Dir)
	if opt.Ready != nil {
		opt.Ready(base, s.token)
	}
	var startErr error
	if opt.Start != nil {
		var launch *string
		if opt.Start.Launch != "" {
			launch = &opt.Start.Launch
		}
		if _, err := s.startInstanceJob(opt.Start.Index, launch); err != nil {
			s.log.Errorf("按命令行要求开实例 %d，管理器没有受理: %v", opt.Start.Index, err)
			startErr = &StartRefusedError{Index: opt.Start.Index, Err: err}
		}
	}
	var w *Window
	if opt.OpenWindow && startErr == nil {
		if w, err = s.openManagerWindow(base + "?t=" + s.token); err != nil {
			s.log.Errorf("打不开管理器窗口: %v", err)
		} else if w != nil && w.Edge {
			s.log.Infof("已用 %s 应用窗口打开管理器", appBrowserName())
		} else if w != nil && w.Wails {
			s.log.Infof("已用 Wails 原生窗口打开管理器")
		} else {
			if runtime.GOOS == "darwin" {
				s.log.Infof("已用默认浏览器打开管理器")
			} else {
				s.log.Infof("没找到 Edge，已用默认浏览器打开管理器")
			}
		}
		// after the window is up, and never in its way: a failure is only logged
		go s.removeOld(s.log)
	}

	if startErr == nil {
		s.waitForExit(ctx, w)
	}
	s.closeManagerWindowForExit()
	s.stopTray()

	s.log.Infof("管理器退出")
	s.cancel() // ends the event streams, which Shutdown would otherwise wait for
	s.hub.closeAll()
	sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := srv.Shutdown(sctx); err != nil {
		srv.Close()
	}
	<-served
	return startErr
}

func (s *server) openManagerWindow(pageURL string) (*Window, error) {
	w, err := s.launch(pageURL)
	if err != nil {
		return nil, err
	}
	s.rememberWindow(w)
	return w, nil
}

// rememberWindow records the Wails child behind the current manager window. It forgets the child
// once it exits: a PID kept past that could be reused by an unrelated process, whose windows the
// tray and the exit cleanup would then hide or close.
func (s *server) rememberWindow(w *Window) {
	var pid uint32
	var done <-chan struct{}
	if w != nil && w.Wails {
		pid, done = w.PID, w.Done
	}
	s.windowMu.Lock()
	s.windowPID, s.windowDone = pid, done
	s.windowMu.Unlock()
	if pid == 0 || done == nil {
		return
	}
	go func() {
		<-done
		s.windowMu.Lock()
		if s.windowPID == pid {
			s.windowPID, s.windowDone = 0, nil
		}
		s.windowMu.Unlock()
	}()
}

// managerWindowDone is the Done channel of the current Wails child, or nil when the current
// manager window is not a Wails one.
func (s *server) managerWindowDone() <-chan struct{} {
	s.windowMu.Lock()
	defer s.windowMu.Unlock()
	return s.windowDone
}

// closeManagerWindowForExit closes the Wails child behind the current manager window and waits
// for it, even with the tray: the updater's swap scans for this root's programs as soon as this
// process exits. The window may have been reopened from the tray, so this is the server's current
// one, not the launch at startup. Holding toggleMu makes the snapshot wait for a launch still
// confirming its child, and windowClosing keeps the tray and the HTTP entry from starting another.
func (s *server) closeManagerWindowForExit() {
	s.toggleMu.Lock()
	defer s.toggleMu.Unlock()
	s.windowClosing = true
	done := s.managerWindowDone()
	if done == nil {
		return
	}
	if err := s.closeWindow(); err != nil {
		s.log.Warnf("退出前没能关闭 Wails 管理器窗口: %v", err)
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		s.log.Warnf("Wails 管理器窗口没有在五秒内退出")
	}
}

// waitForExit returns when the manager should exit: ctx ended (jobs cancelled, waited for briefly), or the window is
// gone and no job runs. A window counts as gone when the Edge process we started exited (unless it was a hand-off to
// a running Edge) and no event stream is connected for closeGrace, or when no event stream has been connected for
// idleExit. A page that connects again while jobs finish keeps the manager running.
//
// With the tray icon (bosskey.go) a gone window does not end the manager: it stays in the tray until 退出 in the
// icon's menu, which then ends it once no job runs, whether or not a page is still open.
func (s *server) waitForExit(ctx context.Context, w *Window) {
	var edgeDone <-chan struct{}
	if w != nil && (w.Edge || w.Wails) {
		edgeDone = w.Done
	}
	resident := s.tray != nil
	trayExit := s.trayExit // nil without the tray: never ready
	windowClosed, exitAsked := false, false
	waitingLogged := false
	tick := time.NewTicker(s.exitEvery)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			if n := s.jobs.running(); n > 0 {
				s.log.Warnf("管理器被要求退出，取消 %d 个正在跑的任务", n)
				s.jobCancel()
				s.jobs.waitIdle(jobDrainOnCancel)
			}
			return
		case <-s.exitReq:
			// 设置 → 更新 handed the swap to the CLI, which waits for us to exit. No job may start since (handingOff);
			// one that slipped in before is cancelled and waited for, as when we are told to exit.
			if n := s.jobs.running(); n > 0 {
				s.log.Warnf("交给命令行更新后还有 %d 个任务在跑，取消", n)
				s.jobCancel()
				s.jobs.waitIdle(jobDrainOnCancel)
			}
			return
		case <-edgeDone:
			edgeDone = nil
			if w.Edge && time.Since(w.Started) < edgeHandoffWindow {
				if runtime.GOOS == "darwin" {
					s.log.Infof("Chrome 把窗口交给了已在运行的 Chrome；之后按页面连接判断窗口是否关闭")
				} else {
					s.log.Infof("Edge 把窗口交给了已在运行的 Edge；之后按页面连接判断窗口是否关闭")
				}
			} else {
				if resident {
					s.log.Infof("管理器窗口已关闭，管理器留在托盘")
				} else {
					s.log.Infof("管理器窗口已关闭")
				}
				windowClosed = true
			}
		case <-trayExit:
			trayExit = nil // closed: once is enough
			exitAsked = true
		case <-tick.C:
		}
		if !exitAsked {
			if resident {
				continue
			}
			clients, idle := s.hub.idle()
			if clients > 0 {
				waitingLogged = false
				continue
			}
			gone := (windowClosed && idle >= s.closeGrace) || (s.idleExit > 0 && idle >= s.idleExit)
			if !gone {
				continue
			}
		}
		if n := s.jobs.running(); n > 0 {
			if !waitingLogged {
				if exitAsked {
					s.log.Infof("等 %d 个正在跑的任务做完再退出", n)
				} else {
					s.log.Infof("窗口已关闭，等 %d 个正在跑的任务做完再退出", n)
				}
				waitingLogged = true
			}
			continue
		}
		return
	}
}

// listenError turns a bind failure into the message the launcher shows.
func listenError(addr string, err error) error {
	const wsaeacces, wsaeaddrinuse = syscall.Errno(10013), syscall.Errno(10048)
	_, port, _ := net.SplitHostPort(addr)
	if errors.Is(err, wsaeaddrinuse) || errors.Is(err, wsaeacces) || errors.Is(err, syscall.EADDRINUSE) || errors.Is(err, syscall.EACCES) {
		return errs.Wrap(errs.PortConflict, err, "管理器用不了端口 "+port+"（被别的程序占用，或被系统保留）").
			WithAdvice("换一个端口（--port），或者不带 --port 让系统挑一个空闲端口")
	}
	return errs.Wrap(errs.Internal, err, "管理器监听 "+addr+" 失败: "+err.Error())
}

func appBrowserName() string {
	if runtime.GOOS == "darwin" {
		return "Chrome"
	}
	return "Edge"
}

// hostOK: the Host header names us (127.0.0.1 or localhost with our port).
func (s *server) hostOK(host string) bool {
	h, p, err := net.SplitHostPort(host)
	if err != nil || p != strconv.Itoa(s.port) {
		return false
	}
	return h == "127.0.0.1" || strings.EqualFold(h, "localhost")
}

// originOK: a non-GET request comes from our own page (browsers send Origin on every non-GET fetch).
func (s *server) originOK(origin string) bool {
	p := strconv.Itoa(s.port)
	return origin == "http://127.0.0.1:"+p || strings.EqualFold(origin, "http://localhost:"+p)
}

// logWriter feeds net/http's own error log (bad requests, handler panics) into the file log.
type logWriter struct{ l *logx.Logger }

func (w logWriter) Write(p []byte) (int, error) {
	w.l.Warnf("HTTP: %s", strings.TrimSpace(string(p)))
	return len(p), nil
}

// checkCache keeps the last host check: it takes seconds (acceleration check, Vulkan probe), and the page asks for it
// on every visit of its check view. sem serializes runs; a request waits for a run in progress instead of starting
// another one.
type checkCache struct {
	once       sync.Once
	sem        chan struct{}
	mu         sync.Mutex
	generation uint64
	res        *emu.CheckResult
	refreshed  bool
	at         time.Time
}

func (c *checkCache) lock(ctx context.Context) error {
	c.once.Do(func() { c.sem = make(chan struct{}, 1) })
	select {
	case c.sem <- struct{}{}:
		return nil
	case <-ctx.Done():
		return errs.Wrap(errs.Canceled, ctx.Err(), "已取消")
	}
}

func (c *checkCache) unlock() { <-c.sem }
