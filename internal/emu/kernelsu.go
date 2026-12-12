package emu

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"modavd/internal/adb"
	"modavd/internal/avd"
	"modavd/internal/components"
	"modavd/internal/errs"
	"modavd/internal/jsonord"
	"modavd/internal/kernelsu"
	"modavd/internal/root"
)

const (
	kernelSUMetaKey      = "kernelsu"
	kernelSUOwnedKey     = "kernelsuManagedData"
	kernelSUMetaPurgeKey = "kernelsuMetaPurgePending"
	kernelSURamdiskName  = "modavd-ramdisk.img"
	kernelSUGuestTmpDir  = "/data/local/tmp/modavd-ksu"
	kernelSUPushTimeout  = 3 * time.Minute
	kernelSUCmdTimeout   = 3 * time.Minute
	kernelSUAppPackage   = "me.weishu.kernelsu"
)

// Values of errs.Reason on KernelSU refusals.
const (
	KernelSUReasonFiles        = "kernelsu_files_missing"
	KernelSUReasonNotInstalled = "kernelsu_not_installed"
	KernelSUReasonUnsupported  = "unsupported_guest"
)

// ksuBool decodes ksud module list booleans which may be JSON strings ("true"/"false") or JSON booleans.
type ksuBool bool

func (b *ksuBool) UnmarshalJSON(data []byte) error {
	var rawBool bool
	if err := json.Unmarshal(data, &rawBool); err == nil {
		*b = ksuBool(rawBool)
		return nil
	}
	var rawStr string
	if err := json.Unmarshal(data, &rawStr); err == nil {
		s := strings.ToLower(strings.TrimSpace(rawStr))
		*b = ksuBool(s == "true" || s == "1")
		return nil
	}
	*b = false
	return nil
}

// KernelSUModule is one installed module returned by `ksud module list`.
type KernelSUModule struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Version     string `json:"version"`
	VersionCode string `json:"versionCode,omitempty"`
	Author      string `json:"author,omitempty"`
	Description string `json:"description,omitempty"`
	Enabled     bool   `json:"enabled"`
	Update      bool   `json:"update,omitempty"`
	Remove      bool   `json:"remove,omitempty"`
	Metamodule  bool   `json:"metamodule,omitempty"`
}

type rawKSUModule struct {
	ID          string  `json:"id"`
	Name        string  `json:"name"`
	Version     string  `json:"version"`
	VersionCode string  `json:"versionCode"`
	Author      string  `json:"author"`
	Description string  `json:"description"`
	Enabled     ksuBool `json:"enabled"`
	Update      ksuBool `json:"update"`
	Remove      ksuBool `json:"remove"`
	Metamodule  ksuBool `json:"metamodule"`
}

// KernelSUResult is the result of `modavd ksu <i> install|uninstall|status`.
type KernelSUResult struct {
	Index          int              `json:"index"`
	Action         string           `json:"action"`
	State          string           `json:"state"` // installed / absent / partial
	Installed      bool             `json:"installed"`
	Version        string           `json:"version,omitempty"`
	RamdiskPatched bool             `json:"ramdisk_patched"`
	Modules        []KernelSUModule `json:"modules"`
	Restarted      bool             `json:"restarted"`
	Stopped        bool             `json:"stopped"`
	Warnings       []string         `json:"warnings"`
}

// KernelSUModuleInstallResult is the result of `modavd ksu <i> module install`.
type KernelSUModuleInstallResult struct {
	Index     int                          `json:"index"`
	Installed []kernelsu.ModuleArchiveMeta `json:"installed"`
	Modules   []KernelSUModule             `json:"modules"`
	Restarted bool                         `json:"restarted"`
	Stopped   bool                         `json:"stopped"`
	Warnings  []string                     `json:"warnings"`
}

// KernelSUModuleRemoveResult is the result of `modavd ksu <i> module remove`.
type KernelSUModuleRemoveResult struct {
	Index     int              `json:"index"`
	ID        string           `json:"id"`
	Modules   []KernelSUModule `json:"modules"`
	Restarted bool             `json:"restarted"`
	Stopped   bool             `json:"stopped"`
	Warnings  []string         `json:"warnings"`
}

// Hooks for tests (KernelSU operations without an emulator).
var (
	ksuFindQemu = (*Manager).findQemu
	ksuStart    = (*Manager).Start
	ksuStop     = func(m *Manager, ctx context.Context, i int) ([]string, error) {
		sr, err := m.Stop(ctx, i, StopOptions{})
		if err != nil {
			return nil, err
		}
		return sr.Warnings, m.waitQemuGone(ctx, i)
	}
	ksuFilesReady = func(dir, kernel string) error {
		profile := kernelsu.CurrentProfile()
		if fileSHA256(kernel) != profile.KernelSHA256 {
			return fmt.Errorf("目标镜像内核 SHA-256 与固定清单不匹配")
		}
		return components.KernelSUComplete(dir, profile.KernelRelease)
	}
	ksuPatchRamdisk   = kernelsu.PatchRamdiskFile
	ksuGuestInstall   = (*Manager).runKernelSUGuestInstall
	ksuGuestDataCheck = (*Manager).runKernelSUGuestDataCheck
	ksuGuestStatus    = (*Manager).runKernelSUGuestStatus
	ksuGuestPurge     = (*Manager).runKernelSUGuestPurge
	ksuGuestModInst   = (*Manager).runKernelSUGuestModuleInstall
	ksuGuestModRem    = (*Manager).runKernelSUGuestModuleRemove
)

func kernelSURamdiskPath(r *root.Root, i int) string {
	return filepath.Join(avd.Dir(r, i), kernelSURamdiskName)
}

func (m *Manager) kernelSULaunchArgsFor(in *avd.Instance) []string {
	i := in.Index
	if !kernelSURecord(m.Root.InstanceMeta(i)) {
		return nil
	}
	path := kernelSURamdiskPath(m.Root, i)
	if err := m.checkKernelSUProof(in, path); err != nil {
		m.Log.Warnf("实例 %d 的 KernelSU 启动文件已失效，改用原版 ramdisk：%v", i, err)
		return nil
	}
	return []string{"-ramdisk", path}
}

func (m *Manager) kernelSUDir() string {
	return filepath.Join(m.Root.RuntimeSDK(), root.KernelSUDir)
}

