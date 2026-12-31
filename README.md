# ModAVDManager

**简体中文** | [English](README.en.md)

<!-- README.md 和 README.en.md 逐节对应：改了其中一份，请在同一个 PR 里把另一份也改了。 -->

ModAVDManager 是 [ModAVD](https://github.com/ModAVD/ModAVD) 安卓模拟器的管理器仓库，提供图形管理器、命令行工具和 MCP 服务，用于检查运行环境、管理实例、安装应用、查看画面与日志，以及对接脚本、[AUTO-MAS](https://github.com/AUTO-MAS-Project/AUTO-MAS) 和 AI 助手。

## 核心组件

| 组件 | 程序（Windows / Linux） | 用途 |
| --- | --- | --- |
| 图形管理器 | `ModAVD.exe` / `modavd-gui` | 面向日常使用：实例卡片、开关机、显示与性能设置、画面查看、日志、组件检查、问题包导出和更新。 |
| 命令行工具 | `tools\modavd.exe` / `modavd` | 面向脚本与高级操作：完整实例管理、磁盘维护、按应用代理、组件下载、诊断收集与机读 JSON 输出。 |
| MCP 服务 | `modavd mcp` | 基于 stdio 的 Model Context Protocol 服务，供 Claude Code 等 AI 助手查询和操作实例。 |

`cmd/modavd-proxyd/` 为客体侧 Linux 程序，构建时嵌入宿主可执行文件，用于实现[按应用走代理](docs/zh/instances.md#按应用走代理)。

## 平台支持

| 平台 | 支持状态 | 管理器窗口 | 入口与说明 |
| --- | --- | --- | --- |
| Windows x64 | 主力平台 | Wails 原生窗口 → Edge 应用窗口 → 默认浏览器 | 下载 [ModAVD 整包](https://github.com/ModAVD/ModAVD/releases)，解压后双击根目录 `ModAVD.exe`。新建 Android 17 实例，已有的 [Android 14 实例](https://modavd.github.io/archive/)照常可用。 |
| Apple Silicon macOS | 开发中 | 默认浏览器（可选 `--chrome-window`） | 没有可下载的整包，要按 ModAVD 的[装配说明](https://github.com/ModAVD/ModAVD/blob/main/docs/macos/NextHeadless.md)自己装配。仅支持 Android 17 Next（`arm64-v8a`），见 [macOS 指南](docs/zh/macos.md)。 |
| Linux x64 | 实验性 | 系统浏览器，整包带有 FlutterUI 时打开它 | 仅支持 Android 17 Next。按 [Linux x64 指南](docs/zh/linux.md) 准备 SDK、KVM 和可选的实例窗口。 |

Linux 和 macOS 只发布后端（命令行、HTTP API、MCP）和在浏览器里打开的管理页面，桌面界面由社区提供：Linux 用 [FlutterUI](https://github.com/ModAVD/ModAVD-FlutterUI)，macOS 用 [ModAVD-Mac-UI](https://github.com/ModAVD/ModAVD-Mac-UI)。

## 快速开始

### 图形管理器

- **Windows x64**：解压 [ModAVD 整包](https://github.com/ModAVD/ModAVD/releases) 后双击 `ModAVD.exe`。首次使用先在顶栏「组件」中[补全 Google 组件](docs/zh/maintenance.md#补全-google-组件)，再创建实例。
- **Linux x64**：按 [Linux x64 指南](docs/zh/linux.md) 下载或构建管理器，运行 `./modavd-gui --root <根目录>`。

### 命令行

在 Windows 整包根目录（包含 `mas-avd.json`、`sdk\` 和 `avd\` 的目录）打开 PowerShell：

```powershell
.\tools\modavd.exe check
.\tools\modavd.exe list
.\tools\modavd.exe help start
```

### 使用独立管理器包

已有 ModAVD 整包、只想试用其他版本的管理器时，请[下载并核对独立包](docs/zh/maintenance.md#单独下载与哈希)，解压到**独立目录**，并通过 `--root` 或环境变量 `MODAVD_ROOT` 指向整包根目录。不要覆盖整包内的文件。

## 与 ModAVD 整包的关系

管理器和 ModAVD 整包独立发版。Windows 整包已包含 `ModAVD.exe` 和 `tools\modavd.exe`，连续几版整包可以使用同一版管理器。管理器主页显示所选根目录的整包版本，`modavd version --json` 显示运行中的管理器版本。更新整包不会因管理器单独发版而触发。

## 文档导航

- 统一索引：[全部文档](docs/zh/README.md)
- 日常使用：[图形管理器](docs/zh/manager.md) · [实例设置](docs/zh/instances.md) · [下载、更新和组件](docs/zh/maintenance.md)
- 自动化与排障：[命令行参考](docs/zh/cli.md) · [MCP 服务](docs/zh/mcp.md) · [高级设置和开机调优](docs/zh/advanced.md)
- 平台与开发：[Linux x64 指南](docs/zh/linux.md) · [macOS 指南](docs/zh/macos.md) · [开发指南](docs/zh/development.md)

图形界面的操作教程在 ModAVD 文档站：[管理器](https://modavd.github.io/guide/manager)。各平台的进度见[平台计划](https://github.com/ModAVD/ModAVD/issues/27)。

## 参与贡献

- 问题反馈与功能建议请提交至 ModAVD 主仓库的 [Issues](https://github.com/ModAVD/ModAVD/issues)（选择「管理器和命令行」）；本仓库仅接收 Pull Request。
- 开发前请先开 issue 讨论方案。代码结构、构建、测试和提交约定见[开发指南](docs/zh/development.md)。

## 许可证

代码按 `AGPL-3.0-or-later` 发布，见 [LICENSE](LICENSE)。图标和第三方内容见 [NOTICE](NOTICE)。

<!-- trial -->
