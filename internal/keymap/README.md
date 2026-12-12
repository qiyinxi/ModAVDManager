# 按键方案文档

每台实例有一份 `avd/mas_<i>.avd/modavd-keymap.json`。实例改名不改变路径，复制实例会复制这份文档。没有文件时从版本 0 开始，方案列表为空，映射关闭。

在 `modavd --root <根目录> keymap` 后接下表的操作。输入文件通过标准输入传入，编码为 UTF-8 JSON。默认输出一条 UTF-8 JSON。加上 `--json` 可使用 CLI 的标准结果结构。

| 操作 | 输入 | 输出 |
| --- | --- | --- |
| `version` | | 支持的 `schemaVersion` 和 `maxBytes` |
| `validate [--exchange]` | 实例文档，或加 `--exchange` 校验交换文件 | 校验后的对象 |
| `get <i>` | | 实例文档 |
| `save <i> --expect-revision N` | 版本号为 N 的完整草稿 | 保存后的文档 |
| `import <i> --expect-revision N` | 交换文件 | 保存后的文档，导入的方案和绑定使用新标识 |
| `replace <i> --expect-revision N --profile ID` | 仅包含一套方案的交换文件 | 保存后的文档，附旧方案备份 |
| `undo-replace <i> --expect-revision N` | | 保存后的文档，恢复旧方案 |
| `export <i> [--profile ID]` | | 包含全部或指定方案的交换文件 |

`N` 使用上次读取或成功写入返回的版本号。每次成功写入后版本号增加 1。遇到并发更新时退出码为 5，JSON 错误详情包含 `revision_conflict`。重新加载文档后再应用草稿。实例文件记录期望设置，实际生效的版本在模拟器窗口查看。

导入会创建独立副本，重名时加后缀，保留当前选择和启用状态。替换保留目标方案的标识，为绑定生成新标识，替换当前所选方案时关闭映射。撤销会提交新版本，恢复原方案和替换前的启用状态。下一次成功写入会使用、清除或更新这份备份。

管理器和 CLI 启动带窗口实例时，通过 `MODAVD_KEYMAP_MANAGED_CONTEXT` 传入根目录、实例号及该实例文档的绝对路径。编辑器核对三者与当前启动参数一致后，在实例上保存。单独指定快照、启动上下文不匹配，或旧管理器未声明托管上下文时，新版模拟器仍可读取方案，并通过「另存副本」保存编辑。要直接保存到实例，请使用配套管理器重新启动该实例。

## 版本 1 字段

实例文档包含 `schemaVersion`、`revision`、`activeProfileId`、`enabled` 和 `profiles`。字段名区分大小写。`activeProfileId` 为空表示未选择方案。`showHints` 和 `hintOpacity` 可省略，默认分别为 false 和 0.75。替换会写入可选的 `replacementBackup`，其中含 `profile`、`replacedRevision` 和 `enabled`。撤销旧备份时若缺少 `enabled`，沿用当前启用状态。CLI 管理这份备份，草稿传入的备份不参与恢复。

交换文件包含 `format: "modavd-keymap"`、`schemaVersion: 1` 和非空的 `profiles` 数组，保存映射定义。原生导入接受此格式。[交换文件示例](testdata/example.modavd-keymap.json)。

每套方案包含 `id`、`name`、`viewport` 和 `bindings`。`application.packageName` 可选，用来分类。参考画面含 `displayId: 0`、以内容像素为单位的 `width` 和 `height`，以及顺时针旋转度数 `rotation`（0、90、180 或 270）。每条绑定有独立的 `id`、`trigger` 和 `action`。

管理器按实例的画布尺寸和启动方向预填新方案的参考画面。对旧版管理器创建的竖屏方案，如果模拟器提示参考画面不匹配，在窗口编辑器中点「适配当前画面」，检查控件位置后保存。参考画面需要与当前显示的实际旋转角度一致。

| 触发 `type` | 字段 |
| --- | --- |
| `button` | `device` 为 `keyboard` 或 `mouse`，`code` 为键或按钮，可选的 `modifiers` 含不重复的 `Control`、`Shift`、`Alt` |
| `modifier` | `key` 为 `Control`、`Shift` 或 `Alt`，`mode` 为单独轻按 `isolatedTap` 或立即按住 `immediateHold` |
| `directional` | `up`、`down`、`left` 和 `right` 为四个不同的普通键 |