func (m *Manager) kernelSUImageDir(in *avd.Instance) string {
	sysdir := filepath.Clean(in.Config.Value("image.sysdir.1"))
	if filepath.IsAbs(sysdir) {
		return sysdir
	}
	return filepath.Join(m.Root.RuntimeSDK(), sysdir)
}

func kernelSURecord(meta *jsonord.Obj) bool {
	if meta == nil {
		return false
	}
	b, ok := meta.Get(kernelSUMetaKey).BoolVal()
	return ok && b
}

func (m *Manager) setKernelSUWanted(i int, on bool) error {
	return m.Root.EditInstanceMeta(i, func(meta *jsonord.Obj) error {
		meta.Set(kernelSUMetaKey, jsonord.NewBool(on))
		return nil
	})
}

func kernelSUOwnsData(meta *jsonord.Obj) bool {
	if meta == nil {
		return false
	}
	b, ok := meta.Get(kernelSUOwnedKey).BoolVal()
	return ok && b
}

func kernelSUMetaPurgePending(meta *jsonord.Obj) bool {
	if meta == nil {
		return false
	}
	b, ok := meta.Get(kernelSUMetaPurgeKey).BoolVal()
	return ok && b
}

func kernelSUHasGuestData(meta *jsonord.Obj) bool {
	return kernelSUOwnsData(meta) || kernelSUMetaPurgePending(meta)
}

func (m *Manager) setKernelSUCleanupState(i int, owned, metaPending bool) error {
	return m.Root.EditInstanceMeta(i, func(meta *jsonord.Obj) error {
		meta.Set(kernelSUOwnedKey, jsonord.NewBool(owned))
		if metaPending {
			meta.Set(kernelSUMetaPurgeKey, jsonord.NewBool(true))
		} else {
			meta.Delete(kernelSUMetaPurgeKey)
		}
		return nil
	})
}

func (m *Manager) kernelSUReady(in *avd.Instance) error {
	kernel := filepath.Join(m.kernelSUImageDir(in), "kernel-ranchu")
	if err := ksuFilesReady(m.kernelSUDir(), kernel); err != nil {
		e := errs.Newf(errs.NotReady, "这个根目录还没有齐全的 KernelSU 组件文件（%s）：%v", m.kernelSUDir(), err).
			WithAdvice("先在管理器的「补全组件」里导入 KernelSU 组件文件，或运行 modavd components import-ksu <文件或文件夹>")
		return errs.WithDetail(e, errs.Reason, KernelSUReasonFiles)
	}
	return nil
}

// KernelSUCheck validates preconditions for KernelSU operations without locking or booting.
func (m *Manager) KernelSUCheck(i int, action string) error {
	_, err := m.kernelSUCheck(i, action)
	return err
}

func (m *Manager) kernelSUCheck(i int, action string) (*avd.Instance, error) {
	if err := requireWindows(); err != nil {
		return nil, err
	}
	switch action {
	case "install", "uninstall", "status", "modules", "module-install", "module-remove":
	default:
		return nil, errs.Newf(errs.Usage, "不支持的 KernelSU 操作「%s」", action)
	}
	in, err := m.instance(i)
	if err != nil {
		return nil, err
	}
	if err := m.notCreated(i, "不能操作 KernelSU"); err != nil {
		return nil, err
	}
	if !bridgeGuestSupported(in.Config) {
		return nil, errs.WithDetail(errs.New(errs.Unsupported, "arm64 客体不支持 KernelSU"),
			errs.Reason, KernelSUReasonUnsupported)
	}
	if action == "install" {
		if err := m.kernelSUReady(in); err != nil {
			return nil, err
		}
	}
	if action == "module-install" || action == "module-remove" {
		if !kernelSURecord(m.Root.InstanceMeta(i)) || m.checkKernelSUProof(in, kernelSURamdiskPath(m.Root, i)) != nil {
			e := errs.Newf(errs.NotReady, "实例 %d 还没有启用 KernelSU", i).
				WithAdvice(fmt.Sprintf("先运行 modavd ksu %d install 启用 KernelSU，再导入模块", i))
			return nil, errs.WithDetail(e, errs.Reason, KernelSUReasonNotInstalled)
		}
	}
	return in, nil
}

