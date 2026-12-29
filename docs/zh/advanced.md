# 高级设置和开机调优

**简体中文** | [English](../en/advanced.md) · [返回首页](../../README.md) · [文档目录](README.md)

本页汇总 ADB 端口、进程与日志模型、宿主调度优化及 `modavd.toml` 高级开关，面向高级用户与开发者。常规实例设置见[实例设置](instances.md)。

## ADB 和端口

以下端口约定与 AUTO-MAS 一致。Linux 默认不向 `5037` 端口登记实例（见 [Linux x64 指南](linux.md)）。

### 服务与端口分配

| 用途 | 配置键（`mas-avd.json`） | 默认值 | 说明 |
| --- | --- | --- | --- |
| 私有 ADB server | `adbServerPort` | `20050` | `modavd` 自身 ADB 命令专用。 |
| 脚本专用 ADB server | `scriptAdbServerPort` | `20049` | 供 AUTO-MAS、MAA 等脚本按 `adb_address` 连接。 |
| 默认 ADB server（`5037`）登记 | `shareDefaultAdbServer` | Windows/macOS 为 `true`；Linux 为 `false` | 仅当本机已有 `5037` server 在运行时，开机守护每 30 秒把在线实例登记为 `emulator-<控制台端口>`（绝不主动拉起 `5037`）。 |
| 实例端口基准段 | `portBase` | `20000` | 实例 `i`（`0–9`，不含 `5`）的端口：控制台 `base + 10×i`、ADB `+1`、gRPC `+2`。 |

- **关机后的私有 ADB 服务**。本目录最后一台实例关机后，如果没有实例正在开机或新建，管理器会尝试停止私有 ADB 服务。下次开机会自动启动它。单独退出管理器不会停止服务。脚本专用服务和 `5037` 不受影响。
- **脚本 server 被外部终止时**：开机守护发现原本在运行的脚本 server 消失后会将其重启并重新登记 `emulator-<控制台端口>`（不会拉起原本未运行的服务）。脚本应自行确保调用 `modavd servers` 并使用 `-s <adb_address>` 指定设备。
- **多根目录隔离（`portBase`）**：开发或测试根目录可在 `mas-avd.json` 中设置独立的 `portBase`（须为 `1100–49000` 间 `100` 的整数倍且排除 `5500`，同时须配套修改 `adbServerPort` 和 `scriptAdbServerPort`，避开 `20049`/`20050` 及 `20000` 段实例端口）。
  - 修改 `portBase` 前请先关掉该根目录全部实例；不要将设置了 `portBase` 的根目录加入 AUTO-MAS。
  - 若旧配置使用了 `5500` 或 `49100–65400`，仍允许查看状态与关机，但拒绝新启动（`invalid_argument`）。

### 实例访问本机服务

管理器和新引擎都更新后，重新开机的实例不能通过 `10.0.2.2` 等回环地址访问以下端口。

- 本次开机配置的私有和脚本 ADB 服务、所有可用实例编号的控制台、ADB 和 gRPC 端口。默认端口方案和 `5037` 也在名单中，即使关闭了默认 ADB 登记。
- 同一用户设置目录下，已更新的管理器当前监听的本机 TCP 端口。管理器晚于实例启动、重开换端口或使用 `--port` 都会生效。管理器退出后，其他服务可以复用名单以外的端口。

应用代理和其他本机服务请使用名单以外的端口。电脑仍可通过 ADB、端口转发和自动化工具操作实例。更改端口配置后请重新开机。隔离仅限新引擎直接访问本机回环地址，不涵盖其他安装自定义的 ADB 或实例端口、局域网服务、代理代转的连接或经典引擎。

## 进程和日志

