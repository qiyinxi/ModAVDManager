package cli

import (
	"fmt"
	"io"
	"strings"
	"time"

	"modavd/internal/components"
	"modavd/internal/emu"
	"modavd/internal/errs"
)

// importKernelSU is components.ImportKernelSU (a variable for tests).
var importKernelSU = components.ImportKernelSU

func runImportKernelSU(c *cmdCtx) (any, error) {
	var given []string
	for _, f := range fetchFlags {
		if c.inv.isSet(f.name) {
			given = append(given, "--"+f.name)
		}
	}
	if len(given) > 0 {
		return nil, errs.Newf(errs.Usage, "%s 只用于 components fetch", strings.Join(given, "、")).
			WithAdvice(findCommand("components").usageAdvice())
	}
	paths := c.inv.pos[1:]
	if len(paths) == 0 {
		return nil, errs.New(errs.Usage, "components import-ksu 要给出 KernelSU 组件文件或文件夹（kernelsu.ko、ksuinit、ksud、KernelSU.apk、meta-overlayfs.zip）").
			WithAdvice(findCommand("components").usageAdvice())
	}
	files, err := components.KernelSUImportFiles(paths)
	if err != nil {
		return nil, err
	}
	r, err := c.deps.resolveRoot(c.inv.root)
	if err != nil {
		return nil, err
	}
	var last time.Time
	o := components.Options{Log: c.log, KernelSULKMSHA256: c.inv.strOpt("lkm-sha256"), Progress: func(p components.Progress) {
		if !p.Final && !last.IsZero() && time.Since(last) < 2*time.Second {
			return
		}
		last = time.Now()
		c.log.Infof("%s", p.Message)
	}}
	return importKernelSU(c.ctx, r, files, o)
}

func kernelSUStateLine(s components.KernelSUStatus) string {
	if !s.InstallSupported {
		return "KernelSU 仅支持 Windows x86_64 实例"
	}
	if s.Ready {
		line := "✓ KernelSU"
		if s.Version != "" {
			line += " " + s.Version
		}
		if s.KernelVersion != "" {
			line += fmt.Sprintf("（内核 %s，可选）", s.KernelVersion)
		} else {
			line += "（可选）"
		}
		switch s.Source {
		case components.KernelSUFromDownload:
			line += "，下载的"
		case components.KernelSUFromImport:
			line += "，导入的"
		default:
			line += "，模块来源未知"
		}
		switch s.LKMVerification {
		case components.KernelSUVerifiedOfficial:
			line += "，模块匹配正式发布的校验值"
		case components.KernelSUVerifiedTrusted:
			line += "，模块仅按本地记录的校验值核对"
		}
		return line
	}
	var missing []string
	for _, f := range s.Files {
		if !f.Present {
			missing = append(missing, f.Name)
		}
	}
	state := " 未安装"
	switch {
	case len(missing) == 0:
		state = " 不全，source.properties 不对"
	case len(missing) < len(s.Files):
		state = " 不全，缺 " + strings.Join(missing, "、")
	}
	if s.DownloadAvailable {
		return "✗ KernelSU" + state + "（可选；用 components fetch --kernelsu 或 components import-ksu <文件或文件夹> 补全）"
	}
	return "✗ KernelSU" + state + "（可选；用 components import-ksu <文件或文件夹> 导入）"
}

func formatImportKernelSU(w io.Writer, r *components.KernelSUImportResult) {
	if r.Skipped {
		if r.From == components.KernelSUFromDownload {
			fmt.Fprintln(w, "KernelSU 的正式组件已齐全，无需下载")
		} else {
			fmt.Fprintln(w, "KernelSU 的五个文件已经齐全、校验无误，没有改动（给的文件也核对过了）")
		}
		return
	}
	if r.From == components.KernelSUFromDownload {
		fmt.Fprintf(w, "已下载并校验 KernelSU 组件：%s\n", r.Status.Dir)
	} else {
		fmt.Fprintf(w, "已导入 KernelSU 组件：%s\n", r.Status.Dir)
	}
	if r.Status.LKMVerMagic != "" {
		fmt.Fprintf(w, "  内核模块 vermagic：%s\n", r.Status.LKMVerMagic)
	}
	if len(r.Kept) > 0 {
		fmt.Fprintf(w, "  原来就有、校验无误留下的：%s\n", strings.Join(r.Kept, "、"))
	}
	if r.SetAside != "" {
		fmt.Fprintf(w, "  原有的目录改名为 %s，确认没用后可以自己删掉\n", r.SetAside)
	}
	fmt.Fprintln(w, "给实例启用：modavd ksu <实例编号> install")
}

