package ui

import (
	"context"
	"fmt"
	"runtime"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"modavd/internal/emu"
	"modavd/internal/errs"
	"modavd/internal/logx"
)

const (
	kindStart      = "start"
	kindStop       = "stop"
	kindGameImport = "import-game"
	kindInstall    = "install"
	kindCreate     = "create"
	kindComponents = "components"
	kindCollect    = "collect-info"
	kindSettings   = "instance-settings"
	kindDelete     = "delete"
	kindClone      = "clone"
	kindInput      = "input"
	rootJobIndex   = -1

	kindDiskCompact = "disk-compact"

	// the Google Play Store (playstore.go): an instance's install and uninstall, the root's import of its files
	kindPlayStoreInstall   = "playstore-install"
	kindPlayStoreUninstall = "playstore-uninstall"
	kindPlayStoreImport    = "playstore-import"

	// KernelSU (kernelsu.go): component import, per-instance enable/disable, and module install/remove
	kindKernelSUInstall       = "ksu-install"
	kindKernelSUUninstall     = "ksu-uninstall"
	kindKernelSUImport        = "ksu-import"
	kindKernelSUModuleInstall = "ksu-module-install"
	kindKernelSUModuleRemove  = "ksu-module-remove"

	// the reported GLES 3.2 (gles32.go): an instance's switch on and off
	kindGLES32On  = "gles32-on"
	kindGLES32Off = "gles32-off"

	stateRunning  = "running"
	stateDone     = "done"
	stateFailed   = "failed"
	stateCanceled = "canceled"

	maxJobs = 50
	// progressTotal matches emu's start progress scale.
	progressTotal = 1000
)

func kindLabel(kind string) string {
	switch kind {
	case kindStart:
		return "开机"
	case kindStop:
		return "关机"
	case kindGameImport:
		return "从模拟器导入游戏"
	case kindInstall:
		return "安装 APK"
	case kindCreate:
		return "新建"
	case kindComponents:
		return "补全组件"
	case kindCollect:
		return "收集问题信息"
	case kindSettings:
		return "修改设置"
	case kindDelete:
		return "删除"
	case kindClone:
		return "复制实例"
	case kindInput:
		return "发送操作"
	case kindDiskCompact:
		return "整理磁盘"
	case kindPlayStoreInstall:
		return "补全 Google Play 商店"
	case kindPlayStoreUninstall:
		return "移除 Google Play 商店"
	case kindPlayStoreImport:
		return "导入 Google Play 商店的文件"
	case kindKernelSUInstall:
		return "启用 KernelSU"
	case kindKernelSUUninstall:
		return "移除 KernelSU"
	case kindKernelSUImport:
		return "导入 KernelSU 组件文件"
	case kindKernelSUModuleInstall:
		return "导入 KernelSU 模块"
	case kindKernelSUModuleRemove:
		return "移除 KernelSU 模块"
	case kindGLES32On:
		return "开启报告 GLES 3.2"
	case kindGLES32Off:
		return "关闭报告 GLES 3.2"
	case kindUpdate:
		return "整包更新"
	}
	return kind
}

// sdkJob: a root job that writes the root's sdk\ (components fetch, the store's import, KernelSU import). bootJob: an instance job that
// boots the instance, so reads sdk\. The two never run at the same time.
func sdkJob(kind string) bool {
	return kind == kindComponents || kind == kindPlayStoreImport || kind == kindKernelSUImport
}

func bootJob(kind string) bool {
	switch kind {
	case kindStart, kindCreate, "restart", kindPlayStoreInstall, kindPlayStoreUninstall,
		kindKernelSUInstall, kindKernelSUUninstall, kindKernelSUModuleInstall, kindKernelSUModuleRemove,
		kindGLES32On, kindGLES32Off:
		return true
	}
	return false
}

type jobProgress struct {
	Step      string  `json:"step"`
	Name      string  `json:"name,omitempty"`
	Message   string  `json:"message"`
	Done      int     `json:"done"`
	Total     int     `json:"total"`
	Speed     float64 `json:"speed,omitempty"`
	Remaining float64 `json:"remaining,omitempty"`
}

