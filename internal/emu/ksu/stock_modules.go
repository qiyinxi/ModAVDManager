package ksu

import (
	"context"
	"errors"
	"os"
	"strings"
	"time"

	"modavd/internal/avd"
	"modavd/internal/emu/contract"
	"modavd/internal/emu/guestfix"
	"modavd/internal/engine"
	"modavd/internal/errs"
	"modavd/internal/host"
	"modavd/internal/instsettings"
	"modavd/internal/kernelsu"
)

// Profiles, custom names and linker aliases still require explicit opt-in.
// Automatic KernelSU is limited to a verified Digitalis launch.
func stockKernelSUOptIn(in *avd.Instance, settings instsettings.Settings) bool {
	return stockKernelSUAllowed(in, settings) && settings.Source(instsettings.KeyNextKernelSU) == instsettings.File
}

func stockKernelSUAllowed(in *avd.Instance, settings instsettings.Settings) bool {
	return in.NextPlay() && in.Engine.Runtime().Process == engine.LinuxNextProcess &&
		!settings.Unreadable() && !settings.Invalid(instsettings.KeyNextKernelSU) && settings.NextKernelSU == "on"
}

// StockModules is the set of optional modules selected for a Linux Next boot.
type StockModules struct {
	bundle                     *digitalisBundle
	autoDigitalis              bool
	Restarted                  bool // this start has already used its setup restart
	Profile, Digitalis, Linker bool // Profile: the device model, the CPU and GPU names or both
}

func (m StockModules) Any() bool { return m.Profile || m.Digitalis || m.Linker }

func (m StockModules) DigitalisDigest() string {
	if m.bundle == nil {
		return ""
	}
	return m.bundle.Digest
}

// SelectStockModules selects candidates. PlanStockModules checks local files
// before either the ramdisk or the Digitalis boot argument can be used.
func SelectStockModules(in *avd.Instance, settings instsettings.Settings) StockModules {
	var m StockModules
	if !stockKernelSUAllowed(in, settings) {
		return m
	}
	if stockKernelSUOptIn(in, settings) {
		_, profile := avd.LookupDeviceProfile(in.DeviceProfile())
		m.Profile = profile || in.DeviceNames().HasValues()
		m.Linker = settings.NextLinkerAlias && !settings.Invalid(instsettings.KeyNextLinkerAlias) &&
			settings.Source(instsettings.KeyNextLinkerAlias) == instsettings.File && guestfix.LinkerApplies(in)
	}
	abi := in.Config.Value("abi.type")
	if (abi == "" || abi == "x86_64") && in.NextBridge == "" &&
		!settings.Invalid(instsettings.KeyNextTranslator) && settings.NextTranslator == "digitalis" {
		m.Digitalis = true
		m.autoDigitalis = settings.Source(instsettings.KeyNextTranslator) == instsettings.Auto
	}
	return m
}

const DigitalisAdvice = "请检查 engine-next/digitalis 下的组件，或将 next_translator 改为 google 后冷启动"

