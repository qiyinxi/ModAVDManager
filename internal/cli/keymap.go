package cli

import (
	"strconv"

	"modavd/internal/errs"
	"modavd/internal/keymap"
)

var keymapCommand = &command{
	name:     "keymap",
	args:     "version | validate [--exchange] | get <i> | save <i> --expect-revision N | import <i> --expect-revision N | replace <i> --expect-revision N --profile ID | undo-replace <i> --expect-revision N | export <i> [--profile ID] | sources [--vendor ID [--source-install ID [--source-index N]]] | preview-import --vendor ID [--width W --height H] --rotation R [--keyboard-layout us-qwerty]",
	summary:  "管理实例的按键方案",
	details:  "get 读取实例文件。save 从标准输入读入完整草稿，import 从标准输入读入原生交换文件并添加独立副本。replace 替换指定方案并保留一次撤销，undo-replace 恢复方案。export 导出方案。validate 校验标准输入，--exchange 校验原生交换文件。命令输出 UTF-8 JSON。sources 逐级列出本机厂商安装、实例和方案。preview-import 从标准输入预览，或使用 --source-install、--source-index 和 --source-file 选择本机方案。import 复用预览选项，本机方案还需要 --source-hash，部分转换须加 --allow-partial。",
	posNames: []string{"操作", "实例编号"},
	minPos:   1,
	maxPos:   2,
	flags: []flagSpec{
		{"expect-revision", kindString, "N", "读取时的版本号"},
		{"profile", kindString, "ID", "要导出或替换的方案 ID"},
		{"exchange", kindBool, "", "校验原生交换文件"},
		{"vendor", kindString, "mumu|ldplayer", "厂商方案来源"},
		{"source-install", kindString, "ID", "厂商安装 ID"},
		{"source-index", kindString, "N", "厂商实例编号"},
		{"source-file", kindString, "ID", "本机厂商方案 ID"},
		{"source-hash", kindString, "SHA256", "预览返回的源方案校验值"},
		{"width", kindString, "W", "源方案画面宽度"},
		{"height", kindString, "H", "源方案画面高度"},
		{"rotation", kindString, "R", "源方案画面旋转角度"},
		{"keyboard-layout", kindString, "us-qwerty", "确认源和目标使用美式 QWERTY 键盘布局"},
		{"allow-partial", kindBool, "", "确认只导入可转换的厂商操作"},
	},
	dataOutput: true,
	final:      true,
	run:        runKeymap,
}

func runKeymap(c *cmdCtx) (any, error) {
	inv := c.inv
	action := inv.pos[0]
	switch action {
	case "version", "validate", "get", "save", "import", "replace", "undo-replace", "export", "preview-import", "sources":
	default:
		return nil, errs.New(errs.Usage, "不认识的按键方案操作").WithAdvice(inv.cmd.usageAdvice())
	}
	needsInstance := action != "version" && action != "validate" && action != "preview-import" && action != "sources"
	needsInput := action == "validate" || action == "save" || action == "import" || action == "replace" || action == "preview-import"
	writes := action == "save" || action == "import" || action == "replace" || action == "undo-replace"
	profile := inv.strOpt("profile")
	vendor := inv.isSet("vendor")
	selection := keymap.VendorSelection{
		Install: inv.strOpt("source-install"), Index: inv.strOpt("source-index"),
		File: inv.strOpt("source-file"), Hash: inv.strOpt("source-hash"),
	}
	selected := inv.isSet("source-install") || inv.isSet("source-index") || inv.isSet("source-file") || inv.isSet("source-hash")
	reference := inv.isSet("width") || inv.isSet("height") || inv.isSet("rotation") || inv.isSet("keyboard-layout")
	if (len(inv.pos) == 2) != needsInstance || inv.isSet("expect-revision") != writes ||
		inv.isSet("exchange") && action != "validate" || inv.isSet("profile") && action != "export" && action != "replace" ||
		(inv.isSet("profile") || action == "replace") && profile == "" ||
		vendor && action != "preview-import" && action != "import" && action != "sources" ||
		!vendor && (reference || action == "preview-import") ||
		selected && !vendor ||
		action == "sources" && (reference || inv.isSet("source-file") || inv.isSet("source-hash")) ||
		inv.isSet("source-install") && selection.Install == "" || inv.isSet("source-index") && selection.Index == "" ||
		inv.isSet("source-file") && selection.File == "" || inv.isSet("source-hash") && selection.Hash == "" ||
		inv.isSet("allow-partial") && (!vendor || action != "import") {
		return nil, errs.New(errs.Usage, "按键方案操作的参数不匹配").WithAdvice(inv.cmd.usageAdvice())
	}
	if needsInput && !selected && c.deps.stdinTerminal(c.stdin) {
		return nil, errs.New(errs.Usage, "请从标准输入传入 UTF-8 JSON 文件")
	}
	if action == "version" {
		return struct {
			SchemaVersion int `json:"schemaVersion"`
			MaxBytes      int `json:"maxBytes"`
		}{keymap.SchemaVersion, keymap.MaxBytes}, nil
	}
	if action == "sources" {
		return keymap.ListVendorSources(inv.strOpt("vendor"), selection.Install, selection.Index)
	}
	var opts keymap.VendorOptions
	if vendor {
		var err error
		opts, err = keymap.ParseVendorOptions(inv.strOpt("vendor"), inv.strOpt("width"), inv.strOpt("height"), inv.strOpt("rotation"), inv.strOpt("keyboard-layout"))
		if err != nil {
			return nil, err
		}
		if action == "preview-import" {
			return selection.Preview(c.stdin, opts, false)
		}
	}
	if action == "validate" {
		if inv.boolOpt("exchange") {
			return keymap.DecodeExchange(c.stdin)
		}
		return keymap.DecodeDocument(c.stdin)
	}

	i, err := parseIndex(inv.pos[1])
	if err != nil {
		return nil, err
	}
	var expected int64
	if writes {
		expected, err = strconv.ParseInt(inv.strOpt("expect-revision"), 10, 64)
		if err != nil || expected < 0 || expected > keymap.MaxRevision {
			return nil, errs.New(errs.InvalidArgument, "预期版本号超出范围")
		}
	}
	r, err := c.deps.resolveRoot(inv.root)
	if err != nil {
		return nil, err
	}
	switch action {
	case "get":
		return keymap.Load(r, i)
	case "save":
		doc, err := keymap.DecodeDraft(c.stdin)
		if err != nil {
			return nil, err
		}
		return keymap.Save(c.ctx, r, i, expected, doc)
	case "import", "replace":
		var exchange keymap.Exchange
		if vendor {
			preview, err := selection.Preview(c.stdin, opts, true)
			if err != nil {
				return nil, err
			}
			exchange, err = preview.Importable(inv.boolOpt("allow-partial"))
			if err != nil {
				return nil, err
			}
			return keymap.Import(c.ctx, r, i, expected, exchange)
		}
		exchange, err := keymap.DecodeExchange(c.stdin)
		if err != nil {
			return nil, err
		}
		if action == "replace" {
			return keymap.Replace(c.ctx, r, i, expected, profile, exchange)
		}
		return keymap.Import(c.ctx, r, i, expected, exchange)
	case "undo-replace":
		return keymap.UndoReplacement(c.ctx, r, i, expected)
	case "export":
		doc, err := keymap.Load(r, i)
		if err != nil {
			return nil, err
		}
		return keymap.Export(doc, profile)
	default:
		panic("keymap action was already validated")
	}
}