// jobView is the Job of API.md.
type jobView struct {
	ID         string       `json:"id"`
	Kind       string       `json:"kind"`
	Index      int          `json:"index"`
	State      string       `json:"state"`
	CreatedAt  string       `json:"created_at"`
	FinishedAt string       `json:"finished_at"`
	Progress   *jobProgress `json:"progress"`
	Result     any          `json:"result"`
	Error      *errorBody   `json:"error"`
	Warnings   []string     `json:"warnings"`
}

// job: view is guarded by jobTable.mu; cancel and done never change.
type job struct {
	view          jobView
	cancel        context.CancelCauseFunc
	done          chan struct{} // closed when the job function returned
	progressAt    time.Time
	progressStage string
	progressName  string
	updatePhase   updateAdmission // guarded by jobTable.mu
}

type updateAdmission uint8

const (
	updatePreparing updateAdmission = iota
	updateExclusive
)

// instanceAction covers synchronous mutations too: an update cannot pass its
// admission check while a delete or settings write is still using the root.
type instanceAction struct {
	kind  string
	index int
}

type jobTable struct {
	mu      sync.Mutex
	seq     int
	list    []*job // oldest first
	actions map[*instanceAction]struct{}
}

// snapshot copies the view (caller holds mu).
func (j *job) snapshot() jobView {
	v := j.view
	v.Warnings = slices.Clone(j.view.Warnings)
	if v.Progress != nil {
		p := *v.Progress
		v.Progress = &p
	}
	return v
}

func (t *jobTable) running() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	n := 0
	for _, j := range t.list {
		if j.view.State == stateRunning {
			n++
		}
	}
	return n
}

// waitIdle waits up to d for every running job to return.
func (t *jobTable) waitIdle(d time.Duration) {
	t.mu.Lock()
	var pending []*job
	for _, j := range t.list {
		if j.view.State == stateRunning {
			pending = append(pending, j)
		}
	}
	t.mu.Unlock()
	deadline := time.After(d)
	for _, j := range pending {
		select {
		case <-j.done:
		case <-deadline:
			return
		}
	}
}

// busyWith is the running job of instance i that keeps a new job of kind from starting, nil when it may start. The
// one exception: a stop may start while a start runs (emu stops an instance that is booting, and so do we).
func (t *jobTable) busyWith(kind string, i int) *job {
	for _, o := range t.list {
		if o.view.State != stateRunning || o.view.Index != i {
			continue
		}
		if kind == kindStop && o.view.Kind == kindStart {
			continue
		}
		return o
	}
	return nil
}

func busyError(o *job) error {
	return errs.Newf(errs.Busy, "实例 %d 正在%s（任务 %s），等它做完再试", o.view.Index, kindLabel(o.view.Kind), o.view.ID)
}

// checkFree reports errs.Busy when a job of kind could not start on instance i now.
func (s *server) checkFree(kind string, i int) error {
	s.jobs.mu.Lock()
	defer s.jobs.mu.Unlock()
	return s.admissionError(kind, i)
}

// admissionError is called with jobs.mu held, for both preflight and admission.
func (s *server) admissionError(kind string, i int) error {
	if err := s.updateAdmissionError(i); err != nil {
		return err
	}
	for a := range s.jobs.actions {
		if a.kind == kindDelete && a.index == i {
			return errs.Newf(errs.Busy, "实例 %d 正在%s，等它做完再试", i, kindLabel(a.kind))
		}
	}
	for _, o := range s.jobs.list {
		if o.view.State != stateRunning {
			continue
		}
		if kind == kindUpdate && o.view.Index == rootJobIndex {
			return errs.Newf(errs.Busy, "%s还没做完（任务 %s），等它做完再更新", kindLabel(o.view.Kind), o.view.ID)
		}
		if (sdkJob(kind) && o.view.Index != rootJobIndex && bootJob(o.view.Kind)) ||
			(i != rootJobIndex && sdkJob(o.view.Kind) && bootJob(kind)) {
			return errs.Newf(errs.Busy, "任务 %s 正在运行（任务 %s），等它做完再试", kindLabel(o.view.Kind), o.view.ID)
		}
	}
	if o := s.jobs.busyWith(kind, i); o != nil {
		return busyError(o)
	}
	return nil
}