// PlanStockModules drops an unavailable automatic translator without dropping
// another module or hiding its KernelSU errors.
func (s Service) PlanStockModules(in *avd.Instance, settings instsettings.Settings) (StockModules, string, error) {
	m := SelectStockModules(in, settings)
	if !m.Digitalis && settings.Source(instsettings.KeyNextTranslator) == instsettings.File && settings.NextTranslator == "digitalis" {
		s.Log.Warnf("实例 %d 未启用 Digitalis，请检查 Google Play 镜像和 KernelSU 设置", in.Index)
	}
	if m.Digitalis {
		if _, err := m.CheckDigitalis(s.Root); err != nil {
			if !m.autoDigitalis {
				return StockModules{}, "", errs.WrapCause(errs.NotReady, err, "Digitalis 组件未通过校验：%s").WithAdvice(DigitalisAdvice)
			}
			if errors.Is(err, os.ErrNotExist) {
				s.Log.Infof("实例 %d 未安装完整的 Digitalis 组件，本次使用 Google 转译", in.Index)
			} else {
				s.Log.Warnf("实例 %d 本次使用 Google 转译：%v", in.Index, err)
			}
			m.Digitalis, m.autoDigitalis = false, false
		}
	}
	if !m.Any() {
		return m, "", nil
	}
	if s.kernelSUCrashesWithIBT(in.Index) {
		if !stockKernelSUOptIn(in, settings) {
			s.Log.Warnf("实例 %d 本次不加载 KernelSU，使用 Google 转译：这台电脑会给安卓开启处理器的 IBT 防护，当前的 KernelSU 模块遇到它会让安卓反复重启", in.Index)
			return StockModules{}, "", nil
		}
		s.Log.Warnf("实例 %d 按 next_kernelsu = \"on\" 加载 KernelSU，但这台电脑会给安卓开启处理器的 IBT 防护，当前的模块遇到它会让安卓反复重启。开不了机时请把 next_kernelsu 改为 auto 或 off 后冷启动", in.Index)
	}
	ramdisk, err := s.NextRamdisk()
	if err != nil && m.autoDigitalis && !m.Profile && !m.Linker {
		s.Log.Warnf("实例 %d 本次使用 Google 转译：%v", in.Index, err)
		return StockModules{}, "", nil
	}
	return m, ramdisk, err
}

// guestIBT is host.KVMGuestIBT (a variable for the tests).
var guestIBT = host.KVMGuestIBT

// kernelSUCrashesWithIBT reports whether loading the pinned KernelSU module would panic the guest: the module calls
// what IBT refuses, and KVM gives the guest IBT. Without an answer KernelSU loads as before. The emulator opens the
// same /dev/kvm, so there is hardly a boot to protect then, and older kernels must not lose KernelSU over a guess.
func (s Service) kernelSUCrashesWithIBT(i int) bool {
	profile, _, err := s.NextKernelSU()
	if err != nil || !profile.CrashesWithIBT() {
		return false // NextRamdisk reports the error
	}
	ibt, err := guestIBT()
	if err != nil {
		s.Log.Infof("实例 %d 没能向 KVM 查询 IBT 防护，照常加载 KernelSU：%v", i, err)
	}
	return ibt
}