// KernelSU installs, uninstalls or checks KernelSU on instance i.
func (m *Manager) KernelSU(ctx context.Context, i int, action string, purge bool) (*KernelSUResult, error) {
	if action != "install" && action != "uninstall" && action != "status" {
		return nil, errs.Newf(errs.Usage, "只能是 install、uninstall 或 status，收到「%s」", action)
	}
	in, err := m.kernelSUCheck(i, action)
	if err != nil {
		return nil, err
	}
	lock, err := m.lockBridgeOperation(i)
	if err != nil {
		return nil, err
	}
	defer lock.Unlock()
	if action != "status" {
		if err := m.installerXPendingError(i); err != nil {
			return nil, err
		}
	}

	ramdisk := kernelSURamdiskPath(m.Root, i)
	res := &KernelSUResult{
		Index:          i,
		Action:         action,
		RamdiskPatched: regularFile(ramdisk),
		Modules:        []KernelSUModule{},
		Warnings:       []string{},
	}
	p, wasRunning, err := ksuFindQemu(m, i)
	if err != nil {
		return nil, err
	}
	windowed := false
	if wasRunning {
		windowed, _ = qemuWindowed(p)
	}

	if action == "status" {
		if !wasRunning {
			if res.RamdiskPatched || kernelSURecord(m.Root.InstanceMeta(i)) {
				if kernelSURecord(m.Root.InstanceMeta(i)) && m.checkKernelSUProof(in, ramdisk) == nil {
					res.State, res.Installed = "installed", true
				} else {
					res.State = "partial"
				}
			} else if kernelSUHasGuestData(m.Root.InstanceMeta(i)) {
				res.State = "partial"
			} else {
				res.State = "absent"
			}
			return res, nil
		}
		if !kernelSURecord(m.Root.InstanceMeta(i)) || m.checkKernelSUProof(in, ramdisk) != nil {
			if res.RamdiskPatched || kernelSUHasGuestData(m.Root.InstanceMeta(i)) || kernelSURecord(m.Root.InstanceMeta(i)) {
				res.State = "partial"
			} else {
				res.State = "absent"
			}
			return res, nil
		}
		ver, mods, serr := ksuGuestStatus(m, ctx, i)
		if serr != nil {
			if res.RamdiskPatched || kernelSUHasGuestData(m.Root.InstanceMeta(i)) {
				res.State = "partial"
			} else {
				res.State = "absent"
			}
			res.Warnings = append(res.Warnings, errs.As(serr).Message)
			return res, nil
		}
		res.State = "installed"
		res.Installed = true
		res.Version = ver
		res.Modules = mods
		return res, nil
	}

	boot := func(bootCtx context.Context, win bool, override string) error {
		// Trial boots use a private ramdisk through the whole boot. Defer a pending
		// bridge installation and its own restart to a stock or normal boot.
		sr, err := ksuStart(m, bootCtx, i, StartOptions{Window: win, bridgeLocked: true, NoBridge: override != "", kernelSURamdisk: override})
		if err == nil {
			res.Warnings = append(res.Warnings, sr.Warnings...)
		}
		return err
	}
	stop := func(stopCtx context.Context) error {
		w, err := ksuStop(m, stopCtx, i)
		res.Warnings = append(res.Warnings, w...)
		return err
	}

	if action == "install" {
		if err := m.kernelSUReady(in); err != nil {
			return res, err
		}
		staging, err := os.MkdirTemp(in.Dir, ".modavd-kernelsu-")
		if err != nil {
			return res, err
		}
		defer os.RemoveAll(staging)
		for folder, names := range map[string][]string{
			m.kernelSUImageDir(in): {"ramdisk.img", "kernel-ranchu"},
			m.kernelSUDir():        {"ksuinit", "kernelsu.ko", "ksud", "KernelSU.apk", "meta-overlayfs.zip", "source.properties"},
		} {
			for _, name := range names {
				if err := copyFileBytes(filepath.Join(folder, name), filepath.Join(staging, name)); err != nil {
					return res, fmt.Errorf("snapshot %s: %w", name, err)
				}
			}
		}
		if err := ksuFilesReady(staging, filepath.Join(staging, "kernel-ranchu")); err != nil {
			return res, err
		}
		candidate := filepath.Join(staging, kernelSURamdiskName)
		if err := ksuPatchRamdisk(
			filepath.Join(staging, "ramdisk.img"),
			filepath.Join(staging, "ksuinit"), filepath.Join(staging, "kernelsu.ko"), candidate,
		); err != nil {
			return res, errs.Wrap(errs.Internal, err, fmt.Sprintf("实例 %d 生成 KernelSU ramdisk 失败：%v", i, err))
		}
		proof, err := kernelSUProofFor(staging, staging, candidate)
		if err != nil {
			return res, err
		}
		if current, err := m.makeKernelSUProof(in, candidate); err != nil || current != proof {
			return res, errs.New(errs.NotReady, "KernelSU 启动文件或构建输入在安装过程中发生变化")
		}
		restore := func(startErr error, candidateRunning bool) (*KernelSUResult, error) {
			if installerXNeedsRecovery(startErr) {
				return res, startErr
			}
			cleanCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), DefaultBootTimeout)
			defer cancel()
			if candidateRunning {
				if cleanupErr := stop(cleanCtx); cleanupErr != nil {
					return res, ksuRecoveryError(startErr, cleanupErr)
				}
			}
			if wasRunning {
				if cleanupErr := boot(cleanCtx, windowed, ""); cleanupErr != nil {
					return res, ksuRecoveryError(startErr, cleanupErr)
				}
			} else {
				res.Stopped = true
			}
			return res, startErr
		}
		if !kernelSUOwnsData(m.Root.InstanceMeta(i)) {
			if !wasRunning {
				if err := boot(ctx, false, ""); err != nil {
					if errs.CodeOf(err) == errs.Busy {
						return res, err
					}
					return restore(err, true)
				}
			}
			if err := ksuGuestDataCheck(m, ctx, i); err != nil {
				if wasRunning {
					return res, err
				}
				return restore(err, true)
			}
			if !wasRunning {
				if err := stop(ctx); err != nil {
					return restore(err, true)
				}
			}
		}
		if wasRunning {
			if err := stop(ctx); err != nil {
				return res, err
			}
			res.Restarted = true
		}
		if err := boot(ctx, false, candidate); err != nil {
			if errs.CodeOf(err) == errs.Busy {
				return res, err
			}
			return restore(err, true)
		}
		if err := m.setKernelSUCleanupState(i, true, false); err != nil {
			return restore(err, true)
		}
		if err := ksuGuestInstall(m, ctx, i, staging); err != nil {
			return restore(err, true)
		}
		if err := stop(ctx); err != nil {
			return restore(err, true)
		}
		res.Restarted = true
		if err := boot(ctx, windowed, candidate); err != nil {
			if errs.CodeOf(err) == errs.Busy {
				return res, err
			}
			return restore(err, true)
		}
		ver, mods, err := ksuGuestStatus(m, ctx, i)
		if err != nil {
			return restore(err, true)
		}
		if !wasRunning {
			if err := stop(ctx); err != nil {
				return restore(err, true)
			}
			res.Stopped = true
		}
		current, err := m.makeKernelSUProof(in, candidate)
		if err != nil || current != proof {
			if err == nil {
				err = errs.New(errs.NotReady, "KernelSU 启动文件或构建输入在安装过程中发生变化")
			}
			return restore(err, wasRunning)
		}
		if err := m.commitKernelSURamdisk(i, candidate, ramdisk, proof); err != nil {
			return restore(err, wasRunning)
		}
		res.RamdiskPatched = true
		res.State, res.Installed, res.Version, res.Modules = "installed", true, ver, mods
		return res, nil
	}

	meta := m.Root.InstanceMeta(i)
	owned := kernelSUOwnsData(meta)
	if purge && !owned && !kernelSUMetaPurgePending(meta) {
		return res, errs.New(errs.NotReady, "没有这台实例的 KernelSU 数据归属记录，不能清理客体数据")
	}
	if !res.RamdiskPatched && !kernelSURecord(m.Root.InstanceMeta(i)) && !purge {
		res.State = "absent"
		return res, nil
	}
	if wasRunning {
		if err := stop(ctx); err != nil {
			return res, err
		}
	}
	// Clear activation first so every subsequent boot uses the stock ramdisk.
	if err := m.setKernelSUWanted(i, false); err != nil {
		return res, err
	}
	for _, path := range []string{ramdisk, ramdisk + ".json"} {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return res, errs.Wrap(errs.Internal, err, fmt.Sprintf("删不掉实例 %d 的 KernelSU 启动文件：%v", i, err))
		}
	}
	res.RamdiskPatched = false
	res.State = "absent"
	if wasRunning || purge {
		if err := boot(ctx, windowed, ""); err != nil {
			return res, err
		}
		res.Restarted = wasRunning
	}
	if purge {
		retained, purgeErr := ksuGuestPurge(m, ctx, i, !owned)
		if retained {
			res.State = "partial"
			res.Warnings = append(res.Warnings, "已保留 meta-overlayfs，因为可能还有其他模块数据，或无法确认文件归属。处理后可重试彻底移除。")
		}
		if purgeErr == nil {
			purgeErr = m.setKernelSUCleanupState(i, false, retained)
		}
		if !wasRunning {
			cleanCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), DefaultBootTimeout)
			defer cancel()
			stopErr := stop(cleanCtx)
			res.Stopped = stopErr == nil
			if stopErr != nil {
				purgeErr = ksuRecoveryError(purgeErr, stopErr)
			}
		}
		if purgeErr != nil {
			return res, purgeErr
		}
	}
	return res, nil
}

