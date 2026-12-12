package keymap

import (
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
)

var set1Letters = [26]int{
	0x1e, 0x30, 0x2e, 0x20, 0x12, 0x21, 0x22, 0x23, 0x17, 0x24, 0x25, 0x26, 0x32,
	0x31, 0x18, 0x19, 0x10, 0x13, 0x1f, 0x14, 0x16, 0x2f, 0x11, 0x2d, 0x15, 0x2c,
}

func vendorVKey(vk int) (string, int) {
	switch {
	case vk >= 'A' && vk <= 'Z':
		return "Key" + string(rune(vk)), set1Letters[vk-'A']
	case vk >= '1' && vk <= '9':
		return "Digit" + string(rune(vk)), vk - '1' + 2
	case vk == '0':
		return "Digit0", 0xb
	case vk == 32:
		return "Space", 0x39
	default:
		return "", 0
	}
}

func ldPlayerDisplayKey(vk int) string {
	switch vk {
	case 1:
		return "MouseLeft"
	case 2:
		return "MouseRight"
	case 4:
		return "MouseMiddle"
	case 5:
		return "MouseBack"
	case 6:
		return "MouseForward"
	case 219:
		return "BracketLeft"
	case 221:
		return "BracketRight"
	default:
		key, _ := vendorVKey(vk)
		return key
	}
}

func parseMuMu(body vendorObject) ([]vendorControl, error) {
	rows, rowsOK := body.arrays("keymaps")
	_, infoOK := body.object("info")
	_, paramOK := body.object("param")
	if !rowsOK || !infoOK || !paramOK || len(body) != 3 {
		return nil, invalid("vendor", "无法识别此 MuMu JSON 方案")
	}
	controls := make([]vendorControl, 0, len(rows))
	for i, row := range rows {
		field := fmt.Sprintf("keymaps[%d]", i)
		kind, ok := row.text("type")
		if !ok || kind == "" {
			return nil, invalid(field+".type", "厂商操作缺少有效类型")
		}
		control := vendorControl{kind: muMuKind(kind), reason: VendorUnsupportedAction}
		key, _ := row.object("key")
		control.key = muMuKey(key)
		if kind == "Click" {
			control.features = []string{"fixed_point"}
			err := checkMuMuPoint(row, field)
			if err != nil {
				return nil, err
			}
			switch {
			case control.key == "":
				control.reason = VendorUnsupportedTrigger
			case len(key) != 4 || !clickFields(row):
				control.reason = VendorUnsupportedOptions
			default:
				control.reason = VendorUnverifiedBehavior
			}
		}
		controls = append(controls, control)
	}
	return controls, nil
}

func clickFields(row vendorObject) bool {
	for field := range row {
		switch field {
		case "type", "key", "rel_work_position", "icon", "editor_icon_scale":
		default:
			return false
		}
	}
	return true
}

func checkMuMuPoint(row vendorObject, field string) error {
	position, ok := row.object("rel_work_position")
	if !ok || len(position) != 2 || !position.has("rel_x", "rel_y") {
		return invalid(field+".rel_work_position", "厂商操作的位置无效")
	}
	var x, y float64
	if json.Unmarshal(position["rel_x"], &x) != nil || json.Unmarshal(position["rel_y"], &y) != nil ||
		!normalized(x) || !normalized(y) {
		return invalid(field+".rel_work_position", "厂商操作的位置无效")
	}
	return nil
}

func muMuKey(key vendorObject) string {
	device, _ := key.text("device")
	vk, validVK := key.integer("virtual_key")
	scan, validScan := key.integer("scan_code")
	_, textOK := key.text("text")
	code, expected := vendorVKey(vk)
	if code != "" && device == "keyboard" && validVK && validScan && textOK && scan == expected {
		return code
	}
	return ""
}

func muMuKind(kind string) string {
	switch kind {
	case "Click", "Macro", "Joystick", "Aim", "Combo", "Repeat", "Swipe":
		return kind
	default:
		return "unknown"
	}
}