键盘支持 `KeyA` 至 `KeyZ`、`Digit0` 至 `Digit9`、`Enter`、`Space`、`Tab`、`Escape`、`Backspace`、`ArrowUp`、`ArrowDown`、`ArrowLeft` 和 `ArrowRight`。鼠标按钮为 `MouseRight`、`MouseBack` 和 `MouseForward`。

| 动作 `type` | 字段 |
| --- | --- |
| `tap` | `point` 和 `durationMs` |
| `hold` | `point` |
| `swipe` | 不同的 `from` 和 `to`，以及 `durationMs` |
| `sequence` | 有序的 `steps` 数组，使用 `button` 触发 |
| `joystick` | `center` 和 `radius`，与 `directional` 触发配对 |
| `ldPlayerJoystick` | `center` 和 `radius`，与 `directional` 触发配对。保留雷电默认方向盘的触点移动和松键行为。 |
| `systemKey` | `key` 为 `BACK` 或 `HOME` |

位置用 `[x, y]` 表示，数值在 0 到 1 之间，相对于内容画面。摇杆半径相对于内容画面的短边，大于 0 且最多为 0.5。整个圆必须在参考画面内。时长为 1 至 10000 的整数毫秒。单独轻按支持一次性动作。立即按住只支持 `hold`，并与使用同一修饰键的组合冲突。Windows 保留的组合键无效。

序列包含 1 到 64 个步骤，至少有一个 `tap`，总时长最多 60000 毫秒。`tap` 步骤包含 `type`、`point` 和 `durationMs`。`wait` 步骤包含 `type` 和 `durationMs`。每次按下触发按钮时启动一次序列，松开按钮后继续执行。自动重复和运行期间再次按下同一按钮会被忽略。失焦、暂停、急停、重载、打开编辑器或视口变化会取消序列。启用含序列的方案需要支持 `sequence` 的 Windows 版 ModAVD。旧版管理器会拒绝包含 `sequence` 的实例文档和交换文件。

文件最大 8 MiB，最多 128 套方案，每套最多 256 条绑定。标识用 1 至 64 个 ASCII 字母、数字、下划线或连字符。名称最多 128 个 Unicode 字符。参考画面宽高为不超过 16384 的正整数。

## 导入厂商方案

在管理器中点「导入厂商方案」，默认选择雷电。选择原始 KMP 文件后点「预览转换」。向导从文件读取宽高，旋转角度固定为 0°。MuMu 仅支持预览。选取 JSON 文件后填写源画面的宽高和旋转角度。预览会列出逐项转换结果。导入使用同一份文件和参数。部分转换需要确认，导入副本默认为停用，`vendorOrigin` 会保存省略操作的编号和原因。应用包名用于分类，导入采用工作位置和 ModAVD 的提示样式。雷电受控导出验证了提示偏移会移动标签，客体触摸位置只在一个像素内变化。

在 Windows 上，也可在「读取方式」选「本机模拟器」，依次选择安装目录、源实例和方案。雷电列出所选实例记录的应用在该安装数据目录下的共享自定义 KMP。MuMu 列出属于所选安装的共享 JSON 方案，列表与源实例安装的应用无关。ModAVD 只读取宿主机上的文件。找不到安装、实例或方案时，使用「方案文件」选取原始文件。

| 文件格式 | 可转换的操作 |
| --- | --- |
| 雷电 JSON KMP | 版本字段为 0 的自定义方案，需要确切包名和旋转角度为 0 的固定横屏画面。手填宽高必须与文件相符。使用标准键盘设置时，普通字母键、主键盘数字和空格的三点原地曲线可转换为按住触摸。两点原地曲线的第一个时间字段必须为 0，第二个为 2 至 11 毫秒。 |
| 包含 `info`、`keymaps` 和 `param` 的 MuMu JSON | 可预览识别到的操作。操作行为还需在来源端验证。 |