func ksuRecoveryError(original, recovery error) error {
	if original == nil {
		return recovery
	}
	return errs.WithDetail(original, "kernelsu_recovery_error", recovery.Error())
}

// KernelSUModules lists installed KernelSU modules on a running instance.
func (m *Manager) KernelSUModules(ctx context.Context, i int) ([]KernelSUModule, error) {
	if _, err := m.kernelSUCheck(i, "modules"); err != nil {
		return nil, err
	}
	lock, err := m.lockBridgeOperation(i)
	if err != nil {
		return nil, err
	}
	defer lock.Unlock()
	_, running, err := ksuFindQemu(m, i)
	if err != nil {
		return nil, err
	}
	if !running {
		return nil, playStoreNotRunning(i)
	}
	_, mods, err := ksuGuestStatus(m, ctx, i)
	if err != nil {
		return nil, err
	}
	return mods, nil
}

// KernelSUInstallModules validates, orders (metamodule -> Zygisk -> LSPosed/other), pushes, and
// installs one or more KernelSU module zip archives in one pass, then optionally cold restarts once.
func (m *Manager) KernelSUInstallModules(ctx context.Context, i int, zipPaths []string, restart bool) (*KernelSUModuleInstallResult, error) {
	if len(zipPaths) == 0 {
		return nil, errs.New(errs.Usage, "请至少给出一个 KernelSU 模块压缩包（.zip）")
	}
	metas := make([]kernelsu.ModuleArchiveMeta, 0, len(zipPaths))
	for _, zp := range zipPaths {
		fi, err := os.Stat(zp)
		if err != nil {
			return nil, errs.Newf(errs.NotFound, "找不到模块压缩包 %s", zp)
		}
		if !fi.Mode().IsRegular() {
			return nil, errs.Newf(errs.InvalidArgument, "%s 不是普通文件", zp)
		}
		meta, err := kernelsu.InspectModuleZip(zp)
		if err != nil {
			return nil, errs.Newf(errs.InvalidArgument, "%s 无效：%v", filepath.Base(zp), err)
		}
		metas = append(metas, meta)
	}
	sort.SliceStable(metas, func(a, b int) bool {
		return metas[a].InstallPriority() < metas[b].InstallPriority()
	})

	lock, err := m.lockBridgeOperation(i)
	if err != nil {
		return nil, err
	}
	defer lock.Unlock()
	if _, err := m.kernelSUCheck(i, "module-install"); err != nil {
		return nil, err
	}
	if err := m.installerXPendingError(i); err != nil {
		return nil, err
	}

	res := &KernelSUModuleInstallResult{
		Index:     i,
		Installed: []kernelsu.ModuleArchiveMeta{},
		Modules:   []KernelSUModule{},
		Warnings:  []string{},
	}
	p, wasRunning, err := ksuFindQemu(m, i)
	if err != nil {
		return nil, err
	}
	windowed := false
	if wasRunning {
		windowed, _ = qemuWindowed(p)
	}
	ours := false
	boot := func(win bool) error {
		sr, err := ksuStart(m, ctx, i, StartOptions{Window: win, bridgeLocked: true})
		ours = errs.CodeOf(err) != errs.Busy
		if err != nil {
			return err
		}
		res.Warnings = append(res.Warnings, sr.Warnings...)
		return nil
	}
	stop := func() error {
		w, err := ksuStop(m, ctx, i)
		res.Warnings = append(res.Warnings, w...)
		return err
	}
	fail := func(err error) (*KernelSUModuleInstallResult, error) {
		if wasRunning || !ours || installerXNeedsRecovery(err) {
			return res, err
		}
		w, serr := ksuStop(m, context.WithoutCancel(ctx), i)
		res.Warnings = append(res.Warnings, w...)
		if serr == nil {
			res.Stopped = true
		}
		return res, err
	}

	if !wasRunning {
		if err := boot(false); err != nil {
			return fail(err)
		}
	}
	for _, meta := range metas {
		if err := ksuGuestModInst(m, ctx, i, meta.Path); err != nil {
			return fail(kernelSUModuleInstallError(res.Installed, err))
		}
		res.Installed = append(res.Installed, meta)
	}
	if restart {
		if err := stop(); err != nil {
			return fail(kernelSUModuleInstallError(res.Installed, err))
		}
		res.Restarted = true
		if err := boot(windowed); err != nil {
			return fail(kernelSUModuleInstallError(res.Installed, err))
		}
	}
	if _, mods, err := ksuGuestStatus(m, ctx, i); err == nil {
		res.Modules = mods
	}
	if !wasRunning {
		if err := stop(); err != nil {
			return res, kernelSUModuleInstallError(res.Installed, err)
		}
		res.Stopped = true
	}
	return res, nil
}