func parseLDPlayer(body vendorObject, opts VendorOptions) (vendorProfile, error) {
	rows, rowsOK := body.arrays("keyboardMappings")
	info, infoOK := body.object("configInfo")
	config, configOK := body.object("keyboardConfig")
	version, versionOK := info.integer("version")
	if !rowsOK || !infoOK || !configOK || !versionOK || version != 0 || len(body) != 3 {
		return vendorProfile{}, invalid("vendor", "无法识别此雷电 KMP 方案")
	}
	sourceViewport, err := ldPlayerViewport(info, opts.Viewport)
	if err != nil {
		return vendorProfile{}, err
	}
	application, packageMatch := ldPlayerApplication(info)
	standard := sourceViewport.Width != 0 && application != nil && ldPlayerStandard(config)
	wheelStandard := standard && ldPlayerWheelDefaults(config)
	oneShotStandard := sourceViewport.Width != 0 && packageMatch && ldPlayerOneShotConfig(config)
	controls := make([]vendorControl, 0, len(rows))
	for i, row := range rows {
		field := "keyboardMappings[" + strconv.Itoa(i) + "]"
		kind, classOK := row.text("class")
		data, dataOK := row.object("data")
		if !classOK || kind == "" || !dataOK {
			return vendorProfile{}, invalid(field, "厂商操作缺少有效类型")
		}
		control := vendorControl{kind: ldKind(kind), reason: VendorUnsupportedAction, directionKeys: ldPlayerDirectionKeys(data)}
		vk, _ := data.integer("key")
		key, _ := vendorVKey(vk)
		control.key = ldPlayerDisplayKey(vk)
		secondVK, _ := data.integer("secondKey")
		control.secondKey = ldPlayerDisplayKey(secondVK)
		rowStandard := oneShotStandard && len(row) == 2
		switch kind {
		case "ClassKeyboardDisc":
			control.action, control.reason = ldPlayerWheel(data, sourceViewport, wheelStandard && len(row) == 2,
				len(control.directionKeys), opts.KeyboardLayout)
		case "ClassKeyboardCurve":
			point, curveReason, err := ldPlayerPoint(data, field)
			if err != nil {
				return vendorProfile{}, err
			}
			switch {
			case curveReason != "":
				control.reason = curveReason
			case !standard || len(row) != 2:
				control.reason = VendorUnsupportedOptions
			case key == "":
				control.reason = VendorUnsupportedTrigger
			case !ldPlayerOrdinary(data):
				control.reason = VendorUnsupportedOptions
			case control.key != "Space" && opts.KeyboardLayout != VendorUSQWERTY:
				control.reason = VendorLayoutRequired
			default:
				control.reason = ""
				control.action = &Action{Type: "hold", Point: point}
			}
		case "ClassKeyboardPoint":
			control.features = []string{"fixed_point"}
			control.action, control.reason = ldPlayerFixedPoint(data, rowStandard, key, opts.KeyboardLayout)
		case "ClassKeyboardMacros":
			lines := ldPlayerMacroLines(data)
			control.features, control.references = ldPlayerMacroFeatures(lines)
			control.reason = ldPlayerMacroOmission(data, lines, sourceViewport, rowStandard, key, opts.KeyboardLayout)
		}
		if vk >= 1 && vk <= 6 && control.key != "" && !slices.Contains(control.features, "mouse_input") {
			control.features = append(control.features, "mouse_input")
		}
		controls = append(controls, control)
	}
	return vendorProfile{viewport: sourceViewport, application: application, controls: controls}, nil
}

func ldPlayerWheelDefaults(config vendorObject) bool {
	if !ldPlayerPair(config, "mouseCenter", 5000, 5000) || !ldPlayerPair(config, "cancelPoint", 0, 0) {
		return false
	}
	duration, durationOK := config.integer("advertiseDuration")
	message, messageOK := config.text("advertiseText")
	return string(config["advertising"]) == "false" && durationOK && duration == 5000 && messageOK && message == ""
}