// PrepareStockModules stages selected modules together. An automatic
// translator that did not check out gets one cold boot without its request.
func (s Service) PrepareStockModules(ctx context.Context, in *avd.Instance, modules StockModules) (string, error) {
	if err := contract.CtxErr(ctx); err != nil {
		return "", err
	}
	profile, dir, err := s.NextKernelSU()
	if err != nil {
		if modules.autoDigitalis && !modules.Profile && !modules.Linker {
			s.Log.Warnf("实例 %d 将重启并改用 Google 转译：%v", in.Index, err)
			return StockFallbackReason, nil
		}
		return "", err
	}
	guest := s.linkerIO(ctx, in).GuestIO
	trace := s.traceOf(ctx)
	var reason string
	if modules.Digitalis {
		s.warnCustomDigitalis(in.Index, modules.bundle)
		restart, err := modules.bundle.ensureDigitalis(guest, profile, dir, trace)
		if canceled := contract.CtxErr(ctx); canceled != nil {
			return "", canceled
		}
		if restart && modules.Restarted && modules.autoDigitalis {
			err = errors.New("重启后 Digitalis 模块仍未生效")
		}
		switch {
		case err != nil && modules.autoDigitalis:
			s.Log.Warnf("实例 %d 将重启并改用 Google 转译：%v", in.Index, err)
			reason = StockFallbackReason
		case err != nil:
			e := errs.WrapCause(errs.LaunchFailed, err, "Digitalis 转译组件未能就绪：%s")
			if e.Advice == "" {
				e.Advice = DigitalisAdvice
			} else if !strings.Contains(e.Advice, "next_translator") {
				fallback := "或将 next_translator 改为 google 后冷启动"
				e.Advice += "；" + fallback
			}
			return "", e
		case restart:
			reason = digitalisRestartReason
		default:
			s.Log.Infof("实例 %d 已在 zygote64 中验证 Digitalis %s", in.Index, modules.bundle.Version)
		}
	}
	if modules.Linker {
		restart, err := s.EnsureStockLinker(ctx, in)
		if err != nil {
			e := errs.WrapCause(errs.LaunchFailed, err, "新引擎未能应用所选的程序兼容性设置：%s")
			if e.Advice == "" {
				e.Advice = "请将 next_linker_alias 设为 false 后冷启动"
			} else {
				fallback := "或将 next_linker_alias 设为 false 后冷启动"
				e.Advice += "；" + fallback
			}
			return "", errs.WithBootResult(e, errs.BootResultKernelSUSetupFailed)
		}
		if !restart {
			s.Log.Infof("实例 %d 已在 zygote64 中验证 linker64 符号别名", in.Index)
		} else if reason == "" {
			reason = linkerRestartReason
		}
	}
	if !modules.Profile {
		return reason, nil
	}
	selected, ok := avd.LookupDeviceProfile(in.DeviceProfile())
	names := in.DeviceNames()
	for _, module := range []struct {
		enabled bool
		ensure  func(GuestIO, kernelsu.Profile, string, Trace) (bool, error)
	}{{ok, func(g GuestIO, p kernelsu.Profile, dir string, trace Trace) (bool, error) {
		return EnsureStockProfile(g, p, dir, trace, selected.ID)
	}}, {names.HasValues(), EnsureDeviceNames}} {
		if !module.enabled {
			continue
		}
		staged, err := module.ensure(guest, profile, dir, trace)
		if err != nil {
			return "", errs.WithBootResult(
				errs.WrapCause(errs.LaunchFailed, err, "新引擎未能完成 KernelSU 初始化：%s"),
				errs.BootResultKernelSUSetupFailed)
		}
		if staged && reason == "" {
			reason = profileRestartReason
		}
	}
	if reason != "" {
		return reason, nil
	}
	if name := s.missingBootName(ctx, in); name != "" {
		return "", errs.WithBootResult(errs.Newf(errs.LaunchFailed, "实例 %d 未应用 CPU 或 GPU 名称（%s），请检查 KernelSU 和 ANGLE，或清空名称后冷启动", in.Index, name), errs.BootResultKernelSUSetupFailed)
	}
	if ok && !s.bootModelMatches(ctx, in, selected) {
		return "", errs.WithBootResult(
			errs.Newf(errs.LaunchFailed, "实例 %d：Android 未应用所选机型 %s，请检查 KernelSU 或恢复默认后冷启动", in.Index, in.DeviceProfile()),
			errs.BootResultKernelSUSetupFailed)
	}
	return reason, nil
}

const profileRestartReason = "linux-device-profile"
const linkerRestartReason = "linux-linker-alias"
const digitalisRestartReason = "linux-digitalis"
const StockFallbackReason = "linux-digitalis-fallback"

// IsStockRestart identifies cold restarts that need a launcher port handoff.
func IsStockRestart(reason string) bool {
	return reason == profileRestartReason || reason == digitalisRestartReason || reason == linkerRestartReason || reason == StockFallbackReason
}

// WaitStockRestartPorts lets the Preview launcher release the console after QEMU exits.
// The regular launch preflight handles ports still in use after the grace period.
func WaitStockRestartPorts(ctx context.Context, console int, busy func([]int) ([]int, error)) error {
	ports := []int{console, console + 1, console + 2}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if err := contract.CtxErr(ctx); err != nil {
			return err
		}
		occupied, err := busy(ports)
		if err != nil || len(occupied) == 0 {
			return err
		}
		select {
		case <-ctx.Done():
			return contract.CtxErr(ctx)
		case <-time.After(100 * time.Millisecond):
		}
	}
	return nil
}