func kernelSUModuleInstallError(installed []kernelsu.ModuleArchiveMeta, err error) error {
	if len(installed) == 0 {
		return err
	}
	ids := make([]string, 0, len(installed))
	for _, mod := range installed {
		ids = append(ids, mod.ID)
	}
	encoded, _ := json.Marshal(ids)
	return errs.WithDetail(errs.Wrap(errs.CodeOf(err), err,
		fmt.Sprintf("批量导入未完成，已写入的模块可能在下次启动生效（%s）：%s", strings.Join(ids, "、"), errs.As(err).Message)),
		"kernelsu_written_modules", string(encoded))
}

// KernelSURemoveModule uninstalls one KernelSU module by its module ID.
func (m *Manager) KernelSURemoveModule(ctx context.Context, i int, id string, restart bool) (*KernelSUModuleRemoveResult, error) {
	id = strings.TrimSpace(id)
	if !kernelsu.ModuleID.MatchString(id) {
		return nil, errs.Newf(errs.InvalidArgument, "模块 ID「%s」不合法（须以字母开头，且至少两个字符）", id)
	}
	lock, err := m.lockBridgeOperation(i)
	if err != nil {
		return nil, err
	}
	defer lock.Unlock()
	if _, err := m.kernelSUCheck(i, "module-remove"); err != nil {
		return nil, err
	}
	if err := m.installerXPendingError(i); err != nil {
		return nil, err
	}

	res := &KernelSUModuleRemoveResult{
		Index:    i,
		ID:       id,
		Modules:  []KernelSUModule{},
		Warnings: []string{},
	}
	p, wasRunning, err := ksuFindQemu(m, i)
	if err != nil {
		return nil, err
	}
	windowed := false
	if wasRunning {
		windowed, _ = qemuWindowed(p)
	}
	ours := false
	boot := func(win bool) error {
		sr, err := ksuStart(m, ctx, i, StartOptions{Window: win, bridgeLocked: true})
		ours = errs.CodeOf(err) != errs.Busy
		if err != nil {
			return err
		}
		res.Warnings = append(res.Warnings, sr.Warnings...)
		return nil
	}
	stop := func() error {
		w, err := ksuStop(m, ctx, i)
		res.Warnings = append(res.Warnings, w...)
		return err
	}
	fail := func(err error) (*KernelSUModuleRemoveResult, error) {
		if wasRunning || !ours || installerXNeedsRecovery(err) {
			return res, err
		}
		w, serr := ksuStop(m, context.WithoutCancel(ctx), i)
		res.Warnings = append(res.Warnings, w...)
		if serr == nil {
			res.Stopped = true
		}
		return res, err
	}

	if !wasRunning {
		if err := boot(false); err != nil {
			return fail(err)
		}
	}
	if err := ksuGuestModRem(m, ctx, i, id); err != nil {
		return fail(err)
	}
	if restart {
		if err := stop(); err != nil {
			return fail(err)
		}
		res.Restarted = true
		if err := boot(windowed); err != nil {
			return fail(err)
		}
	}
	if _, mods, err := ksuGuestStatus(m, ctx, i); err == nil {
		res.Modules = mods
	}
	if !wasRunning {
		if err := stop(); err != nil {
			return res, err
		}
		res.Stopped = true
	}
	return res, nil
}

// ---- Guest operations over private ADB -----------------------------------------------------------------------------

func (m *Manager) runKernelSUGuestDataCheck(ctx context.Context, i int) error {
	// Check the stock guest: the KernelSU trial boot itself can create data.
	command := "su 0 sh -c 'if [ -e /data/adb/ksu ] || [ -L /data/adb/ksu ] || [ -e /data/adb/ksud ] || [ -L /data/adb/ksud ]; then echo existing; else pm list packages " + kernelSUAppPackage + "; fi'"
	res := m.shell(ctx, i, command, kernelSUCmdTimeout)
	if res.Code != 0 {
		return errs.Newf(errs.NotReady, "无法核对实例 %d 的 KernelSU 客体数据：%s", i, tail(res.Out, 200))
	}
	for _, line := range strings.Split(res.Out, "\n") {
		if line = strings.TrimSpace(line); line == "existing" || line == "package:"+kernelSUAppPackage {
			return errs.Newf(errs.NotReady, "实例 %d 已有未受管理的 KernelSU 数据或应用", i)
		}
	}
	return nil
}

func (m *Manager) runKernelSUGuestInstall(ctx context.Context, i int, ksuDir string) error {
	serial := m.Root.Ports().Serial(i)
	sh := func(cmd string, timeout time.Duration) adb.Result { return m.shell(ctx, i, cmd, timeout) }
	if res := sh("su 0 rm -rf "+kernelSUGuestTmpDir+" && mkdir -p "+kernelSUGuestTmpDir, 0); res.Code != 0 {
		return errs.Newf(errs.LaunchFailed, "实例 %d 里建不了 %s：%s", i, kernelSUGuestTmpDir, tail(res.Out, 300))
	}
	defer sh("su 0 rm -rf "+kernelSUGuestTmpDir, 0)

	for _, name := range []string{"ksud", "KernelSU.apk", "meta-overlayfs.zip"} {
		local := filepath.Join(ksuDir, name)
		res := m.ADB.Run(ctx, adb.RunOptions{Serial: serial, Timeout: kernelSUPushTimeout, Reregister: true},
			"push", local, kernelSUGuestTmpDir+"/"+name)
		if res.Code != 0 {
			return errs.Newf(errs.LaunchFailed, "实例 %d 推送 %s 失败：%s", i, name, tail(res.Out, 300))
		}
	}

	// Install ksud and initialize /data/adb/ksu/bin/{ksud,resetprop,busybox}.
	initCmd := fmt.Sprintf("su 0 sh -c 'mkdir -p /data/adb && cp %s/ksud /data/adb/ksud && chmod 0755 /data/adb/ksud && /data/adb/ksud install'", kernelSUGuestTmpDir)
	if res := sh(initCmd, kernelSUCmdTimeout); res.Code != 0 {
		return errs.Newf(errs.LaunchFailed, "实例 %d 初始化 ksud 失败：%s", i, tail(res.Out, 300))
	}

	if _, err := m.runKernelSUKernelProbe(ctx, i); err != nil {
		return err
	}

	// Install KernelSU Manager APK.
	if res := sh(fmt.Sprintf("su 0 pm install -r %s/KernelSU.apk", kernelSUGuestTmpDir), kernelSUCmdTimeout); res.Code != 0 || !strings.Contains(res.Out, "Success") {
		return errs.Newf(errs.LaunchFailed, "实例 %d 安装 KernelSU Manager 失败：%s", i, tail(res.Out, 300))
	}

	// Install meta-overlayfs metamodule (takes effect after cold reboot).
	if res := sh(fmt.Sprintf("su 0 /data/adb/ksud module install %s/meta-overlayfs.zip", kernelSUGuestTmpDir), kernelSUCmdTimeout); res.Code != 0 {
		return errs.Newf(errs.LaunchFailed, "实例 %d 安装 meta-overlayfs 失败：%s", i, tail(res.Out, 300))
	}

	_ = sh("su 0 sync", 0)
	return nil
}