func (s *server) updateAdmissionError(i int) error {
	if s.handingOff.Load() {
		return errs.New(errs.Busy, "正在交给命令行换上新版，管理器马上关闭，换好后会自动重新打开")
	}
	for _, o := range s.jobs.list {
		if o.view.State != stateRunning {
			continue
		}
		if o.view.Kind == kindUpdate && (i == rootJobIndex || o.updatePhase == updateExclusive) {
			return errs.Newf(errs.Busy, "正在整包更新（任务 %s），等它做完再试", o.view.ID)
		}
	}
	return nil
}

func (s *server) beginInstanceAction(kind string, i int) (func(), error) {
	s.jobs.mu.Lock()
	defer s.jobs.mu.Unlock()
	err := s.updateAdmissionError(i)
	if kind == kindDelete {
		err = s.admissionError(kind, i)
	}
	if err != nil {
		return nil, err
	}
	if s.jobs.actions == nil {
		s.jobs.actions = make(map[*instanceAction]struct{})
	}
	a := &instanceAction{kind: kind, index: i}
	s.jobs.actions[a] = struct{}{}
	return func() {
		s.jobs.mu.Lock()
		delete(s.jobs.actions, a)
		s.jobs.mu.Unlock()
	}, nil
}

// enterUpdateExclusive closes admission atomically with checking existing work.
// Already admitted work is left alone. A retry can use the downloaded stage.
func (s *server) enterUpdateExclusive(ctx context.Context, j *job, version string) error {
	s.jobs.mu.Lock()
	defer s.jobs.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return errs.Wrap(errs.Canceled, err, "已取消")
	}
	j.updatePhase = updateExclusive
	advice := version + " 已下载并核对好；等它做完再点「更新」，不用重新下载"
	for _, o := range s.jobs.list {
		if o != j && o.view.State == stateRunning {
			return errs.Newf(errs.Busy, "%s正在%s（任务 %s），一台实例都没关", strings.TrimSpace(jobTarget(o.view.Index)),
				kindLabel(o.view.Kind), o.view.ID).WithAdvice(advice)
		}
	}
	for a := range s.jobs.actions {
		// One tap or key already on its way ends by itself in a moment and changes nothing a shutdown cares about;
		// new ones are refused from here on (updateAdmissionError).
		if a.kind == kindInput {
			continue
		}
		return errs.Newf(errs.Busy, "实例 %d 正在%s，一台实例都没关", a.index, kindLabel(a.kind)).WithAdvice(advice)
	}
	return nil
}

// instanceBusy is the running job of instance i, if any.
func (s *server) instanceBusy(i int) error {
	return s.checkFree("", i)
}

// prune keeps the newest maxJobs; running jobs are never dropped.
func (t *jobTable) prune() {
	for len(t.list) > maxJobs {
		k := slices.IndexFunc(t.list, func(j *job) bool { return j.view.State != stateRunning })
		if k < 0 {
			return
		}
		t.list = slices.Delete(t.list, k, k+1)
	}
}

type jobFunc func(ctx context.Context, j *job, b backend) (any, error)

// startJob registers a job of kind on instance i and runs fn in its own goroutine with a backend whose log feeds the
// job (file log with the job id, log events, warnings). errs.Busy when the instance has a conflicting job.
func (s *server) startJob(kind string, i int, fn jobFunc) (jobView, error) {
	s.jobs.mu.Lock()
	if err := s.admissionError(kind, i); err != nil {
		s.jobs.mu.Unlock()
		return jobView{}, err
	}
	s.jobs.seq++
	ctx, cancel := context.WithCancelCause(s.jobCtx)
	j := &job{
		view: jobView{
			ID:        "j" + strconv.Itoa(s.jobs.seq),
			Kind:      kind,
			Index:     i,
			State:     stateRunning,
			CreatedAt: time.Now().Format(time.RFC3339),
			Warnings:  []string{},
		},
		cancel: cancel,
		done:   make(chan struct{}),
	}
	s.jobs.list = append(s.jobs.list, j)
	s.jobs.prune()
	view := j.snapshot()
	s.jobs.mu.Unlock()

	b := s.newBackend(logx.New(s.jobLogSink(j)))
	s.log.Infof("[%s] 开始%s%s", view.ID, kindLabel(kind), strings.TrimSpace(jobTarget(i)))
	s.publishJob(view, true)
	go s.runJob(ctx, j, b, fn)
	return view, nil
}

