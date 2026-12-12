package keymap

import (
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strconv"
)

type VendorSource string

const (
	VendorMuMu     VendorSource = "mumu"
	VendorLDPlayer VendorSource = "ldplayer"
)

type VendorFamily string

const (
	FamilyMuMuJSON    VendorFamily = "mumu-keymaps-json"
	FamilyLDPlayerKMP VendorFamily = "ldplayer-keyboard-mappings-json"
)

type VendorReason string

const (
	VendorUnsupportedAction     VendorReason = "unsupported_action"
	VendorUnsupportedTrigger    VendorReason = "unsupported_trigger"
	VendorUnsupportedOptions    VendorReason = "unsupported_options"
	VendorTriggerConflict       VendorReason = "trigger_conflict"
	VendorUnverifiedBehavior    VendorReason = "unverified_behavior"
	VendorIncompatibleRetrigger VendorReason = "incompatible_retrigger"
	VendorLayoutRequired        VendorReason = "keyboard_layout_required"
	VendorInvalidGeometry       VendorReason = "invalid_geometry"
)

type VendorKeyboardLayout string

const VendorUSQWERTY VendorKeyboardLayout = "us-qwerty"

type VendorOptions struct {
	Source         VendorSource
	Viewport       Viewport
	KeyboardLayout VendorKeyboardLayout
}

func ParseVendorOptions(source, width, height, rotation, layout string) (VendorOptions, error) {
	deg, err := strconv.Atoi(rotation)
	if err != nil || !validRotation(deg) {
		return VendorOptions{}, invalid("viewport", "请提供有效的源方案参考画面")
	}
	opts := VendorOptions{Source: VendorSource(source), Viewport: Viewport{Rotation: deg}, KeyboardLayout: VendorKeyboardLayout(layout)}
	if !validVendorLayout(opts) {
		return VendorOptions{}, invalid("keyboardLayout", "不支持此厂商方案的键盘布局")
	}
	if opts.Source == VendorLDPlayer && width == "" && height == "" {
		return opts, nil
	}
	w, widthErr := strconv.Atoi(width)
	h, heightErr := strconv.Atoi(height)
	opts.Viewport.Width, opts.Viewport.Height = w, h
	if widthErr != nil || heightErr != nil || !validViewport(opts.Viewport) {
		return VendorOptions{}, invalid("viewport", "请提供有效的源方案参考画面")
	}
	return opts, nil
}

type VendorOmission struct {
	Row    int          `json:"row"`
	Reason VendorReason `json:"reason"`
}

type VendorOrigin struct {
	Source  VendorSource     `json:"source"`
	Family  VendorFamily     `json:"family"`
	Omitted []VendorOmission `json:"omitted"`
}

type VendorRow struct {
	Row        int               `json:"row"`
	Kind       string            `json:"kind"`
	Key        string            `json:"key,omitempty"`
	SecondKey  string            `json:"secondKey,omitempty"`
	Keys       []string          `json:"keys,omitempty"`
	Supported  bool              `json:"supported"`
	Reason     VendorReason      `json:"reason,omitempty"`
	Features   []string          `json:"features,omitempty"`
	References []VendorReference `json:"references,omitempty"`
}

type VendorReference struct {
	Key string `json:"key"`
	Row int    `json:"row,omitempty"`
}

type VendorPreview struct {
	Source        VendorSource `json:"source"`
	Family        VendorFamily `json:"family"`
	SourceVersion string       `json:"sourceVersion"`
	SourceHash    string       `json:"sourceHash,omitempty"`
	Viewport      *Viewport    `json:"viewport,omitempty"`
	Rows          []VendorRow  `json:"rows"`
	Candidate     *Exchange    `json:"candidate,omitempty"`
	Partial       bool         `json:"partial"`
}

type vendorProfile struct {
	viewport    Viewport
	application *Application
	controls    []vendorControl
}

type vendorControl struct {
	kind          string
	key           string
	secondKey     string
	directionKeys []string
	action        *Action
	reason        VendorReason
	features      []string
	references    []string
}

// PreviewVendor converts only controls whose trigger and action semantics are known.
func PreviewVendor(r io.Reader, opts VendorOptions) (VendorPreview, error) {
	family := vendorFamily(opts.Source)
	if family == "" {
		return VendorPreview{}, invalid("vendor", "不支持此厂商格式")
	}
	if !validVendorLayout(opts) {
		return VendorPreview{}, invalid("keyboardLayout", "不支持此厂商方案的键盘布局")
	}
	v := opts.Viewport
	derive := opts.Source == VendorLDPlayer && v.Width == 0 && v.Height == 0 &&
		v.DisplayID == 0 && validRotation(v.Rotation)
	if !derive && !validViewport(v) {
		return VendorPreview{}, invalid("viewport", "请提供有效的源方案参考画面")
	}
	var body vendorObject
	if err := decode(r, &body); err != nil {
		return VendorPreview{}, err
	}
	profile := vendorProfile{viewport: opts.Viewport}
	var err error
	switch opts.Source {
	case VendorMuMu:
		profile.controls, err = parseMuMu(body)
	case VendorLDPlayer:
		profile, err = parseLDPlayer(body, opts)
	}
	if err != nil {
		return VendorPreview{}, err
	}
	return buildVendorPreview(opts.Source, family, profile)
}

func validVendorLayout(opts VendorOptions) bool {
	return opts.KeyboardLayout == "" || (opts.Source == VendorLDPlayer && opts.KeyboardLayout == VendorUSQWERTY)
}