func (m *Manager) runKernelSUGuestStatus(ctx context.Context, i int) (string, []KernelSUModule, error) {
	sh := func(cmd string, timeout time.Duration) adb.Result { return m.shell(ctx, i, cmd, timeout) }
	version, err := m.runKernelSUKernelProbe(ctx, i)
	if err != nil {
		return "", nil, err
	}

	lRes := sh("su 0 /data/adb/ksud module list", kernelSUCmdTimeout)
	if lRes.Code != 0 {
		return version, nil, errs.Newf(errs.LaunchFailed, "实例 %d 读取 KernelSU 模块列表失败：%s", i, tail(lRes.Out, 300))
	}
	mods, err := parseKernelSUModuleList(lRes.Out)
	if err != nil {
		return version, nil, errs.Wrap(errs.LaunchFailed, err, fmt.Sprintf("实例 %d 解析 KernelSU 模块列表失败", i))
	}
	return version, mods, nil
}

func kernelSUProbeVersion(out string) (string, bool) {
	var version, uapi, lkm string
	for _, line := range strings.Split(out, "\n") {
		field, value, ok := strings.Cut(strings.TrimSpace(line), ":")
		if !ok {
			continue
		}
		switch field {
		case "version":
			version = strings.TrimSpace(value)
		case "uapi_version":
			uapi = strings.TrimSpace(value)
		case "lkm":
			lkm = strings.TrimSpace(value)
		}
	}
	return version, version == kernelsu.KernelVersionCode && uapi == kernelsu.KernelUAPIVersion && lkm == "true"
}

func (m *Manager) runKernelSUKernelProbe(ctx context.Context, i int) (string, error) {
	res := m.shell(ctx, i, "su 0 /data/adb/ksud debug info", kernelSUCmdTimeout)
	ver, ok := kernelSUProbeVersion(res.Out)
	if res.Code != 0 || !ok {
		return "", errs.Newf(errs.NotReady, "实例 %d 未检测到兼容的 KernelSU 内核模块：%s", i, tail(res.Out, 300))
	}
	return ver, nil
}

func (m *Manager) runKernelSUGuestPurge(ctx context.Context, i int, metaOnly bool) (bool, error) {
	// The caller has checked the cleanup record and booted the stock ramdisk.
	script := kernelSUGuestPurgeScript
	if !metaOnly {
		script += "rm -rf \"$adb/ksu\" \"$adb/ksud\" || exit 1\n"
	}
	res := m.su(ctx, i, script+"sync\n", kernelSUCmdTimeout)
	if res.Code != 0 {
		return false, errs.Newf(errs.LaunchFailed, "清理 KernelSU 客体数据失败：%s", tail(res.Out, 200))
	}
	retained := slices.Contains(strings.Fields(res.Out), "meta-overlayfs-retained")
	if metaOnly {
		return retained, nil
	}
	apk := m.shell(ctx, i, "su 0 pm uninstall "+kernelSUAppPackage, kernelSUCmdTimeout)
	if apk.Code != 0 {
		left := m.shell(ctx, i, "su 0 pm path "+kernelSUAppPackage, kernelSUCmdTimeout)
		if left.Code == 0 || strings.Contains(left.Out, "package:") {
			return retained, errs.Newf(errs.LaunchFailed, "卸载 KernelSU Manager 失败：%s", tail(apk.Out, 200))
		}
	}
	return retained, nil
}

