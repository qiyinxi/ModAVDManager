# KernelSU 启用与模块

负责经典引擎的 KernelSU 安装、卸载、ramdisk 证明与回退，以及 Next 引擎的 KernelSU 模块构建、库/桥接载荷准备与启动前部署。

## 入口与文件

- [service.go](service.go) / [helpers.go](helpers.go)：`Service` 依赖注入定义与通用辅助函数。
- [kernelsu.go](kernelsu.go) / [kernelsu_proof.go](kernelsu_proof.go)：经典引擎 KernelSU 的启用、清除及 ramdisk 证明校验。
- [kernelsu_next.go](kernelsu_next.go) / [kernelsu_next_bridge.go](kernelsu_next_bridge.go) / [kernelsu_next_libs.go](kernelsu_next_libs.go) / [kernelsu_next_bridge.sh](kernelsu_next_bridge.sh) / [minitouch.go](minitouch.go) / [wifi.go](wifi.go)：Next 引擎模块构建、执行桥脚本、主屏触控 SELinux 策略、用第二块网卡建 Wi-Fi 与原生库载荷管理。
- [digitalis.go](digitalis.go) / [digitalis_guest.go](digitalis_guest.go)：加载 Digitalis 时计算 `SHA256SUMS` 本身的 SHA-256，并逐项核对载荷。摘要与整包清单中对应文件的哈希一致时使用清单版本，否则 Windows 自动模式按组件无效退回 Google，不记录运行失败。两平台只有显式选择 Digitalis 才允许使用通过核验的自定义组件，标为 `custom` 并警告。Linux 仅在没有整包清单或清单未列出 Digitalis 时允许自动选择已知摘要的官方 v1.2.5。Linux 优先核对待装模块，没有待装模块时核对已装模块。若 `payload/SHA256SUMS` 的摘要不同，重新暂存并冷启动一次。Linux 可选模块的启动参数、安装脚本和开机后核验共用本轮加载结果。[digitalis_play.go](digitalis_play.go) / [digitalis_play_postfs.sh](digitalis_play_postfs.sh)：Windows 的模块、挂载和开机后探测。
- [translator.go](translator.go) 选择 Windows Next 转译层、核对实际运行状态并记录退回原因。升级时保留上次核验通过的组件信息，按本轮实际挂载的版本核对库和运行器。[根包](../afterboot_next.go) 根据本轮启动方式决定能否安装和重启。
- [kernelsu_next_state.go](kernelsu_next_state.go) / [kernelsu_next_state.sh](kernelsu_next_state.sh)：安卓的权限文件主备都读不出时，在客体里换回上次开机成功时读过的副本，没有副本就让安卓重建默认授权；清掉存不了盘的应用操作记录。[kernelsu_next_state_test.go](kernelsu_next_state_test.go) 用假命令模拟系统进程反复重启。
- [stock_modules.go](stock_modules.go) 根据 Linux Next 的实例设置选择可选模块。启动时由 `PlanStockModules` 核对组件和 KernelSU。自动模式仅为通过校验的 Digitalis 加载 KernelSU，其他模块仍需显式开启。KVM 会把 IBT 交给客体、而内置档案里的模块遇到 IBT 会崩溃（[Profile.CrashesWithIBT](../../kernelsu/profile.go)）时，自动模式不加载 KernelSU，显式开启的只警告。自动安装或验证失败时可以额外冷启动一次改用 Google。开机后沿用本轮启动计划，`PrepareStockModules` 顺序准备已选模块，并返回首次请求冷重启的原因。根包 [afterboot.go](../afterboot.go) 只在本轮主动启动时调用，重启与端口交接由 [bridge.go](../bridge.go) 安排。
- [device_profiles.go](device_profiles.go) 核对机型组件和开机后的 Android 属性。[stock_profile.go](stock_profile.go) 负责 Linux Next 的独立机型模块：第 2 版多了 iQOO 13（只在 Linux 提供），实例里已装的第 1 版继续用，选 iQOO 13 时才升级。[device_names.go](device_names.go) 按实例设置写入 CPU 和 GPU 名称：Windows 在主模块里，Linux 是独立模块。
- [stock_linker.go](stock_linker.go) 为 Linux Next 单独打包和校验 linker64 符号别名模块，按本次启动参数决定是否挂载，并在 zygote64 的挂载命名空间里核对哈希。

## 边界

- 通过回调接收根目录、日志、ADB、启停与锁能力，不导入 `modavd/internal/emu`；何时持桥锁、重启和恢复由根包 [start.go](../start.go)、[afterboot_next.go](../afterboot_next.go) 与 [facades.go](../facades.go) 绑定。

## 验证

包内测试（如 [minitouch_test.go](minitouch_test.go)、[stock_profile_test.go](stock_profile_test.go)）与根包接线/回归测试可一起运行：

```bash
go test ./internal/emu/ksu ./internal/emu
```

含 Windows 专属测试，完整验证需在 Windows 运行。