// jobTarget is what a job works on, for the log lines: "实例 3 " (with the space the lines had), nothing for a root
// job (components, collect-info).
func jobTarget(i int) string {
	if i == rootJobIndex {
		return ""
	}
	return "实例 " + strconv.Itoa(i) + " "
}

func (s *server) startRootJob(kind string, fn jobFunc) (jobView, error) {
	return s.startJob(kind, rootJobIndex, fn)
}

func (s *server) runJob(ctx context.Context, j *job, b backend, fn jobFunc) {
	defer close(j.done)
	defer j.cancel(nil)
	var res any
	var err error
	func() {
		defer func() {
			if p := recover(); p != nil {
				s.log.Errorf("[%s] 任务崩溃: %v\n%s", j.view.ID, p, debug.Stack())
				err = errs.Newf(errs.Internal, "任务出错了: %v", p)
			}
		}()
		res, err = fn(ctx, j, b)
	}()
	s.finishJob(ctx, j, res, err)
}

func (s *server) finishJob(ctx context.Context, j *job, res any, err error) {
	if err != nil && ctx.Err() != nil && errs.CodeOf(err) != errs.Canceled {
		// whatever broke after a cancel broke because of it (an adb killed half way ...)
		err = errs.Wrap(errs.Canceled, err, "已取消")
	}
	s.jobs.mu.Lock()
	v := &j.view
	v.FinishedAt = time.Now().Format(time.RFC3339)
	switch {
	case err == nil:
		v.State = stateDone
		v.Result = res
	case errs.CodeOf(err) == errs.Canceled:
		v.State = stateCanceled
		// A manual cancellation only stops waiting. A stop request must
		// not promise that the emulator will keep running (or has exited).
		if cause := context.Cause(ctx); errs.DetailsOf(cause)[errs.Reason] == "stopped" && errs.DetailsOf(err)[errs.Reason] == "" {
			err = errs.WithDetail(errs.Wrap(errs.Canceled, err, cause.Error()), errs.Reason, "stopped")
		}
	default:
		v.State = stateFailed
	}
	v.Error = newErrorBody(err)
	view := j.snapshot()
	s.jobs.mu.Unlock()
	if sdkJob(view.Kind) {
		s.check.mu.Lock()
		s.check.res, s.check.at = nil, time.Time{}
		s.check.generation++
		s.check.mu.Unlock()
	}

	switch view.State {
	case stateDone:
		s.log.Infof("[%s] %s%s完成", view.ID, kindLabel(view.Kind), jobTarget(view.Index))
	case stateCanceled:
		s.log.Infof("[%s] %s%s已取消", view.ID, kindLabel(view.Kind), jobTarget(view.Index))
	default:
		s.log.Warnf("[%s] %s%s失败: %s", view.ID, kindLabel(view.Kind), jobTarget(view.Index), errs.As(err).Error())
	}
	s.publishJob(view, true)
}

// publishJob sends the job event; refresh also asks for a fresh instance list (a job step changes instance state).
func (s *server) publishJob(v jobView, refresh bool) {
	s.hub.broadcast("job", v)
	if refresh {
		s.hub.requestRefresh()
	}
}

func (s *server) setProgress(j *job, p jobProgress) {
	s.jobs.mu.Lock()
	if j.view.State != stateRunning {
		s.jobs.mu.Unlock()
		return
	}
	j.view.Progress = &p
	view := j.snapshot()
	s.jobs.mu.Unlock()
	s.publishJob(view, true)
}

func (s *server) setDiagProgress(j *job, p DiagProgress) {
	s.jobs.mu.Lock()
	if j.view.State != stateRunning {
		s.jobs.mu.Unlock()
		return
	}
	now := time.Now()
	if !j.progressAt.IsZero() && now.Sub(j.progressAt) < 500*time.Millisecond && j.progressStage == p.Stage && j.progressName == p.Name {
		s.jobs.mu.Unlock()
		return
	}
	j.progressAt, j.progressStage, j.progressName = now, p.Stage, p.Name
	j.view.Progress = &jobProgress{Step: p.Stage, Name: p.Name, Message: p.Message, Done: int(p.Done), Total: int(p.Total), Speed: p.Speed, Remaining: p.Remaining}
	view := j.snapshot()
	s.jobs.mu.Unlock()
	s.publishJob(view, false)
}