// KernelSUModulesResult is the JSON envelope payload for `modavd ksu <i> modules`.
type KernelSUModulesResult struct {
	Index   int                  `json:"index"`
	Modules []emu.KernelSUModule `json:"modules"`
}

func runKernelSU(c *cmdCtx) (any, error) {
	i, err := parseIndex(c.inv.pos[0])
	if err != nil {
		return nil, err
	}
	action := strings.ToLower(c.inv.pos[1])
	purge := c.inv.boolOpt("purge")
	yes := c.inv.boolOpt("yes")
	if yes && (action != "uninstall" || !purge) {
		return nil, errs.New(errs.Usage, "--yes 只用于 ksu <i> uninstall --purge")
	}
	if action == "uninstall" && purge && !yes {
		return nil, errs.New(errs.Usage, "清理 KernelSU 客体数据需要 --yes 确认")
	}
	noReboot := c.inv.boolOpt("no-reboot")

	switch action {
	case "install", "uninstall", "status":
		if len(c.inv.pos) > 2 {
			return nil, errs.Newf(errs.Usage, "ksu %s 不接受多余参数", action).WithAdvice(findCommand("ksu").usageAdvice())
		}
		if noReboot {
			return nil, errs.New(errs.Usage, "--no-reboot 只用于 ksu <i> module install / remove").WithAdvice(findCommand("ksu").usageAdvice())
		}
		if purge && action != "uninstall" {
			return nil, errs.New(errs.Usage, "--purge 只用于 ksu <i> uninstall").WithAdvice(findCommand("ksu").usageAdvice())
		}
		m, err := c.mgr()
		if err != nil {
			return nil, err
		}
		return m.KernelSU(c.ctx, i, action, purge)

	case "modules":
		if len(c.inv.pos) > 2 {
			return nil, errs.New(errs.Usage, "ksu modules 不接受多余参数").WithAdvice(findCommand("ksu").usageAdvice())
		}
		if purge || noReboot {
			return nil, errs.New(errs.Usage, "ksu modules 不接受 --purge 或 --no-reboot").WithAdvice(findCommand("ksu").usageAdvice())
		}
		m, err := c.mgr()
		if err != nil {
			return nil, err
		}
		mods, err := m.KernelSUModules(c.ctx, i)
		if err != nil {
			return nil, err
		}
		return &KernelSUModulesResult{Index: i, Modules: mods}, nil

	case "module":
		if purge {
			return nil, errs.New(errs.Usage, "--purge 只用于 ksu <i> uninstall").WithAdvice(findCommand("ksu").usageAdvice())
		}
		if len(c.inv.pos) < 3 {
			return nil, errs.New(errs.Usage, "ksu <i> module 后面需要 install 或 remove").WithAdvice(findCommand("ksu").usageAdvice())
		}
		sub := strings.ToLower(c.inv.pos[2])
		switch sub {
		case "install":
			zips := c.inv.pos[3:]
			if len(zips) == 0 {
				return nil, errs.New(errs.Usage, "请至少给出一个模块 .zip 路径").WithAdvice(findCommand("ksu").usageAdvice())
			}
			m, err := c.mgr()
			if err != nil {
				return nil, err
			}
			return m.KernelSUInstallModules(c.ctx, i, zips, !noReboot)
		case "remove":
			if len(c.inv.pos) != 4 {
				return nil, errs.New(errs.Usage, "ksu <i> module remove 需要且只需要一个模块 ID").WithAdvice(findCommand("ksu").usageAdvice())
			}
			m, err := c.mgr()
			if err != nil {
				return nil, err
			}
			return m.KernelSURemoveModule(c.ctx, i, c.inv.pos[3], !noReboot)
		default:
			return nil, errs.Newf(errs.Usage, "ksu <i> module 只支持 install 或 remove，收到「%s」", c.inv.pos[2]).
				WithAdvice(findCommand("ksu").usageAdvice())
		}
	default:
		return nil, errs.Newf(errs.Usage, "第二个参数只能是 install、uninstall、status、modules 或 module，收到「%s」", c.inv.pos[1]).
			WithAdvice(findCommand("ksu").usageAdvice())
	}
}