func vendorFamily(source VendorSource) VendorFamily {
	switch source {
	case VendorMuMu:
		return FamilyMuMuJSON
	case VendorLDPlayer:
		return FamilyLDPlayerKMP
	default:
		return ""
	}
}

func buildVendorPreview(source VendorSource, family VendorFamily, input vendorProfile) (VendorPreview, error) {
	result := VendorPreview{Source: source, Family: family, SourceVersion: "unknown", Rows: make([]VendorRow, 0, len(input.controls))}
	if validViewport(input.viewport) {
		result.Viewport = &input.viewport
	}
	origin := VendorOrigin{Source: source, Family: family}
	profile := Profile{ID: "vendor-import", Name: vendorName(source), Application: input.application, Viewport: input.viewport, Bindings: []Binding{}}
	counts := make(map[string]int)
	primaryRows := make(map[string]int)
	for i, control := range input.controls {
		if control.key != "" {
			counts[control.key]++
			primaryRows[control.key] = i + 1
		}
		if control.secondKey != "" && control.secondKey != control.key {
			counts[control.secondKey]++
		}
		for _, key := range control.directionKeys {
			if key != control.key && key != control.secondKey {
				counts[key]++
			}
		}
	}
	for i, control := range input.controls {
		row := VendorRow{Row: i + 1, Kind: control.kind, Key: control.key, SecondKey: control.secondKey,
			Keys: control.directionKeys, Reason: control.reason, Features: control.features}
		for _, key := range control.references {
			reference := VendorReference{Key: key}
			if counts[key] == 1 {
				reference.Row = primaryRows[key]
			}
			row.References = append(row.References, reference)
		}
		if control.action != nil {
			if counts[control.key] > 1 || slices.ContainsFunc(control.directionKeys, func(key string) bool { return counts[key] > 1 }) {
				row.Reason = VendorTriggerConflict
			} else {
				row.Supported = true
				trigger := Trigger{Type: "button", Device: "keyboard", Code: control.key}
				if control.action.Type == ldPlayerJoystickAction {
					keys := control.directionKeys
					trigger = Trigger{Type: "directional", Up: keys[0], Down: keys[1], Left: keys[2], Right: keys[3]}
				}
				profile.Bindings = append(profile.Bindings, Binding{ID: fmt.Sprintf("vendor-%d", row.Row), Trigger: trigger, Action: *control.action})
			}
		}
		if !row.Supported {
			storedReason := row.Reason
			switch storedReason {
			case VendorInvalidGeometry:
				storedReason = VendorUnsupportedOptions
			case VendorIncompatibleRetrigger:
				storedReason = VendorUnsupportedAction
			}
			origin.Omitted = append(origin.Omitted, VendorOmission{Row: row.Row, Reason: storedReason})
		}
		result.Rows = append(result.Rows, row)
	}
	result.Partial = len(origin.Omitted) > 0
	if len(profile.Bindings) > 0 {
		if result.Partial {
			profile.VendorOrigin = &origin
		}
		profiles := []Profile{profile}
		if err := validateProfiles(profiles, false); err != nil {
			return VendorPreview{}, err
		}
		result.Candidate = &Exchange{Format: ExchangeFormat, SchemaVersion: SchemaVersion, Profiles: profiles}
	}
	return result, nil
}

func vendorName(source VendorSource) string {
	if source == VendorMuMu {
		return "MuMu"
	}
	return "LDPlayer"
}

// Importable requires explicit consent whenever the source contains omitted rows.
func (p VendorPreview) Importable(allowPartial bool) (Exchange, error) {
	if p.Candidate == nil {
		return Exchange{}, invalid("vendor", "没有可转换的操作")
	}
	if p.Partial && !allowPartial {
		return Exchange{}, invalid("allowPartial", "存在无法转换的操作，需确认仅导入可用项")
	}
	return *p.Candidate, nil
}

func (o VendorOrigin) valid() bool {
	if family := vendorFamily(o.Source); family == "" || family != o.Family ||
		len(o.Omitted) == 0 || len(o.Omitted) > maxBindings {
		return false
	}
	previous := 0
	for _, omission := range o.Omitted {
		if omission.Row <= previous || omission.Row > maxBindings {
			return false
		}
		previous = omission.Row
		switch omission.Reason {
		case VendorUnsupportedAction, VendorUnsupportedTrigger, VendorUnsupportedOptions, VendorTriggerConflict,
			VendorUnverifiedBehavior, VendorLayoutRequired:
		default:
			return false
		}
	}
	return true
}

type vendorObject map[string]json.RawMessage

func (o vendorObject) has(fields ...string) bool {
	for _, field := range fields {
		if _, found := o[field]; !found {
			return false
		}
	}
	return true
}

func (o vendorObject) arrays(field string) ([]vendorObject, bool) {
	var rows []vendorObject
	err := json.Unmarshal(o[field], &rows)
	return rows, err == nil && len(rows) > 0 && len(rows) <= maxBindings
}

func (o vendorObject) object(field string) (vendorObject, bool) {
	var value vendorObject
	err := json.Unmarshal(o[field], &value)
	return value, err == nil && value != nil
}

func (o vendorObject) text(field string) (string, bool) {
	var value string
	err := json.Unmarshal(o[field], &value)
	return value, err == nil
}

func (o vendorObject) integer(field string) (int, bool) {
	var value int
	err := json.Unmarshal(o[field], &value)
	return value, err == nil
}