// progressFn forwards emu's start progress into the job.
func (s *server) progressFn(j *job) func(emu.Progress) {
	return func(p emu.Progress) {
		s.setProgress(j, jobProgress{Step: p.Step, Message: p.Message, Done: p.Done, Total: p.Total})
	}
}

func (s *server) addWarning(j *job, msg string) {
	s.jobs.mu.Lock()
	j.view.Warnings = append(j.view.Warnings, msg)
	view := j.snapshot()
	s.jobs.mu.Unlock()
	s.publishJob(view, false)
}

// jobLogSink: the job's messages go to the file log (tagged with the job id) and the event streams; warnings and
// errors also into job.warnings. That is the same set emu collects into StartResult / StopResult.Warnings.
func (s *server) jobLogSink(j *job) logx.Sink {
	id := j.view.ID
	return func(level logx.Level, msg string) {
		s.log.Log(level, "["+id+"] "+msg)
		s.emitLog(level, msg, id)
		if level >= logx.Warn {
			s.addWarning(j, msg)
		}
	}
}

func (s *server) jobByID(id string) (*job, error) {
	s.jobs.mu.Lock()
	defer s.jobs.mu.Unlock()
	for _, j := range s.jobs.list {
		if j.view.ID == id {
			return j, nil
		}
	}
	return nil, errs.Newf(errs.NotFound, "没有任务 %s（只保留最近 %d 个）", id, maxJobs)
}

func (s *server) jobView(j *job) jobView {
	s.jobs.mu.Lock()
	defer s.jobs.mu.Unlock()
	return j.snapshot()
}

// listJobs is newest first.
func (s *server) listJobs() []jobView {
	s.jobs.mu.Lock()
	defer s.jobs.mu.Unlock()
	out := make([]jobView, 0, len(s.jobs.list))
	for k := len(s.jobs.list) - 1; k >= 0; k-- {
		out = append(out, s.jobs.list[k].snapshot())
	}
	return out
}

// cancelJob cancels the job's context; the job turns "canceled" once its function returns.
func (s *server) cancelJob(id string) (jobView, error) {
	j, err := s.jobByID(id)
	if err != nil {
		return jobView{}, err
	}
	s.jobs.mu.Lock()
	running := j.view.State == stateRunning
	if running && j.view.Kind == kindUpdate && s.handingOff.Load() {
		s.jobs.mu.Unlock()
		return jobView{}, errs.New(errs.Busy, "已经交给命令行换上新版，换好后会自动重新打开管理器")
	}
	if running {
		j.cancel(nil)
	}
	s.jobs.mu.Unlock()
	if running {
		s.log.Infof("[%s] 请求取消", id)
	}
	return s.jobView(j), nil
}

// stopStarts cancels the start and waits so that Stop sees the qemu it launched.
func (s *server) stopStarts(ctx context.Context, j *job, i int) {
	s.jobs.mu.Lock()
	var starts []*job
	for _, o := range s.jobs.list {
		if o != j && o.view.State == stateRunning && o.view.Index == i && o.view.Kind == kindStart {
			starts = append(starts, o)
		}
	}
	s.jobs.mu.Unlock()
	if len(starts) == 0 {
		return
	}
	s.setProgress(j, jobProgress{Step: "stop", Message: fmt.Sprintf("实例 %d 先停下开机任务", i), Total: progressTotal})
	for _, o := range starts {
		s.log.Infof("[%s] 关机前取消开机任务 %s", j.view.ID, o.view.ID)
		if runtime.GOOS == "windows" {
			emu.CancelStartForStop(o.cancel)
		} else {
			o.cancel(nil)
		}
	}
	deadline := time.After(s.stopWait)
	for _, o := range starts {
		select {
		case <-o.done:
		case <-deadline:
			return
		case <-ctx.Done():
			return
		}
	}
}
