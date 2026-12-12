package keymap

import (
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

var (
	idPattern      = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)
	packagePattern = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]*(\.[A-Za-z][A-Za-z0-9_]*)+$`)
)

func (d Document) validate() error {
	if d.SchemaVersion != SchemaVersion {
		return invalid("schemaVersion", "不支持此按键映射格式版本")
	}
	if d.Revision < 0 || d.Revision > MaxRevision {
		return invalid("revision", "版本号超出范围")
	}
	if !normalized(d.HintOpacity) {
		return invalid("hintOpacity", "提示透明度必须在 0 到 1 之间")
	}
	if err := validateProfiles(d.Profiles, true); err != nil {
		return err
	}
	if backup := d.ReplacementBackup; backup != nil {
		if backup.ReplacedRevision <= 0 || backup.ReplacedRevision != d.Revision ||
			findProfile(d.Profiles, backup.Profile.ID) < 0 {
			return invalid("replacementBackup", "没有与备份对应的方案版本")
		}
		if err := validateProfiles([]Profile{backup.Profile}, false); err != nil {
			return invalid("replacementBackup", "备份方案无效")
		}
	}
	if d.ActiveProfileID == "" {
		if d.Enabled {
			return invalid("activeProfileId", "启用映射时必须选择方案")
		}
	} else if !slices.ContainsFunc(d.Profiles, func(p Profile) bool { return p.ID == d.ActiveProfileID }) {
		return invalid("activeProfileId", "选择的方案不存在")
	}
	return nil
}

func validateProfiles(profiles []Profile, uniqueNames bool) error {
	if profiles == nil || len(profiles) > maxProfiles {
		return invalid("profiles", "需要方案数组，上限为 128 套")
	}
	ids := make(map[string]bool, len(profiles))
	for i, p := range profiles {
		field := fmt.Sprintf("profiles[%d]", i)
		if !idPattern.MatchString(p.ID) || ids[p.ID] {
			return invalid(field+".id", "标识无效或重复")
		}
		ids[p.ID] = true
		if p.Name == "" || strings.TrimSpace(p.Name) != p.Name || utf8.RuneCountInString(p.Name) > maxName ||
			strings.ContainsFunc(p.Name, unicode.IsControl) {
			return invalid(field+".name", "名称为空、过长或包含控制字符")
		}
		if uniqueNames && slices.ContainsFunc(profiles[:i], func(other Profile) bool { return strings.EqualFold(other.Name, p.Name) }) {
			return invalid(field+".name", "方案名称重复")
		}
		if p.Application != nil && (len(p.Application.PackageName) > 255 || !packagePattern.MatchString(p.Application.PackageName)) {
			return invalid(field+".application.packageName", "Android 包名无效")
		}
		if !validViewport(p.Viewport) {
			return invalid(field+".viewport", "参考画面尺寸、显示器或旋转角度无效")
		}
		if p.VendorOrigin != nil && !p.VendorOrigin.valid() {
			return invalid(field+".vendorOrigin", "厂商导入记录无效")
		}
		if err := p.validateBindings(field); err != nil {
			return err
		}
	}
	return nil
}

func validViewport(v Viewport) bool {
	return v.DisplayID == 0 && v.Width > 0 && v.Height > 0 && v.Width <= 16384 && v.Height <= 16384 &&
		validRotation(v.Rotation)
}

func validRotation(degrees int) bool {
	return slices.Contains([]int{0, 90, 180, 270}, degrees)
}

func (p Profile) validateBindings(field string) error {
	if p.Bindings == nil || len(p.Bindings) > maxBindings {
		return invalid(field+".bindings", "需要绑定数组，每套方案上限为 256 个")
	}
	ids := make(map[string]bool, len(p.Bindings))
	occupied := make(map[triggerMatch]string)
	holdModifiers := make(map[string]string)
	combinationModifiers := make(map[string]string)
	for i, b := range p.Bindings {
		binding := fmt.Sprintf("%s.bindings[%d]", field, i)
		if !idPattern.MatchString(b.ID) || ids[b.ID] {
			return invalid(binding+".id", "标识无效或重复")
		}
		ids[b.ID] = true
		if err := b.Action.validate(binding+".action", p.Viewport); err != nil {
			return err
		}
		triggerField := binding + ".trigger"
		matches, err := b.Trigger.matches(triggerField, b.Action.Type)
		if err != nil {
			return err
		}
		for _, match := range matches {
			if prior, found := occupied[match]; found {
				return triggerConflict(triggerField, prior)
			}
			occupied[match] = b.ID
		}
		if b.Trigger.Mode == "immediateHold" {
			key := b.Trigger.Key
			if prior, found := combinationModifiers[key]; found {
				return triggerConflict(triggerField, prior)
			}
			holdModifiers[key] = b.ID
		}
		for _, key := range b.Trigger.Modifiers {
			if prior, found := holdModifiers[key]; found {
				return triggerConflict(triggerField, prior)
			}
			combinationModifiers[key] = b.ID
		}
	}
	return nil
}

func normalized(n float64) bool { return !math.IsNaN(n) && n >= 0 && n <= 1 }

func point(p []float64) bool { return len(p) == 2 && normalized(p[0]) && normalized(p[1]) }

func duration(n int) bool { return n >= 1 && n <= 10000 }

const (
	maxSequenceSteps      = 64
	maxSequenceDurationMS = 60000
)

func (a Action) validate(field string, v Viewport) error {
	if a.Type != "sequence" && a.Steps != nil {
		return invalid(field+".steps", "只有序列动作支持步骤")
	}
	switch a.Type {
	case "tap", "hold":
		if !point(a.Point) {
			return invalid(field+".point", "位置必须是画面内的归一化坐标")
		}
	case "swipe":
		if !point(a.From) || !point(a.To) || slices.Equal(a.From, a.To) {
			return invalid(field, "滑动起点与终点必须是画面内的不同坐标")
		}
	case "joystick", ldPlayerJoystickAction:
		if !point(a.Center) || !normalized(a.Radius) || a.Radius <= 0 || a.Radius > 0.5 {
			return invalid(field, "摇杆中心或半径无效")
		}
		short := float64(min(v.Width, v.Height))
		xRadius, yRadius := a.Radius*short/float64(v.Width), a.Radius*short/float64(v.Height)
		tolerance := 0.0
		if a.Type == ldPlayerJoystickAction {
			tolerance = 1e-12
		}
		if a.Center[0] < xRadius-tolerance || a.Center[0] > 1-xRadius+tolerance ||
			a.Center[1] < yRadius-tolerance || a.Center[1] > 1-yRadius+tolerance {
			return invalid(field, "摇杆必须完整放在画面内")
		}
	case "systemKey":
		if a.Key != "BACK" && a.Key != "HOME" {
			return invalid(field+".key", "系统动作只支持返回和主页")
		}
	case "sequence":
		if a.Point != nil || a.From != nil || a.To != nil || a.Center != nil || a.Radius != 0 || a.DurationMS != 0 || a.Key != "" {
			return invalid(field, "序列动作只能设置步骤")
		}
		return validateSequence(a.Steps, field+".steps")
	default:
		return invalid(field+".type", "不支持此动作")
	}
	if (a.Type == "tap" || a.Type == "swipe") && !duration(a.DurationMS) {
		return invalid(field+".durationMs", "时长必须是 1 到 10000 毫秒")
	}
	return nil
}

func validateSequence(steps []Step, field string) error {
	if len(steps) < 1 || len(steps) > maxSequenceSteps {
		return invalid(field, "序列必须有 1 到 64 步")
	}
	total := 0
	hasTap := false
	for i, step := range steps {
		stepField := fmt.Sprintf("%s[%d]", field, i)
		switch step.Type {
		case "tap":
			if !point(step.Point) {
				return invalid(stepField+".point", "位置必须是画面内的归一化坐标")
			}
			hasTap = true
		case "wait":
			if step.Point != nil {
				return invalid(stepField+".point", "等待步骤不能设置位置")
			}
		default:
			return invalid(stepField+".type", "序列步骤只支持轻按和等待")
		}
		if !duration(step.DurationMS) {
			return invalid(stepField+".durationMs", "时长必须是 1 到 10000 毫秒")
		}
		total += step.DurationMS
	}
	if !hasTap {
		return invalid(field, "序列至少需要一个轻按步骤")
	}
	if total > maxSequenceDurationMS {
		return invalid(field, "序列总时长不能超过 60000 毫秒")
	}
	return nil
}

const (
	modControl = 1 << iota
	modShift
	modAlt
)

var modifierMasks = map[string]int{"Control": modControl, "Shift": modShift, "Alt": modAlt}

type triggerMatch struct {
	device    string
	code      string
	modifiers int
}

func triggerConflict(field, prior string) error {
	return invalid(field, fmt.Sprintf("与绑定 %q 冲突", prior))
}

func keyboardKey(code string) bool {
	switch code {
	case "Space", "Enter", "Tab", "Escape", "Backspace", "ArrowUp", "ArrowDown", "ArrowLeft", "ArrowRight":
		return true
	}
	return len(code) == 4 && strings.HasPrefix(code, "Key") && code[3] >= 'A' && code[3] <= 'Z' ||
		len(code) == 6 && strings.HasPrefix(code, "Digit") && code[5] >= '0' && code[5] <= '9'
}

func reserved(code string, mods int) bool {
	return code == "Escape" && mods&(modControl|modAlt) != 0 ||
		(code == "Tab" || code == "Space") && mods&modAlt != 0
}

func (t Trigger) matches(field, action string) ([]triggerMatch, error) {
	if action == "sequence" && t.Type != "button" {
		return nil, invalid(field, "序列动作需要按键或鼠标按钮触发")
	}
	if (t.Type == "directional") != (action == "joystick" || action == ldPlayerJoystickAction) {
		return nil, invalid(field, "方向键和摇杆必须成对设置")
	}
	switch t.Type {
	case "button":
		if t.Device == "keyboard" && !keyboardKey(t.Code) ||
			t.Device == "mouse" && !slices.Contains([]string{"MouseRight", "MouseBack", "MouseForward"}, t.Code) ||
			t.Device != "keyboard" && t.Device != "mouse" {
			return nil, invalid(field+".code", "不支持此按键或鼠标按钮")
		}
		mods := 0
		for _, modifier := range t.Modifiers {
			mask := modifierMasks[modifier]
			if mask == 0 || mods&mask != 0 {
				return nil, invalid(field+".modifiers", "修饰键无效或重复")
			}
			mods |= mask
		}
		if t.Device == "keyboard" && reserved(t.Code, mods) {
			return nil, invalid(field, "该组合键由 Windows 保留")
		}
		return []triggerMatch{{device: t.Device, code: t.Code, modifiers: mods}}, nil
	case "modifier":
		if modifierMasks[t.Key] == 0 {
			return nil, invalid(field+".key", "不支持此修饰键")
		}
		if t.Mode == "immediateHold" && action != "hold" ||
			t.Mode == "isolatedTap" && action == "hold" ||
			t.Mode != "immediateHold" && t.Mode != "isolatedTap" {
			return nil, invalid(field+".mode", "单独轻按不能绑定按住，立即按住只能绑定按住")
		}
		return []triggerMatch{{device: "modifier", code: t.Key}}, nil
	case "directional":
		var keys []triggerMatch
		for _, code := range []string{t.Up, t.Down, t.Left, t.Right} {
			match := triggerMatch{device: "keyboard", code: code}
			if !keyboardKey(code) || slices.Contains(keys, match) {
				return nil, invalid(field, "摇杆需要四个不同的普通键")
			}
			keys = append(keys, match)
		}
		return keys, nil
	default:
		return nil, invalid(field+".type", "不支持此触发类型")
	}
}

func (t *Trigger) UnmarshalJSON(data []byte) error {
	type plain Trigger
	if err := json.Unmarshal(data, (*plain)(t)); err != nil {
		return err
	}
	fields := []string{}
	switch t.Type {
	case "button":
		fields = []string{"device", "code", "modifiers"}
	case "modifier":
		fields = []string{"key", "mode"}
	case "directional":
		fields = []string{"up", "down", "left", "right"}
	}
	return variantFields(data, fields)
}

func (a *Action) UnmarshalJSON(data []byte) error {
	type plain Action
	if err := json.Unmarshal(data, (*plain)(a)); err != nil {
		return err
	}
	fields := []string{}
	switch a.Type {
	case "tap":
		fields = []string{"point", "durationMs"}
	case "hold":
		fields = []string{"point"}
	case "swipe":
		fields = []string{"from", "to", "durationMs"}
	case "joystick", ldPlayerJoystickAction:
		fields = []string{"center", "radius"}
	case "systemKey":
		fields = []string{"key"}
	case "sequence":
		fields = []string{"steps"}
	}
	return variantFields(data, fields)
}

func (s *Step) UnmarshalJSON(data []byte) error {
	type plain Step
	if err := json.Unmarshal(data, (*plain)(s)); err != nil {
		return err
	}
	fields := []string{"durationMs"}
	if s.Type == "tap" {
		fields = append(fields, "point")
	}
	return variantFields(data, fields)
}

func variantFields(data []byte, allowed []string) error {
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(data, &keys); err != nil {
		return err
	}
	for key := range keys {
		if key != "type" && !slices.Contains(allowed, key) {
			return fmt.Errorf("field %q is not allowed for this type", key)
		}
	}
	return nil
}