- **脱离进程树启动**：模拟器、ADB server 与宿主 logcat 采集均通过立即退出的中间进程拉起。结束 `modavd`（如 Ctrl+C、MCP 客户端断开）不会带走运行中的模拟器。
- **Windows Vulkan 叠加层默认禁用**：启动模拟器时默认关闭 OBS、RTSS、小黑盒、WeGame、Epic Online Services 与 Steam 的 Vulkan 捕获/叠加层，不影响显卡选卡逻辑。
  - 需录制或排查显示问题时，启动前设 `MODAVD_DISABLE_VULKAN_OVERLAYS=0`。
  - 若已手动设置 `ANDROID_EMU_RENDERDOC`、`VK_INSTANCE_LAYERS`、`VK_LOADER_LAYERS_ENABLE`、`VK_LOADER_LAYERS_ALLOW` 或 `VK_LOADER_LAYERS_DISABLE` 中任一变量，管理器不会附加禁用开关。
- **宿主 logcat 采集**：Windows 两种引擎在普通模式和诊断模式下均由独立 `modavd` 进程写入 `logs\logcat-mas_<i>-<时间>.txt`，随 qemu 退出而结束。每满 `256 MiB` 在换行处切分；普通实例每台最多保留最近 10 个已关闭的分段，和其他普通历史日志共享安装目录下的 `512 MiB` 额度。超额时从最旧的文件开始清理。正在写入的文件不计入额度，因此 `logs` 文件夹可能更大。详见[诊断模式](manager.md#诊断模式)。
  - 采集开始后，助手在后台清理旧日志。新引擎会复用本轮开机时已成功设置的日志缓冲区，重新连接或诊断策略改变时会重新设置。
- **开机守护**：实例开机成功后启动独立守护进程（随 qemu 退出）。客体内部自行重启时，它负责重做开机调优与客体库补丁，绝不拉起新的模拟器。
- **开机画面**：Windows 新引擎窗口开机就绪后，确认窗口能接收输入且模拟器已解除输入拦截，就会直接显示桌面，跳过收尾动画。未确认时保留原有超时恢复流程。
- **并发文件锁**：同实例操作按 `<根>\avd\.mas_<i>.{start,boot,stop}.lock` 排队；开机等待前序开机与关机，关机可打断正在开机的实例。

## 宿主调度和游戏优化

除特别注明外，以下优化主要针对 Windows。进程优先级、EcoQoS 和绑核适用于两种引擎。`sync_io` 仅适用于经典引擎；新引擎固定使用 `ioeventfd=off`，不加载空闲状态表，也不启用忙等循环。

| 机制 | 平台 | 作用与原理 | 关闭方式 |
| --- | --- | --- | --- |
| 进程优先级 | Windows | 将 qemu 设为「高于正常」优先级。新引擎在冷启动时确认 qemu 属于本轮启动器后就设置，开机后仍会随其他调度设置一起应用。 | — |
| L3 绑核 | Windows | 仅在异构 L3 处理器（如 7950X3D、Ryzen AI 300）上启用，选择空闲比例最高且放得下 vCPU 的核组（扣减本机所有 qemu，含其他根目录与 AUTO-MAS）。 | — |
| 同步小块写加速（`sync_io`） | Windows 经典引擎 | 附加 `-global virtio-blk-pci.ioeventfd=off` 与按核数生成的 ACPI 空闲表 `modavd-cst.aml`（等 I/O 时最多忙等 200 µs）；不改变落盘语义。不可用时退回 `mas-idlepoll.sh`（循环数受限于宿主剩余逻辑核）。 | `sync_io = false` / `MODAVD_SYNC_IO=0` |
| 游戏下载盘（`download_disk`） | Windows | 将《明日方舟》（官服/B 服，B 服未单独实测）与《明日方舟：终末地》的下载目录挂载到 `/data/local/tmp/modavd-dldisk/<短名>/dl.img`（最大 16 GB 稀疏盘），每 3 秒提交一次，使 `fsync` 密集下载从约 `8–11 MiB/s` 提至约 `73–95 MiB/s`（下载高峰多占约 6 GB，剩余不足 2 GB 不建盘）。强制结束模拟器最多丢失最后 3 秒下载进度。普通目录里没下完的资源会先复制到盘上，下次打开游戏接着下，原件留作后备；复制后剩余不足 2 GB 时继续用普通目录。关闭后，盘里的进度搬回普通目录；普通目录另有新进度时两边都保留。 | `download_disk = false` / `MODAVD_DL_DISK=0` |
| 资源文件监视（`resource_watch`） | Windows | 只读监视《明日方舟》（官服/B 服）`Bundles` 中的 `*.idx`、`hot_update_list.json` 和 `persistent_res_list.json`，变更或加载失败时记录状态到客体日志。 | `resource_watch = false` / `MODAVD_RES_WATCH=0` |
| 启动预读（`launch_prefetch`） | Windows | 游戏前台运行 2 分钟且无清单时记录最多 400 MiB 启动文件区间（存于 `/data/local/modavd-prefetch/`），下次开机后台低优先级预读（`start --launch` 仅预读目标应用）。客体内存不足 3.5 GiB 时预留 512 MiB 最多读 200 MiB，高内存压力或 zram ≥ 90% 时跳过。 | `launch_prefetch = false` / `MODAVD_LAUNCH_PREFETCH=0` |
| 星铁 Vulkan 预设 | Windows | 为《崩坏：星穹铁道》（官服/B 服，B 服未单独实测）在未选过显示模式时写入 `vulkancaps.bin`、`customvulkancaps.bin`，避免首次启动选 OpenGL ES 导致闪退。不改动已手动配置或运行中的游戏。 | — |

## `modavd.toml`

每个实例目录内有 `<根>\avd\mas_<i>.avd\modavd.toml`，存放仅支持手动编辑（及少数 CLI/UI 联动）的高级开关。

- **规则与默认值**：省略或写成 `"auto"` 均跟随当前版本推荐；显式写 `true` / `false`、`"on"` / `"off"` 或包名列表则视为固定。克隆时随实例复制，删除时一并删除。
- **生效时机**：每次开机读取一次，修改后下次开机生效；删除文件等同全部 `auto`。
- **优先级**：环境变量（值合法且非 `auto`） > `modavd.toml` > 当前版本 `auto` 推荐值。
- **容错与隐私**：语法错误时整份按 `auto` 处理，单行未知开关/值仅忽略该行并写日志告警，绝不阻塞开机。问题包不携带文件原文，仅包含脱敏后的有效值与来源摘要（`captive_portal_https_url` 地址不写入日志与摘要）。

### 完整开关表

| 段与开关 | 引擎 | `auto` 当前值 | 环境变量 | 平台与作用 |
| --- | --- | --- | --- | --- |
| `[emulator] whpx_kernel_irqchip` | 经典 | 交给虚拟化层（Win10/11） | `ANDROID_EMU_WHPX_KERNEL_IRQCHIP` | 仅 Windows。`auto`/`on` 设为 `2`（交给 WHPX），`off` 设为 `0`（留在 QEMU，启动异常时的回退项）。 |
| `[emulator] host_gpu` | 两种 | `"auto"` | — | 仅 Windows。按实例指定物理显卡：在实例设置里选择，或写 `/api/host-gpus` 返回的稳定键；已选显卡不可用时本次启动自动回退到 `auto` 并记录警告。下次开机生效。 |
| `[emulator] next_host_composer` | 新 | `"on"` | — | Windows 和 Linux。由宿主拼合画面。排查花屏时设为 `"off"`，改由安卓合成，下次冷启动生效。 |
| `[emulator] next_system_gpu_memory` | 新 | Windows 为 `"on"`，Linux 为 `"off"` | — | 只影响 AMD 显卡。显存用满后，让游戏继续借用电脑内存，核显上最有用。Linux 上 KVM 可能映射不了这部分内存，所以默认关。出现花屏或闪退时可设为 `"off"` 对比，下次冷启动生效。 |
| `[emulator] next_gpu_check` | 新 | `"on"` | — | Windows 和 Linux。开机前由引擎检查显卡和驱动够不够新，不够就不开机。更新驱动也达不到要求的显卡（比如第 6–10 代 Intel 核显）想试显卡加速时可设为 `"off"` 跳过检查，画面可能花屏、游戏可能闪退。下次开机生效。 |
| `[emulator] next_cpu_xsave` | 新 | `"on"` | — | 仅 Windows。Windows 10 加 AMD 处理器的电脑更新后开不了机时设为 `"off"`。下次开机生效。 |
| `[emulator] next_cpu_invariant_tsc` | 新 | `"on"` | — | 仅 Windows。上一项设为 `"off"` 还是开不了机时，把这个也设为 `"off"`。关掉后安卓整体可能变慢，没用就改回来。下次开机生效。 |
| `[emulator] next_gpu_low_latency` | 新 | `"on"` | — | 仅 Windows。让画面指令更快送到显卡，多用一点 CPU。部分游戏卡顿或画面不对时设为 `"off"` 对比。下次开机生效。 |
| `[emulator] next_window_gpu` | 新 | `"on"` | — | 仅 Windows。用显卡显示窗口里的画面，少占 CPU。窗口闪烁、发黑或花屏但「截图」正常时设为 `"off"`。下次打开窗口生效。 |
| `[emulator] next_texture_compression` | 新 | `"on"` | — | 仅 Windows。让显卡用压缩格式存放游戏的 ASTC 贴图，贴图多的游戏少占很多显存；显卡不支持时自动不用。贴图颜色或细节不对时设为 `"off"` 对比，显存小的电脑关掉后游戏可能闪退。下次开机生效。 |
| `[emulator] next_dns` | 新 | `"auto"` | — | 仅 Windows。安卓解析域名用的 DNS，详见下文。 |
| `[emulator] sync_io` | 经典 | `true` | `MODAVD_SYNC_IO` | 仅 Windows。见上方[同步小块写加速](#宿主调度和游戏优化)。 |
| `[host] qos_boost` | 两种 | `true` | `MODAVD_QOS_BOOST` | 仅 Windows。阻止 Windows 对 qemu 应用 EcoQoS 降频或调度到能效核。 |
| `[host] data_prefetch` | 两种 | `true` | `MODAVD_DATA_PREFETCH` | 开机时在后台把数据盘文件的前 2 GB 读进 Windows 的文件缓存。新建过程中的立即重启默认跳过，设为 true 可保留。可用内存不到 4 GB 时不读。 |
| `[guest] download_disk` | 两种 | `true` | `MODAVD_DL_DISK` | 仅 Windows。见上方[下载盘](#宿主调度和游戏优化)。 |
| `[guest] resource_watch` | 两种 | `true` | `MODAVD_RES_WATCH` | 仅 Windows。见上方[资源文件监视](#宿主调度和游戏优化)。 |
| `[guest] launch_prefetch` | 两种 | `true` | `MODAVD_LAUNCH_PREFETCH` | 仅 Windows。见上方[启动预读](#宿主调度和游戏优化)。 |
| `[guest] bridge_games` | 两种 | 经典：阴阳师 7 渠道包、如鸢国服；新：明日方舟官服 | `MODAVD_BRIDGE_GAMES` | 执行桥生效名单，见下节。 |
| `[guest] ndk_fast_sigsegv` | 两种 | 经典：明日方舟官服、B 服；新：空 | `MODAVD_NDK_FAST_SIGSEGV` | 对名单游戏关闭 `accurate-sigsegv`，见下节。 |
| `[guest] ndk_direct_chain` | 两种 | 经典：明日方舟官服、B 服；新：空 | `MODAVD_NDK_DIRECT_CHAIN` | 对名单游戏启用转译块直接链接，见下节。 |
| `[guest] gfx_watchdog_patch` | 经典 | `true` | `MODAVD_GFX_WD_PATCH` | 仅 x86_64 实例。补丁 `/vendor/lib64/libandroidemu.so`，移除 gfxstream 看门狗线程（省 1–5% 单核）。 |
| `[guest] ndk_table_patch` | 经典 | `true` | `MODAVD_NDK_TABLE_PATCH` | 仅 x86_64 实例。将 ARM 二级翻译表从 128 MiB 缩到 32 MiB。跳往未对齐地址的代码可能崩溃，异常时设 `false`。 |
| `[guest] bake_lib_patches` | 经典 | `true` | `MODAVD_BAKE_LIB_PATCHES` | 仅带执行桥的 x86_64 实例。将客体库补丁固化进实例系统覆盖层，跳过挂载与 zygote 重启（开机快约 3 秒）。 |
| `[guest] next_kernelsu` | 新 | 自动 | — | Windows Next Play 默认开启。Linux Next Play 可为 Digitalis 自动加载 KernelSU，机型、自定义名称和符号别名仍需显式设为 `"on"`；KVM 会给客体开启 IBT 的电脑上，当前模块不能用，[自动时不加载](linux.md#机型和-arm64-转译)。启用后客体 `adb shell` 获得 root，默认不给应用授权。设为 `"off"` 可使用原版启动镜像并关闭 Digitalis。 |
| `[guest] next_linker_alias` | 新 | 关 | — | 仅用于 Linux Next 的 API 37 x86_64 Google Play 实例。设置 `next_linker_alias = true` 和 `next_kernelsu = "on"` 后，冷启动时为该实例挂载带兼容符号别名的 `linker64` 副本。KernelSU 会让客体 ADB shell 获得 root 权限。 |
| `[guest] next_translator` | 新 | Windows 和 Linux 优先用 Digitalis | — | 新引擎 Google Play 实例的 ARM64 转译层，写 `"google"` 或 `"digitalis"` 固定，冷启动后生效，也能在实例设置里或用 `modavd set <编号> --next-translator` 改。[Linux 自动模式](linux.md#digitalis) 在组件不可用时改用 Google，下次冷启动重新检查。Windows 自动模式只使用与整包清单匹配的 Digitalis。清单不可用、缺少组件记录或摘要不同会退回 Google 并说明原因，不记为组件运行失败。显式选择 `"digitalis"` 才能使用通过逐项校验的自定义组件，版本显示为 `custom`，启动时会警告。Windows 上更新组件后，首次冷启动沿用实例中核对通过的旧版，安装成功后下次冷启动换新版。组件不对、没挂上、上次没开完机或开机后没核对到，都改用 Google 照常开机并给出原因；没挂上、没开完机、没核对到的那份组件不再自动重试，换了新组件或重新设置一次才再试。写死 `"digitalis"` 时用不了会报错。装了执行桥的实例继续用执行桥。使用 Google 转译时保留原版转译库。Windows 上 `modavd info <编号> --json` 的 `translator` 是上次冷启动实际用的转译层 |
| `[guest] next_balloon` | 新 | `"on"` | — | 仅 Windows，需 KernelSU 及支持空闲页上报的 QEMU。空闲时回收未用内存；设 `"off"` 单独关闭气球设备。 |
| `[guest] next_app_root` | 新 | `false` | — | 仅 Windows，需 KernelSU。是否允许向应用授予 root，对应 `modavd app-root`。 |
| `[guest] next_minitouch` | 新 | 开 | — | Windows 新引擎的 Google Play 实例允许 `adb shell` 写入主屏触控设备（`virtio_input_multi_touch_1`），使 MAA / MaaFramework 的 `minitouch` 触控正常工作（ModAVD/ModAVD#333）。需要 KernelSU；通过专用 SELinux 类型（`modavd_touch_device`）仅放开主屏触控节点，SELinux 保持 Enforcing，普通应用、键盘、电源键及非主屏虚拟触控设备不受影响。在 `[guest]` 下写 `next_minitouch = "off"` 可恢复原版策略，KernelSU 照常运行；写 `"on"` 固定开启，写 `"auto"` 或不写则跟随推荐。改完下次冷启动生效；已有实例首次更新模块后在下一次冷启动生效。 |
| `[guest] next_wifi` | 新 | 开 | — | Windows 新引擎的 Google Play 实例在安卓里显示已连接 Wi-Fi（网络名 `VirtWifi`），不算计费流量，网速和移动数据一样；移动数据留作备用，关掉 Wi-Fi 就走它。安卓按 Wi-Fi 对待后，Google Play 会在后台自动更新应用；电脑用的是按流量计费的网络时，可以关掉这个开关。需要 KernelSU。在 `[guest]` 下写 `next_wifi = "off"` 后只有移动数据；写 `"on"` 固定开启，写 `"auto"` 或不写则跟随推荐。改完下次冷启动生效；已有实例首次更新模块后在下一次冷启动生效。没建起来时照常走移动数据。 |
| `[guest] captive_portal_https_url` | 两种 | 安卓已有地址就不改；Windows 新引擎 Google Play 实例只在默认检测不通时改用小米的 | — | 安卓的 HTTPS 联网检测地址，详见下文。 |

> [!NOTE]
> 布尔型 `MODAVD_*` 环境变量支持 `1/0`、`on/off`、`true/false`、`yes/no`（不区分大小写）及 `auto`（视作未设）。名单类环境变量使用英文逗号分隔包名，`0` 表示空名单。

### 移动数据提醒和上限

Windows 新引擎的 Google Play 实例启用 KernelSU 后，管理器会在开机时关闭安卓默认的移动数据提醒和上限。已有实例在下次开机时补做一次。手动设置的提醒和上限、应用通知都不受影响。

关闭 KernelSU 不会撤销已生效的设置。需要提醒时，可以在安卓的「流量使用情况」中重新开启，管理器不会再次关闭它。

### UWB

Windows 新引擎的 Google Play 实例没有 UWB 硬件。管理器会在新建实例时或已有实例升级后首次冷启动时关闭 UWB，无需启用 KernelSU。安卓保存设置后，下次冷启动就不再每秒查找 UWB 服务。

如果关机太快，安卓没来得及保存，管理器会在下次冷启动时重试。只重启安卓不会触发这一步。确认设置已保存后，管理器会保留你之后的选择。

### 游戏名单与客体库补丁

下面三份名单只对装了[执行桥](https://modavd.github.io/archive/bridge)的实例有用。编写自定义名单会**整体替换**当前版本的推荐名单（要保留的默认游戏须一并写出）。包名仅限字母、数字、下划线和点（至少两段、每段字母开头，最长 127 字节）；任一项格式错误将导致整行忽略。

- **`bridge_games`**：新引擎默认只有明日方舟官服 `com.hypergryph.arknights`。经典引擎默认含阴阳师 7 个渠道包（`com.netease.onmyoji`、`com.netease.onmyoji.wyzymnqsd_cps`、`com.netease.onmyoji.bili`、`com.netease.onmyoji.huawei`、`com.netease.onmyoji.nearme.gamecenter`、`com.netease.onmyoji.vivo`、`com.tencent.tmgp.yys.zqb`）和如鸢国服 `com.lingxigames.yuan.cn`。**在经典引擎上移除这些游戏会导致其无法启动**。经典引擎开机时通过 `modavd.gate.on.<包名>=1` 与 `modavd.gate.managed=1` 下发至执行桥。
- **`ndk_fast_sigsegv`**：新引擎默认为空，经典引擎默认含 `com.hypergryph.arknights` 与 `com.hypergryph.arknights.bilibili`（B 服未单独实测）。关闭 `accurate-sigsegv` 可显著提升 NEON/浮点密集代码性能（实测明日方舟主页加载快约 8%、游戏 CPU 降约 15%），但依赖 SIGSEGV 恢复执行的程序会卡死。经典引擎通过 `modavd.ndk.nosigsegv.<包名>=1` 下发。
- **`ndk_direct_chain`**：新引擎默认为空，经典引擎默认含 `com.hypergryph.arknights` 与 `com.hypergryph.arknights.bilibili`。让 `ndk_translation 0.2.3` 优化块间直接跳转以降低每帧 CPU（明日方舟主界面约降 11–12%）。经典引擎通过 `modavd.chain=1`、`modavd.chain.stage=3`、`modavd.chain.target=<逗号名单>` 下发（单个属性值上限 91 字节；总开关在 zygote 启动时读取）。

新引擎把三份名单写进启动参数 `androidboot.modavd.bridge.*`，每份最长 1024 字节。

### DNS（`next_dns`）

Windows 新引擎只把电脑 DNS 列表里的第一个给安卓用。它没有回应时不会换下一个，安卓里就打不开任何网页，显示没有网络。

- **`"auto"` 或不写**：每次开机前检查电脑自带的 DNS。全都正常就不改；有的没有回应，只用正常的；全都没有回应，改用 `223.5.5.5`、`119.29.29.29`、`8.8.8.8`、`1.1.1.1` 里回应最快的，这时安卓查询的域名会发给它。公共 DNS 也没有回应时照常开机。`fe80::` 开头的 IPv6 DNS 模拟器用不了，按没有回应处理。
- **`"off"`**：不检查，由模拟器直接用电脑的第一个 DNS。
- **写死地址**：不检查，直接用写的地址。多个用英文逗号隔开，最多 4 个，平时只用第一个：

```toml
[emulator]
next_dns = "8.8.8.8"
```

用了哪个 DNS 写在管理器日志里，问题包的 `summary.txt` 会列出电脑的 DNS 和是否正常。开机以后才换网络或开关 VPN 的，重启实例才会重新检查。检查由管理器发出，防火墙只拦模拟器时查不出来。

### HTTPS 联网探测地址（`captive_portal_https_url`）

- Windows 新引擎的 Google Play 实例：不写这行或写 `"auto"`、安卓里也没有现成地址时，每次开机后客体里有个后台检查，等安卓对网络给出结论。默认检测通过就什么都不改；不通（联网被判受限，比如国内网络下 `www.google.com` 被解析到连不上的 IPv6 地址）就改用小米的 `https://connect.rom.miui.com/generate_204`，并重连一次网络，当次开机就能通过。第一次检测不通时，安卓会停止自动连接 `VirtWifi`，重连时一并恢复；没来得及恢复的，下次开机恢复。安卓里手动关掉的自动连接不改。地址存在安卓里，之后开机直接用它。小米也不通（宿主本身没网）时删掉这项设置，下次开机还从默认检测起步。改用小米后，小米能看到检测请求和来源 IP。结果在 logcat 标签 `modavd-netprobe` 下。其余镜像不检查、不改。

仅当 Android 显示联网受限且日志确认仅原 HTTPS 探测地址不可达时，在 `[guest]` 段添加你信任、返回 HTTP `204` 的公网 HTTPS 地址（不含账号、查询参数或片段）：

```toml
[guest]
captive_portal_https_url = "https://probe.example.com/generate_204"
```

- 不会关闭 HTTPS 或证书校验，实例需重连网络后生效；镜像自身配置可能优先于此设置。
- 固定了地址就不再做上面的自动检查。写回 `"auto"` 不会清除已写入的地址：要恢复，先写 `"auto"`，再通过该实例的 ADB shell 恢复你之前的值；如果之前没设过，用 `settings delete global captive_portal_https_url` 清除，然后重新连上网络。
- 管理器日志和设置摘要隐藏该地址，但原始 logcat 或 bugreport 可能包含它，分享前请检查。

## 环境变量一览

除 `modavd.toml` 对应的 `MODAVD_*` 开关外，常用运行时环境变量如下：

| 变量 | 用途 |
| --- | --- |
| `MODAVD_ROOT` | 指定默认 ModAVD 根目录（优先级低于 `--root`）。 |
| `MODAVD_LANG` | 强制单次进程人读输出语言（`zh-CN` / `en`）。 |
| `MODAVD_UI_WINDOW` | Windows 设 `edge` 可强制跳过 Wails 并使用 Edge 应用窗口。 |
| `MODAVD_DISABLE_VULKAN_OVERLAYS` | Windows 设 `0` 可保留 OBS/RTSS/Steam 等 Vulkan 叠加层。 |
| `MODAVD_PREVIEW_ENGINES` | 预留机制：开启标为 `PreviewOnly` 的预览引擎入口（当前无引擎处于该状态）。 |
| `HTTPS_PROXY` / `HTTP_PROXY` / `ALL_PROXY` / `NO_PROXY` | 组件下载和自动选择[更新代理](maintenance.md#更新代理)时读取 `HTTPS_PROXY`、`HTTP_PROXY` 和 `NO_PROXY`。手动指定的更新代理优先。按应用代理的 `auto` 模式先查 `ALL_PROXY`，再查 `HTTPS_PROXY` 和 `HTTP_PROXY`。 |
