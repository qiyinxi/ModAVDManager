# Linux x64（实验性）

**简体中文** | [English](../en/linux.md) · [返回首页](../../README.md) · [文档目录](README.md)

Linux x64 仅支持 Android 17 新引擎（`next`）。命令行（含 MCP 服务）和桌面管理器可以分别构建和运行。

在[管理器 Releases](https://github.com/ModAVD/ModAVDManager/releases) 选择提供 `linux-x64.zip` 的版本，按同一 Release 的 `SHA256SUMS.txt` 核对后解压。用 `./modavd-gui --root <已有根目录>` 启动，或用 `./modavd --root <已有根目录> check` 检查环境。GTK 桌面版也接受 `--browser` 参数，但两种方式都需要 GTK 3 和 WebKitGTK 4.1 运行库；没有这些库可直接用 CLI。ZIP 不带 SDK、引擎、镜像或 Fishtank。手工准备的 SDK 没有整包版本，主页不会把 SDK 或 Preview 引擎号当作整包号，Linux 不检查或安装整包更新。

> [!WARNING]
> **升级前请保留旧实例。** 先用旧版管理器关机并备份。预览版使用 `userdata.img`，无法直接启动带 `userdata-qemu.img` 或其覆盖层的旧实例。请给 Next 新建实例，原有文件不会自动转换或删除。

## 环境依赖

| 用途 | 要求 |
| --- | --- |
| 通用构建 | Go `1.26.5` 或更新版本（见 `go.mod` 的 `toolchain`） |
| GTK 桌面管理器（仅 `gui`） | C 编译器、`pkg-config`、GTK 3（`gtk+-3.0`）和 WebKitGTK 4.1（`webkit2gtk-4.1`）开发文件 |
| 运行实例 | 可读的 `/proc`、当前用户可用的 KVM（`/dev/kvm`）、足够的磁盘空间 |
| 强制终止进程 | 内核支持 `pidfd_open` 和 `pidfd_send_signal`（Linux 5.3 起且未被系统策略禁止） |

> [!WARNING]
> 若系统不支持 `pidfd_open` / `pidfd_send_signal`，管理器会拒绝强制终止进程，而不会退回到向裸 PID 发送信号。

## 构建

仓库根目录提供 `build.sh`，默认输出目录为 `out/linux-x64`（可通过环境变量 `OUT_DIR` 覆盖）：

```sh
./build.sh          # 同时构建 cli 和 gui
./build.sh cli      # CGO_ENABLED=0 -> out/linux-x64/modavd（不含图形依赖）
./build.sh gui      # CGO_ENABLED=1 -tags gtk3 -> out/linux-x64/modavd-gui
./build.sh browser  # CGO_ENABLED=0 -> out/linux-x64/modavd-gui-browser
```

- **桌面版（`modavd-gui`）**：启用 `gtk3` 构建标签，使用 Wails v3 与系统窗口边框，复用管理器页面。
- **浏览器版（`modavd-gui-browser`）**：适用于没有 GTK 开发环境的主机。直接运行 `go build ./cmd/modavd-gui` 也会构建为浏览器模式。
- **命令行（`modavd`）**：静态无 cgo 构建，内含 `modavd mcp` 服务。

## 准备根目录和 SDK

1. 创建一个**已存在且可写**的独立根目录（不要混用生产根目录）。
2. 在 `<根目录>/sdk/` 下放置以下官方组件，或在 `mas-avd.json` 中通过 `sdkRoot` 指向已有 SDK 目录：
   - Linux Emulator `37.3.10`
   - `platform-tools`
   - Android 17（API 37）Google Play `x86_64` 系统镜像，放在 `system-images/android-37.0/google_apis_playstore/x86_64/`

Linux Next 还需要官方 Linux x64 Android Emulator Preview 37.1.11（SDK 包 `emulators;17204250`，QEMU 11.0.2）。将预览包内 `emulator/` 的全部内容放入 `sdk/emulator/engine-next/`，保留目录结构和执行权限。使用 `sdkRoot` 时在它下面按相同结构安装。管理器只运行预览版引擎，常规 SDK 提供 `qemu-img` 等依赖。

```text
sdk/emulator/
├── emulator
├── qemu-img
├── source.properties
└── engine-next/
    ├── emulator
    ├── emulator-check
    ├── source.properties
    ├── bin/qemu-system-x86_64
    └── …
```

Linux 需手动准备 SDK；`components status` 可检查安装状态，不能使用 `components fetch` 自动下载。

## 命令行与 MCP

在解压目录或 `out/linux-x64/` 中运行。先把 `ROOT` 改成实际根目录；以下假设新建的实例编号为 `0`。

```sh
ROOT="/path/to/ModAVD"
./modavd --root "$ROOT" check
./modavd --root "$ROOT" create
./modavd --root "$ROOT" list
./modavd --root "$ROOT" start 0 --headless
./modavd --root "$ROOT" status 0
./modavd --root "$ROOT" stop 0
```

- **ADB 行为**：默认使用根目录私有 ADB 服务，**不会**主动向默认 `5037` 端口登记实例（除非在 `mas-avd.json` 中显式配置 `"shareDefaultAdbServer": true`）。
- **Vulkan 检查**：`check` 在 Linux 上将「显卡 Vulkan」标为未探测（非阻塞），不会调用 Windows 的 `vulkan-1.dll` 探测。实际渲染设备请查看模拟器日志。
- **MCP 服务**：直接运行 `./modavd mcp --root "$ROOT"`，配置方式见 [MCP 服务](mcp.md)。

完整命令与选项见[命令行参考](cli.md)。

## 桌面和浏览器

运行桌面管理器：

```sh
./modavd-gui --root "$ROOT"
```

| 场景 / 参数 | 行为 |
| --- | --- |
| 默认（有 `DISPLAY` 或 `WAYLAND_DISPLAY`） | GTK 构建启动原生桌面窗口（独立 `__ui-window` 子进程，主进程与 CLI 不运行 GTK 事件循环）。再次运行会通过管道请求唤回并聚焦同一窗口。 |
| 窗口子进程启动失败或异常退出 | 自动回退到私人本地登录文件，并调用 `xdg-open` 打开系统浏览器。 |
| `--browser` | 跳过 GTK 桌面窗口，直接使用系统浏览器打开本地登录文件。 |
| `--no-window` | 不打开窗口或浏览器，仅在输出中打印本地登录文件 URI。 |
| 无 `DISPLAY` 且无 `WAYLAND_DISPLAY` | 视作无头宿主机：管理器只打印本地登录文件 URI；从页面启动实例时也会自动采用无头模式。 |

> [!CAUTION]
> 浏览器模式的状态和登录文件保存在 `${XDG_CACHE_HOME:-$HOME/.cache}/ModAVD`，该目录必须归当前用户所有且权限为 `0700`。登录文件含本次启动令牌，请勿分享；管理器退出后会自动清理。

## 实例窗口和图形设置

Linux Next 以 `-no-window -no-qt` 启动预览版引擎。要从管理器或用 `start 0 --window` 打开实例窗口，请把 Linux 版 Fishtank 和随附的 `lib64/` 等文件装到 `<根目录>/ui/fishtank/`，确保其中的 `fishtank` 可执行，并提供 X11 或 XWayland。窗口组件缺失时，带窗口启动会报错。创建实例和 `start 0 --headless` 无需安装该组件。实例已经在后台运行时，`start 0 --window` 只打开或复用独立窗口，`info 0` 可查看引擎和窗口各自的进程号。

要在窗口中编辑按键映射，把本次构建的命令行程序放到 `<根目录>/modavd` 并保留执行权限。打开目标应用后按 F10 或点标题栏的键盘按钮，添加控件并选择「保存并启用」。窗口调用管理器保存到对应实例的 `modavd-keymap.json`，可以用 `keymap get 0` 核对。

用 `set 0 --fps 144` 等命令设置高于 60 Hz 的目标后，下次冷启动会把 Android 的最低和峰值刷新率设为相同的值。调回 60 Hz 或更低时，下次冷启动会恢复原设置。如果其中任一项已被手动改动，管理器会保留改动。

旧版备份只记录原值。首次升级时，若最低和峰值相同且符合旧版写入的格式（大于 60 Hz、在支持范围内，写作 `144.0` 等），管理器会按旧版写入的值接管。手动设置成同样格式和值时也会被接管。其他与原值不符的设置会保留。

运行中改档后重新打开窗口不会提前应用。应用的实际帧率仍取决于应用和硬件。

关闭实例后可在实例目录的 `config.ini` 设置 `hw.gpu.mode=host`（默认）或 `hw.gpu.mode=software`。带窗口和无头启动都使用该配置。下次冷启动后可用 `info 0` 核对实际渲染器。

使用 `modavd start <i> --window --launch <包名> --wait` 启动游戏并等待退出的说明见[命令行参考](cli.md#start)。

## 机型和 ARM64 转译

Linux x64 整包在 `ui/flutter/data/engine-next/` 下自带 Digitalis 和 KernelSU。准备好上面的 Android SDK 和系统镜像后即可使用。使用外部 `sdkRoot` 也从整包读取这两个组件。整包更新会一起更新它们，保留 SDK 中的文件。KernelSU 仅在 Android 客体内加载，**客体 ADB shell 可获得 root**，普通应用默认没有授权。要关闭，请在实例 `modavd.toml` 的 `[guest]` 下设 `next_kernelsu = "off"` 后冷启动。

较新的英特尔处理器（如 12 代酷睿）有 IBT（间接分支跟踪）防护，Linux 6.18 起 KVM 会把它交给 Android 客体。当前的 KernelSU 模块遇到它会让客体内核崩溃、反复重启（[ModAVD#1045](https://github.com/ModAVD/ModAVD/issues/1045)）。管理器在开机前向 KVM 查询。遇到这种电脑时，`next_kernelsu` 省略或设为 `"auto"` 的实例不加载 KernelSU，改用 Google 转译并给出提示。明确设为 `"on"` 的实例照常加载，但会警告，开机时如果内核反复崩溃会直接报错。模块换成修好的版本后，默认设置会重新加载 KernelSU。

单独的管理器、FlutterUI 预览包或旧版整包没有这些文件时，可在 SDK 的 `emulator/engine-next/kernelsu/3.3.2/android16-6.12/` 下准备 `ksuinit`、`ksud` 和 `kernelsu.ko`。转译和机型功能都无需 `manager.apk`。Linux Next 默认使用系统机型。实验性的机型选择需要 Google Play 镜像、匹配的内核和校验通过的 KernelSU。

请先备份实例，在该实例的 `modavd.toml` 的 `[guest]` 下明确设置 `next_kernelsu = "on"`，再从机型列表选择内置预设。机型只影响 Android 报告的制造商、品牌和型号，不会改变实际硬件或保证游戏开放高帧率。

也可以只设置 CPU 和 GPU 名称，不选机型。在「机型」里手填四项，或点「填入所选机型的名称」再修改。切换机型不会覆盖手填值，留空并冷启动可恢复镜像值。名称影响整个实例的 Android Build SoC 字段和 ANGLE 的 OpenGL ES 查询，不改变频率、温控或 Vulkan 设备。应用可能改变画质或出现渲染问题。名称会出现在配置和启动参数中，请勿填写隐私信息。使用自定义 GPU 厂商或名称时暂停记录渲染器，清空后冷启动再检测变更的渲染设置。

Android 17 x86_64 Google Play 实例默认优先使用 [Digitalis](#digitalis) 做 ARM64 转译。组件不可用时，自动模式会退回镜像自带的 Google 转译器。

在 Linux Next 的 Android 17 x86_64 Play 实例上，如果明日方舟停在启动画面，日志显示 `pool-3-thread-1` 在 `linker64` 的 `solist_get_head` 处发生段错误，可在同一节设置 `next_kernelsu = "on"` 和 `next_linker_alias = true`。符号别名默认关闭，使用上面的 KernelSU 组件，无需选择机型或安装 Digitalis。冷启动时仅为该实例挂载带兼容符号别名的 `linker64` 副本，共享系统镜像和游戏文件保持不变。设回 `next_linker_alias = false` 后冷启动即可恢复原版 `linker64`，机型预设和 Digitalis 可以继续使用。

机型预设、自定义名称、Digitalis 和符号别名首次一起安装时，只会自动多重启一次。启用其中任一项都会让客体 ADB shell 获得 root 权限，普通应用默认没有授权。游戏可能限制这类环境。将 `next_kernelsu` 设为 `"off"` 后，冷启动使用原始启动镜像，已安装的客体文件会保留。

### Digitalis

默认的 `auto` 会为通过校验的 [Digitalis](https://github.com/ModAVD/ModAVDDigitalis) 自动加载 KernelSU，无需选择机型。启动时不会下载组件。整包清单列出了 Digitalis 时，组件必须匹配清单。没有清单或清单未列出该组件时，自动模式只接受官方 v1.2.5。

使用自带这两个组件的整包时，直接从第 3 步开始。若已手动安装 Digitalis，自动模式优先使用整包版本，显式选择 `"digitalis"` 则优先使用 SDK 中的版本。

1. 关闭并备份实例，按上文放好 KernelSU 组件。
2. 从 [ModAVDDigitalis v1.2.5](https://github.com/ModAVD/ModAVDDigitalis/releases/tag/v1.2.5) 把同一版本的 ZIP 和 `SHA256SUMS.txt` 下载到一个空目录，在其中核对并解压。`ROOT` 是实际根目录，SDK 不在它的 `sdk/` 下时改用实际路径。更换版本时先删除旧的 `digitalis` 目录。

   ```sh
   component="$ROOT/sdk/emulator/engine-next/digitalis"
   sha256sum -c SHA256SUMS.txt &&
     unzip modavd-digitalis-*.zip -d "$component" &&
     (cd "$component" && sha256sum -c SHA256SUMS)
   ```

3. 在实例的 `modavd.toml` 中，`[guest]` 下的 `next_kernelsu` 和 `next_translator` 均可省略或设为 `"auto"`。冷启动时管理器逐个核对文件。首次安装或更换组件时会自动多冷启动一次，然后在 `zygote64` 中核对转译库和 ARM64 运行器。
4. 如果缺少组件或校验失败，自动模式直接使用 Google。若安装或开机后验证失败，管理器会再冷启动一次改用 Google。回退只对本次启动生效，修好组件后下次冷启动会重新检查。

要固定使用原生转译，请设 `next_translator = "google"`。要完全关闭 KernelSU，请设 `next_kernelsu = "off"`，这也会禁用 Digitalis。显式设置 `next_translator = "digitalis"` 允许使用通过逐项校验的自定义组件，启动时会提示。此时组件损坏或未生效会报错。所有设置在下次冷启动生效。

## 已知限制

- 管理器窗口与模拟器窗口相互独立。
- 暂无官方 Linux x64 整包及在线组件下载（`components fetch` 不支持）。
- 尚不支持执行桥、向应用授予 root、客体库补丁、克隆和离线磁盘工具。
- `report-config` 和 `collect-info` 暂不可用。
- 尚未实现 Linux 上的 Vulkan 自动探测；诊断时请直接查阅模拟器日志。
- 宿主调度和客体优化开关（如下载盘、预读、Vulkan 叠加层禁用）以 Windows 为主，见[高级设置](advanced.md)。