// Only remove files from the bundled meta-overlayfs 1.3.1 installation. Check
// both module directories and the ext4 image, which may hold other modules.
const kernelSUGuestPurgeScript = `
adb=/data/adb
active=$adb/modules/meta-overlayfs
pending=$adb/modules_update/meta-overlayfs
link=$adb/metamodule

exists() { [ -e "$1" ] || [ -L "$1" ]; }

regular_file() { [ -f "$1" ] && [ ! -L "$1" ]; }

same_file() {
    regular_file "$1" || return 1
    sum=$(sha256sum "$1") || return 1
    [ "${sum%% *}" = "$2" ]
}

empty_dir() {
    [ -d "$1" ] && [ ! -L "$1" ] &&
        children=$(find "$1" -mindepth 1 -maxdepth 1 -print) && [ -z "$children" ]
}

ext4_number() {
    printf "%s\n" "$superblock" | sed -n "s/^$1:[[:space:]]*\([0-9][0-9]*\)[[:space:]]*$/\1/p"
}

ext4_hex() {
    bytes=$(od -An -v -tx1 -j "$2" -N "$3" "$1") || return 1
    printf "%s" "$bytes" | tr -d "[:space:]"
}

# Accept only directory inodes with the expected size and one inline extent.
ext4_dir_block() (
    blocks=$3
    words=$(od -An -v -tu4 -j "$2" -N 112 "$1") || exit 1
    set -- $words
    [ "$#" -eq 28 ] || exit 1
    # Little-endian inode words through i_size_high. The i_block extent
    # header has magic 0xf30a, one entry, capacity four and depth zero.
    [ "$(($1 & 61440))" -eq 16384 ] && [ "$2" -eq "$((blocks * 4096))" ] &&
        [ "$9" -eq 524288 ] && [ "${28}" -eq 0 ] &&
        [ "${11}" -eq 127754 ] && [ "${12}" -eq 4 ] &&
        [ "${14}" -eq 0 ] && [ "${15}" -eq "$blocks" ] &&
        [ "${16}" -gt 0 ] && [ "$((${16} + blocks))" -le 524288 ] || exit 1
    printf "%s\n" "${16}"
)

# The stock kernel cannot use the original KernelSU label for loop I/O.
# Read only the known 2 GiB layout created by Android 14 meta-overlayfs.
empty_bundled_ext4() (
    image=$1
    [ "$(ext4_number "Free inodes")" = 131061 ] || exit 1
    # Inode table pointer in group descriptor zero (block 1, byte 8).
    table=$(od -An -v -tu4 -j 4104 -N 4 "$image") || exit 1
    set -- $table
    [ "$#" -eq 1 ] && [ "$1" -gt 0 ] && [ "$1" -lt 32768 ] || exit 1
    table=$(($1 * 4096))
    # Inodes 2 (root) and 11 (lost+found), with 256 bytes per inode.
    root_block=$(ext4_dir_block "$image" "$((table + 256))" 1) || exit 1
    found_block=$(ext4_dir_block "$image" "$((table + 2560))" 4) || exit 1

    # The root block contains only ".", "..", and inode 11 named "lost+found".
    # The final record spans the rest of the block.
    dot=020000000c0001022e000000
    dotdot=020000000c0002022e2e0000
    found=0b000000e80f0a026c6f73742b666f756e64
    [ "$(ext4_hex "$image" "$((root_block * 4096))" 42)" = "$dot$dotdot$found" ] || exit 1

    # In lost+found, ".." spans the rest of the first block. Each other
    # block is a single free record (inode zero, record length 4096).
    found_dots=0b0000000c0001022e00000002000000f40f02022e2e
    [ "$(ext4_hex "$image" "$((found_block * 4096))" 22)" = "$found_dots" ] || exit 1
    for offset in 1 2 3; do
        [ "$(ext4_hex "$image" "$(((found_block + offset) * 4096))" 8)" = 0000000000100000 ] || exit 1
    done
)

empty_image() (
    regular_file "$1" || exit 1
    identity=$(stat -c "%d:%i:%s:%y:%z" "$1") || exit 1
    # A read-only mount can expose an incomplete directory tree if recovery is pending.
    superblock=$(LC_ALL=C tune2fs -l "$1") || exit 1
    printf "%s\n" "$superblock" | grep -Eq "^Filesystem state:[[:space:]]+clean$" || exit 1
    features=$(printf "%s\n" "$superblock" | grep "^Filesystem features:") || exit 1
    case " $features " in
        *" needs_recovery "*) exit 1 ;;
    esac
    LC_ALL=C e2fsck -f -n "$1" >/dev/null 2>&1 || exit 1
    bundled_features="ext_attr dir_index filetype extent sparse_super large_file huge_file uninit_bg dir_nlink extra_isize"
    if printf "%s\n" "$features" | grep -Eq "^Filesystem features:[[:space:]]+$bundled_features[[:space:]]*$" &&
        [ "$(ext4_number "First block")" = 0 ] && [ "$(ext4_number "Block size")" = 4096 ] &&
        [ "$(ext4_number "Blocks per group")" = 32768 ] && [ "$(ext4_number "Inode size")" = 256 ] &&
        [ "$(ext4_number "First inode")" = 11 ] && [ "$(ext4_number "Inode count")" = 131072 ] &&
        [ "$(ext4_number "Block count")" = 524288 ] && [ "$(stat -c "%s" "$1")" = 2147483648 ]; then
        attached=$(losetup -j "$1") && [ -z "$attached" ] || exit 1
        verified_empty=
        empty_bundled_ext4 "$1" && verified_empty=1
        regular_file "$1" && [ "$(stat -c "%d:%i:%s:%y:%z" "$1")" = "$identity" ] || exit 1
        if [ -n "$verified_empty" ]; then
            exit 0
        fi
        # The byte check recognizes one layout. Try the regular read-only mount
        # when the image stayed unchanged but its layout did not match.
    fi
    probe=$(mktemp -d "$adb/.modavd-meta.XXXXXX") || exit 1
    loop=
    mounted=
    cleanup_image() {
        if [ -n "$mounted" ]; then
            # Keep the loop attachment so both mount outcomes use the same teardown.
            umount -D "$probe" || return 1
            mounted=
        fi
        if [ -n "$loop" ]; then
            losetup -d "$loop" || return 1
            loop=
        fi
    }
    trap "cleanup_image; rmdir \"\$probe\"" EXIT
    trap "exit 1" HUP INT TERM
    # Toybox mount can leave its implicit loop device attached if mounting fails.
    # Own the attachment explicitly so the backing file cannot pin /data at shutdown.
    loop=$(losetup -f -r -s "$1") && [ -n "$loop" ] || exit 1
    # noload prevents journal replay, even for a read-only ext4 mount.
    mount -t ext4 -o ro,noload,nodev,nosuid,noexec "$loop" "$probe" || exit 1
    mounted=1
    # mke2fs leaves an empty lost+found directory in a new image.
    unexpected=$(find "$probe" -mindepth 1 -maxdepth 1 ! -name lost+found -print) || exit 1
    [ -z "$unexpected" ] || exit 1
    if exists "$probe/lost+found"; then
        empty_dir "$probe/lost+found" || exit 1
    fi
    cleanup_image
)

bundled_meta() {
    [ -d "$1" ] && [ ! -L "$1" ] && ls -A "$1" >/dev/null || return 1
    same_file "$1/module.prop" 9c24bd27e1efd6d8568ab795b1787141185f9951794317d8338fbe8f38ee46d3 || return 1
    for path in "$1"/* "$1"/.[!.]* "$1"/..?*; do
        exists "$path" || continue
        case "${path##*/}" in
            module.prop) continue ;;
            meta-overlayfs) digest=4ff9a64aaff1095ee172bd16189b8ffb37cacf522523edebadd191547ef125b6 ;;
            metainstall.sh) digest=faadbf01b84638d3d11f806d4ede5fac421192d8f4d31d8c17e279cc62aa2dc3 ;;
            metamount.sh) digest=67ce384984fb43a8e17aad77c497891f9b2b17b2ba8601677b23be759be48a1d ;;
            metauninstall.sh) digest=833e1299a4ff3ae2f2c629e0f8cebf9f54026c2efe8d9614e51a4fe64c472e3a ;;
            post-mount.sh) digest=d27f99f18f674f8f3d6ccaf3806321ac18264318d5b20e53397fb9103dce2773 ;;
            uninstall.sh) digest=f8d62ca9523bb73216fa7d812f3bc07f4444f39f33bcb3c2b1bf00d65ef980ad ;;
            customize.sh) digest=9524097461a391997df79b699c14afbcac4be6ce73bcfe6f27e6532d4cc1f147 ;;
            update|disable|remove) regular_file "$path" && [ ! -s "$path" ] || return 1; continue ;;
            mnt) empty_dir "$path" || return 1; continue ;;
            modules.img) empty_image "$path" || return 1; continue ;;
            *) return 1 ;;
        esac
        same_file "$path" "$digest" || return 1
    done
}

remove_bundled_meta() {
    if exists "$1/mnt"; then
        rmdir "$1/mnt" || return 1
    fi
    # Only names approved by bundled_meta may be removed, even if the directory changes.
    rm -f "$1/meta-overlayfs" "$1/metainstall.sh" "$1/metamount.sh" "$1/metauninstall.sh" \
        "$1/post-mount.sh" "$1/uninstall.sh" "$1/customize.sh" "$1/update" "$1/disable" "$1/remove" \
        "$1/modules.img" "$1/module.prop" && rmdir "$1"
}

clean_meta() {
    for parent in "$adb/modules" "$adb/modules_update"; do
        if exists "$parent"; then
            [ -d "$parent" ] && [ ! -L "$parent" ] && ls -A "$parent" >/dev/null || return 2
        fi
    done

    target=
    if [ -L "$link" ]; then
        target=$(readlink "$link") || return 2
    fi
    if ! exists "$active" && ! exists "$pending" && [ "$target" != "$active" ]; then
        return 0
    fi

    for parent in "$adb/modules" "$adb/modules_update"; do
        for entry in "$parent"/* "$parent"/.[!.]* "$parent"/..?*; do
            if exists "$entry" && [ "$entry" != "$parent/meta-overlayfs" ]; then
                return 2
            fi
        done
    done

    # Refuse unexpected mounts on the parents and below either module directory.
    if grep -Eq " /data/adb(/(modules|modules_update)(/meta-overlayfs(/[^ ]*)?)?)? " /proc/self/mountinfo; then
        return 2
    elif [ "$?" -ne 1 ]; then
        return 1
    fi
    for dir in "$active" "$pending"; do
        if exists "$dir"; then
            bundled_meta "$dir" || return 2
        fi
    done
    for dir in "$active" "$pending"; do
        if exists "$dir"; then
            remove_bundled_meta "$dir" || return 1
        fi
    done
    if [ "$target" = "$active" ]; then
        rm "$link" || return 1
    fi
}

if [ -L "$adb" ] || { exists "$adb" && [ ! -d "$adb" ]; }; then
    exit 1
fi
clean_meta
case $? in
    0)
        for parent in "$adb/modules" "$adb/modules_update"; do
            if [ -d "$parent" ] && [ ! -L "$parent" ]; then
                # A shared parent is only removed while empty.
                rmdir "$parent" 2>/dev/null || :
            fi
        done
        ;;
    2) echo meta-overlayfs-retained ;;
    *) exit 1 ;;
esac
`