雷电的 `ClassKeyboardPoint` 在类型为 0、四个按下与松开时长字段均为 0、未配置第二个键时，可转换为定点 `hold`。参考画面使用固定横屏，转换读取 `point` 的工作位置。此类定点操作也支持经过验证的全局设置组合，以及形如 `org.example.*` 的尾部包名通配。通配导入省略 `application.packageName`。在雷电的 2560×1440 探针画面中，D、空格和主键盘 1 的触摸位置与源方案相符，触点持续到松键。

导入字母和数字时，需要确认源与目标都使用美式 QWERTY 键位。命令行选项为 `--keyboard-layout us-qwerty`。空格可直接转换。

命令行预览的 `sourceVersion` 为 `unknown`，因为文件格式不足以确定已安装的模拟器版本。KMP 中的宏、移动曲线、组合键和其他操作不进入候选方案。转换只读取文件。

雷电预览可标记定点、多次轻按、按键引用、松键动作、多指和鼠标输入。能唯一匹配到源方案触发键的引用会显示目标行号。预览结果不包含原始宏文本。

雷电样本中，等待 12、30 或 163 毫秒的两次点按宏仅可预览。密集输入 3 到 6 次按键时，探针记录到 6 到 12 次点按，原厂保留了整批触发。ModAVD 的 `sequence` 会忽略运行期间对同一绑定的重按。预览会指出这类宏的重按行为不兼容。

雷电探针中，单独按左、右中括号分别产生 3、4 个触点。两键重叠时，后按的键会移动双方共享的前三个触点。先松左中括号只抬起前三个触点。先松右中括号会抬起全部四个触点。两行均保留预览。

样本中引用中括号的 A、S 操作在松键时抬起触点，随后执行另一次点按。在两个宿主鼠标位置实测 Q、E 时，首个触点随鼠标位置变化。随后 Q、E 分别建立 3、4 个触点，抬起后再点击同一个固定点。这些操作均保留预览。

雷电 14.0.39.0 原生编辑器保存的默认方向盘可转换为 `ldPlayerJoystick`。源操作必须是 `ClassKeyboardDisc` 类型 0，使用默认键盘设置和四个不同的普通键。转换以源画面宽度计算物理半径，再按画面短边归一化。整个圆必须在画面内。预览会报告越界、其他模式和未知设置。共用按键的可转换操作会因冲突而省略，组合键的第二个键也参与检查。

启用含 `ldPlayerJoystick` 的方案需要支持雷电方向盘的 ModAVD 模拟器。导入副本保持未选中时，旧版模拟器可以继续使用当前的普通方案。选中含新动作的方案后，旧版模拟器会暂停映射，并提示无法读取或应用方案。

旧版管理器会拒绝包含新动作的文件，即使相应方案未被选中。只含旧动作的部分导入仍可在旧版管理器中读取，例如省略越界方向盘后只保留普通按键的方案。

在雷电 14.0.39.0 上验证了 Q、W、空格、1 和 2 的三点原地按住映射。原生编辑器保存的两点样本中，Y 的第二个时间字段为 2 毫秒，J 和 U 为 7 毫秒，I 为 11 毫秒。这些键均按实际按键时长保持触点。两点转换使用这些样本的最小值和最大值作为范围。

命令行从标准输入读取源文件。导入时使用与预览相同的参考画面选项。

```text
modavd keymap preview-import --vendor ldplayer --rotation 0 --keyboard-layout us-qwerty
modavd keymap import 1 --expect-revision 0 --vendor ldplayer --rotation 0 --keyboard-layout us-qwerty --allow-partial
```

从本机安装导入时，依次获取安装、实例和方案。下例将源实例 2 的雷电方案导入 ModAVD 实例 1。

```text
modavd keymap sources --vendor ldplayer
modavd keymap sources --vendor ldplayer --source-install INSTALL
modavd keymap sources --vendor ldplayer --source-install INSTALL --source-index 2
modavd keymap preview-import --vendor ldplayer --source-install INSTALL --source-index 2 --source-file FILE --rotation 0 --keyboard-layout us-qwerty
modavd keymap import 1 --expect-revision 0 --vendor ldplayer --source-install INSTALL --source-index 2 --source-file FILE --source-hash HASH --rotation 0 --keyboard-layout us-qwerty --allow-partial
```

`INSTALL` 和 `FILE` 使用相应查询返回的 `id`，`HASH` 使用预览返回的 `sourceHash`。预览后源文件有变更时，重新预览再导入。