func humanKernelSU(w io.Writer, data any) {
	switch r := data.(type) {
	case *emu.KernelSUResult:
		formatKernelSUResult(w, r)
	case *KernelSUModulesResult:
		formatKernelSUModules(w, r.Index, r.Modules)
	case *emu.KernelSUModuleInstallResult:
		fmt.Fprintf(w, "实例 %d 已刷入 %d 个 KernelSU 模块：\n", r.Index, len(r.Installed))
		for _, m := range r.Installed {
			label := m.ID
			if m.Name != "" {
				label = fmt.Sprintf("%s（%s %s）", m.Name, m.ID, m.Version)
			}
			fmt.Fprintf(w, "  - %s\n", label)
		}
		if r.Restarted {
			fmt.Fprintln(w, "已完成冷启动，模块已生效")
		} else {
			fmt.Fprintln(w, "未重启实例；下次冷启动后生效")
		}
		if r.Stopped {
			fmt.Fprintln(w, "实例原来是关着的，做完后已关机")
		}
		writeWarnings(w, r.Warnings)
	case *emu.KernelSUModuleRemoveResult:
		fmt.Fprintf(w, "实例 %d 已卸载 KernelSU 模块：%s\n", r.Index, r.ID)
		if r.Restarted {
			fmt.Fprintln(w, "已完成冷启动")
		}
		if r.Stopped {
			fmt.Fprintln(w, "实例原来是关着的，做完后已关机")
		}
		writeWarnings(w, r.Warnings)
	}
}

func formatKernelSUResult(w io.Writer, r *emu.KernelSUResult) {
	switch r.Action {
	case "install":
		fmt.Fprintf(w, "实例 %d 已启用 KernelSU", r.Index)
		if r.Version != "" {
			fmt.Fprintf(w, "（%s）", r.Version)
		}
		fmt.Fprintln(w)
		if r.Installed {
			// ModAVD/ModAVD#309, #311: said after every successful install, not warnings of this run (--json unchanged)
			fmt.Fprintln(w, "已知问题：启用 KernelSU 的实例每次关机会多等几秒，下次开机会多做一遍磁盘检查；原因还在查，见 https://github.com/ModAVD/ModAVD/issues/309")
			fmt.Fprintln(w, "已知问题：启用 KernelSU 后系统调用会变慢，这台实例的性能会比不启用时低一些，见 https://github.com/ModAVD/ModAVD/issues/311")
		}
	case "uninstall":
		fmt.Fprintf(w, "实例 %d 已移除 KernelSU\n", r.Index)
	default:
		if r.Installed {
			fmt.Fprintf(w, "实例 %d 的 KernelSU：已启用", r.Index)
			if r.Version != "" {
				fmt.Fprintf(w, "（%s）", r.Version)
			}
			fmt.Fprintln(w)
		} else {
			fmt.Fprintf(w, "实例 %d 的 KernelSU：未启用\n", r.Index)
		}
	}
	if len(r.Modules) > 0 {
		formatKernelSUModules(w, r.Index, r.Modules)
	}
	if r.Stopped {
		fmt.Fprintln(w, "实例原来是关着的，做完后已关机")
	}
	writeWarnings(w, r.Warnings)
}

func formatKernelSUModules(w io.Writer, i int, mods []emu.KernelSUModule) {
	if len(mods) == 0 {
		fmt.Fprintf(w, "实例 %d 没有已安装的 KernelSU 模块\n", i)
		return
	}
	fmt.Fprintf(w, "实例 %d 的 KernelSU 模块（%d 个）：\n", i, len(mods))
	for _, m := range mods {
		mark := "✓"
		if !m.Enabled {
			mark = "✗"
		}
		fmt.Fprintf(w, "  %s %s（%s %s）\n", mark, m.Name, m.ID, m.Version)
	}
}

func exitKernelSU(data any, json bool) int {
	r, ok := data.(*emu.KernelSUResult)
	if json || !ok {
		return 0
	}
	if r.Action == "install" && !r.Installed || r.Action == "uninstall" && r.State != "absent" {
		return 1
	}
	return 0
}