func (m *Manager) runKernelSUGuestModuleInstall(ctx context.Context, i int, localZip string) error {
	serial := m.Root.Ports().Serial(i)
	sh := func(cmd string, timeout time.Duration) adb.Result { return m.shell(ctx, i, cmd, timeout) }
	if res := sh("su 0 mkdir -p "+kernelSUGuestTmpDir, 0); res.Code != 0 {
		return errs.Newf(errs.LaunchFailed, "实例 %d 里建不了 %s：%s", i, kernelSUGuestTmpDir, tail(res.Out, 300))
	}
	remote := kernelSUGuestTmpDir + "/module.zip"
	defer sh("su 0 rm -f "+remote, 0)

	if res := m.ADB.Run(ctx, adb.RunOptions{Serial: serial, Timeout: kernelSUPushTimeout, Reregister: true},
		"push", localZip, remote); res.Code != 0 {
		return errs.Newf(errs.LaunchFailed, "实例 %d 推送模块 %s 失败：%s", i, filepath.Base(localZip), tail(res.Out, 300))
	}
	if res := sh("su 0 /data/adb/ksud module install "+remote, kernelSUCmdTimeout); res.Code != 0 {
		return errs.Newf(errs.LaunchFailed, "实例 %d 安装模块 %s 失败：%s", i, filepath.Base(localZip), tail(res.Out, 300))
	}
	_ = sh("su 0 sync", 0)
	return nil
}

func (m *Manager) runKernelSUGuestModuleRemove(ctx context.Context, i int, id string) error {
	sh := func(cmd string, timeout time.Duration) adb.Result { return m.shell(ctx, i, cmd, timeout) }
	if res := sh("su 0 /data/adb/ksud module uninstall "+id, kernelSUCmdTimeout); res.Code != 0 {
		return errs.Newf(errs.LaunchFailed, "实例 %d 卸载模块 %s 失败：%s", i, id, tail(res.Out, 300))
	}
	_ = sh("su 0 sync", 0)
	return nil
}

func parseKernelSUModuleList(raw string) ([]KernelSUModule, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return []KernelSUModule{}, nil
	}
	// ksud may print warnings before the JSON array; find the JSON array slice.
	start := strings.IndexByte(s, '[')
	end := strings.LastIndexByte(s, ']')
	if start < 0 || end < start {
		return nil, fmt.Errorf("未找到 JSON 模块列表: %s", tail(s, 200))
	}
	var items []rawKSUModule
	if err := json.Unmarshal([]byte(s[start:end+1]), &items); err != nil {
		return nil, err
	}
	out := make([]KernelSUModule, 0, len(items))
	for _, it := range items {
		out = append(out, KernelSUModule{
			ID:          it.ID,
			Name:        it.Name,
			Version:     it.Version,
			VersionCode: it.VersionCode,
			Author:      it.Author,
			Description: it.Description,
			Enabled:     bool(it.Enabled),
			Update:      bool(it.Update),
			Remove:      bool(it.Remove),
			Metamodule:  bool(it.Metamodule),
		})
	}
	slices.SortFunc(out, func(a, b KernelSUModule) int {
		return strings.Compare(a.ID, b.ID)
	})
	return out, nil
}

func copyFileBytes(src, dst string) error {
	data, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	return os.WriteFile(dst, data, 0o644)
}