func ldPlayerPair(data vendorObject, field string, x, y int) bool {
	pair, ok := data.object(field)
	px, xOK := pair.integer("x")
	py, yOK := pair.integer("y")
	return ok && len(pair) == 2 && xOK && yOK && px == x && py == y
}

func ldPlayerWheel(data vendorObject, view Viewport, standard bool, keyCount int, layout VendorKeyboardLayout) (*Action, VendorReason) {
	mode, modeOK := data.integer("type")
	if !modeOK || mode != 0 {
		return nil, VendorUnsupportedAction
	}
	if !standard || !ldPlayerWheelFields(data) {
		return nil, VendorUnsupportedOptions
	}
	if keyCount != 4 {
		return nil, VendorUnsupportedTrigger
	}
	origin, originOK := data.object("origin")
	x, xOK := origin.integer("x")
	y, yOK := origin.integer("y")
	radius, radiusOK := data.integer("radius")
	if !originOK || len(origin) != 2 || !xOK || !yOK || !radiusOK {
		return nil, VendorInvalidGeometry
	}
	action := Action{Type: ldPlayerJoystickAction, Center: []float64{float64(x) / 10000, float64(y) / 10000},
		Radius: float64(radius) * float64(view.Width) / (10000 * float64(min(view.Width, view.Height)))}
	if action.validate("action", view) != nil {
		return nil, VendorInvalidGeometry
	}
	if layout != VendorUSQWERTY {
		return nil, VendorLayoutRequired
	}
	return &action, ""
}

func ldPlayerWheelFields(data vendorObject) bool {
	extra, extraOK := data.text("extraData")
	if !extraOK || extra != "" {
		return false
	}
	for name := range data {
		switch name {
		case "type", "origin", "radius", "upKey", "downKey", "leftKey", "rightKey", "extraData", "hintVisible", "hintOffset":
		case "description", "moreDescription":
			if _, ok := data.text(name); !ok {
				return false
			}
		default:
			return false
		}
	}
	return ldPlayerHints(data)
}

func ldPlayerApplication(info vendorObject) (*Application, bool) {
	for name := range info {
		switch name {
		case "version", "versionMessage", "packageNameType", "packageNamePattern", "resolutionType", "resolutionPattern",
			"priority", "search", "uniqueness":
		default:
			return nil, false
		}
	}
	for _, field := range []string{"versionMessage", "search", "uniqueness"} {
		if info.has(field) {
			if value, ok := info.text(field); !ok || value != "" {
				return nil, false
			}
		}
	}
	if info.has("priority") {
		if value, ok := info.integer("priority"); !ok || value != 0 {
			return nil, false
		}
	}
	packageType, packageOK := info.integer("packageNameType")
	packageName, nameOK := info.text("packageNamePattern")
	if !packageOK || !nameOK || len(packageName) > 255 {
		return nil, false
	}
	if packageType == 0 && packagePattern.MatchString(packageName) {
		return &Application{PackageName: packageName}, true
	}
	prefix, wildcard := strings.CutSuffix(packageName, ".*")
	return nil, packageType == 1 && wildcard && packagePattern.MatchString(prefix)
}

func ldPlayerViewport(info vendorObject, requested Viewport) (Viewport, error) {
	if resolutionType, ok := info.integer("resolutionType"); !ok || resolutionType != 1 {
		return Viewport{}, nil
	}
	resolution, _ := info.object("resolutionPattern")
	width, widthOK := resolution.integer("width")
	height, heightOK := resolution.integer("height")
	source := Viewport{Width: width, Height: height}
	explicit := requested.Width != 0 || requested.Height != 0
	if !widthOK || !heightOK || len(resolution) != 2 || !validViewport(source) ||
		width <= height || requested.Rotation != 0 ||
		(explicit && (width != requested.Width || height != requested.Height)) {
		return Viewport{}, invalid("viewport", "源方案的宽高或方向与参考画面不符")
	}
	return source, nil
}

