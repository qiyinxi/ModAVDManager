# 诊断与日志

负责开关机时间线追踪、启动故障归因、模拟器日志与 logcat 采集、崩溃归档以及诊断数据保留策略。

## 入口与文件

- [boot_trace.go](boot_trace.go) / [stop_trace.go](stop_trace.go) / [stop_record.go](stop_record.go)：记录开关机各阶段耗时时间线与关机前状态（含内核日志与下载服务检查）。
- [bootdiag.go](bootdiag.go) / [launch_failures.go](launch_failures.go) / [screenshot_shm.go](screenshot_shm.go)：启动失败分类归因（含客体内核因 IBT 反复崩溃，Linux 上等开机时就会识别），以及启动前遗留共享内存（`SHM_videmulator*`）告警。
- [logs.go](logs.go) / [logcat.go](logcat.go) / [clocksource.go](clocksource.go)：向模拟器日志追加内容、按实例/时间筛选日志、分段采集 `logcat`，以及客体时钟源采样（新引擎读不到时取模拟器日志里的客体内核输出）。
  - Windows 采集助手等待模拟器进程退出或采集取消。每两秒检查私有 ADB 监听端口和采集策略，按监听进程号核对程序名和创建时间，读不到时再查进程快照。
- Windows 先按进程名筛选 ADB 候选，再核对创建时间、命令行和归属。新引擎的采集进程用私有 ADB 设置日志缓冲区，日志流仍由原有采集客户端读取。
- Windows 新引擎开机时，管理器成功设置日志缓冲区后会随运行快照传递本轮结果。采集助手仅在第一次连接时复用，要求实例、QEMU 进程及创建时间、诊断开关和启用时间全部一致。设置失败、策略变化或重新连接时仍会按当前策略设置。采集客户端启动后才并行清理历史日志，轮转时仍按原规则清理。
- [framerate.go](framerate.go)：`logcat` 采集进程顺带每分钟记一条实际帧率到 `logs\mas_<编号>-fps.log`（格式在 [internal/framerate](../../framerate/)），问题包据此汇总以前的帧率。
- [diagnostics.go](diagnostics.go) / [capture_policy.go](capture_policy.go) / [capture_runtime.go](capture_runtime.go) / [crash_archive.go](crash_archive.go)：诊断模式开关、采集运行时管理与崩溃转储归档。
- [retention.go](retention.go) / [retention_windows.go](retention_windows.go) / [retention_unix.go](retention_unix.go) / [retention_other.go](retention_other.go)：按平台清理历史日志。普通实例共享 512 MiB，诊断实例在磁盘空间充足时每台单独保留至多 4 GiB。正在写入的日志不计入额度。

## 边界

- 只记录、归档和解释诊断事件；关机重试与强杀决策归 [shutdown](../shutdown/)，实例锁与调用入口由根包 [facades.go](../facades.go) 绑定。

## 验证

```bash
go test ./internal/emu/diag
```

包含 Windows 专属测试（`*_windows_test.go`），完整验证需在 Windows 运行。