func ldPlayerStandard(config vendorObject) bool {
	extra, extraOK := config.text("extraData")
	cursor, cursorOK := config.text("cursor")
	if !extraOK || extra != "" || !cursorOK || (cursor != "" && cursor != "lolCursor") {
		return false
	}
	for _, field := range []string{"discType", "cancelKey", "cancelMode", "mouseScrollType"} {
		if n, ok := config.integer(field); !ok || n != 0 {
			return false
		}
	}
	for field := range config {
		switch field {
		case "mouseCenter", "mouseScrollType", "discType", "advertising", "advertiseDuration", "advertiseText",
			"cancelPoint", "cancelKey", "cancelMode", "cursor", "extraData":
		default:
			return false
		}
	}
	if raw, found := config["advertising"]; found {
		var ads bool
		if json.Unmarshal(raw, &ads) != nil || ads {
			return false
		}
	}
	return true
}

func ldPlayerOrdinary(data vendorObject) bool {
	second, secondOK := data.integer("secondKey")
	extra, extraOK := data.text("extraData")
	if !secondOK || second != 0 || !extraOK || extra != "" {
		return false
	}
	for name := range data {
		switch name {
		case "key", "secondKey", "curve", "extraData", "description", "moreDescription", "hintVisible", "hintOffset":
		default:
			return false
		}
	}
	return ldPlayerHints(data)
}

func ldPlayerHints(data vendorObject) bool {
	if raw, found := data["hintVisible"]; found {
		var visible bool
		if json.Unmarshal(raw, &visible) != nil {
			return false
		}
	}
	if data.has("hintOffset") {
		hint, ok := data.object("hintOffset")
		_, xOK := hint.integer("x")
		_, yOK := hint.integer("y")
		if !ok || len(hint) != 2 || !xOK || !yOK {
			return false
		}
	}
	return true
}

func ldPlayerPoint(data vendorObject, field string) ([]float64, VendorReason, error) {
	curve, ok := data.arrays("curve")
	if !ok || len(curve) < 2 {
		return nil, "", invalid(field+".curve", "厂商操作的位置无效")
	}
	var startX, startY int
	stationary := true
	previous := 0
	for i, point := range curve {
		x, xOK := point.integer("x")
		y, yOK := point.integer("y")
		timing, timingOK := point.integer("timing")
		if !xOK || !yOK || !timingOK || len(point) != 3 || x < 0 || x > 10000 || y < 0 || y > 10000 || timing < previous {
			return nil, "", invalid(field+".curve", "厂商操作的位置无效")
		}
		if i == 0 {
			startX, startY = x, y
			stationary = timing == 0
		} else if x != startX || y != startY || timing == previous {
			stationary = false
		}
		previous = timing
	}
	if !stationary {
		return nil, VendorUnsupportedAction, nil
	}
	// Native stationary two-point holds were verified at 2, 7, and 11 ms.
	if len(curve) != 3 && (len(curve) != 2 || previous < 2 || previous > 11) {
		return nil, VendorUnverifiedBehavior, nil
	}
	return []float64{float64(startX) / 10000, float64(startY) / 10000}, "", nil
}

func ldKind(kind string) string {
	switch kind {
	case "ClassKeyboardCurve", "ClassKeyboardPoint", "ClassKeyboardMacros", "ClassKeyboardDirection", "ClassKeyboardDisc", "ClassMouseDrag", "ClassMouseDisc":
		return kind
	default:
		return "unknown"
	}
}

func ldPlayerDirectionKeys(data vendorObject) []string {
	var keys []string
	for _, field := range []string{"upKey", "downKey", "leftKey", "rightKey"} {
		vk, _ := data.integer(field)
		code, _ := vendorVKey(vk)
		if code != "" && !slices.Contains(keys, code) {
			keys = append(keys, code)
		}
	}
	return keys
}
