package keymap

import (
	"slices"
	"strconv"
	"strings"
)

func ldPlayerOneShotConfig(config vendorObject) bool {
	if ldPlayerStandard(config) {
		mouseCenter := !config.has("mouseCenter") || ldPlayerPair(config, "mouseCenter", 5000, 5000)
		cancelPoint := !config.has("cancelPoint") || ldPlayerPair(config, "cancelPoint", 0, 0)
		advertiseDuration, durationOK := config.integer("advertiseDuration")
		advertiseText, textOK := config.text("advertiseText")
		return mouseCenter && cancelPoint &&
			(!config.has("advertiseDuration") || durationOK && advertiseDuration == 5000) &&
			(!config.has("advertiseText") || textOK && advertiseText == "")
	}
	// These settings occur together in the KMP used for the fixed-point and
	// single-run macro tests. Other converters retain their own defaults.
	scroll, scrollOK := config.integer("mouseScrollType")
	latency, latencyOK := config.integer("hireslatency")
	cursor, cursorOK := config.text("cursor")
	if !scrollOK || scroll != 2 || !latencyOK || latency != 0 || !cursorOK || cursor != "lolCursor" ||
		string(config["advertising"]) != "true" || len(config) != 12 {
		return false
	}
	ordinary := make(vendorObject, len(config)-1)
	for field, value := range config {
		ordinary[field] = value
	}
	delete(ordinary, "hireslatency")
	ordinary["mouseScrollType"] = []byte("0")
	ordinary["advertising"] = []byte("false")
	return ldPlayerStandard(ordinary) && ldPlayerWheelDefaults(ordinary)
}

func ldPlayerOneShotFields(data vendorObject, allowed ...string) bool {
	second, secondOK := data.integer("secondKey")
	extra, extraOK := data.text("extraData")
	if !secondOK || second != 0 || !extraOK || extra != "" || !ldPlayerHints(data) {
		return false
	}
	for name := range data {
		switch name {
		case "key", "secondKey", "extraData", "hintVisible", "hintOffset":
		case "description", "moreDescription":
			if _, ok := data.text(name); !ok {
				return false
			}
		default:
			if !slices.Contains(allowed, name) {
				return false
			}
		}
	}
	return true
}

func ldPlayerPosition(data vendorObject, field string) ([]float64, bool) {
	position, ok := data.object(field)
	x, xOK := position.integer("x")
	y, yOK := position.integer("y")
	if !ok || len(position) != 2 || !xOK || !yOK || x < 0 || x > 10000 || y < 0 || y > 10000 {
		return nil, false
	}
	return []float64{float64(x) / 10000, float64(y) / 10000}, true
}

func ldPlayerFixedPoint(data vendorObject, standard bool, key string, layout VendorKeyboardLayout) (*Action, VendorReason) {
	mode, ok := data.integer("type")
	if !ok || mode != 0 {
		return nil, VendorUnsupportedAction
	}
	if !standard || !ldPlayerOneShotFields(data, "point", "type", "downDuration", "upDuration", "downDurationEx", "upDurationEx") {
		return nil, VendorUnsupportedOptions
	}
	for _, field := range []string{"downDuration", "upDuration", "downDurationEx", "upDurationEx"} {
		if value, ok := data.integer(field); !ok || value != 0 {
			return nil, VendorUnsupportedOptions
		}
	}
	position, ok := ldPlayerPosition(data, "point")
	if !ok {
		return nil, VendorInvalidGeometry
	}
	if key == "" {
		return nil, VendorUnsupportedTrigger
	}
	if key != "Space" && layout != VendorUSQWERTY {
		return nil, VendorLayoutRequired
	}
	return &Action{Type: "hold", Point: position}, ""
}

func ldPlayerMacroLines(data vendorObject) []string {
	source, _ := data.text("macros")
	return strings.Split(strings.NewReplacer("\r\n", "\n", "\r", "\n").Replace(source), "\n")
}

func ldPlayerMacroFeatures(lines []string) (features, references []string) {
	var touches, waits int
	addFeature := func(value string) {
		if !slices.Contains(features, value) {
			features = append(features, value)
		}
	}
	for _, line := range lines {
		words := strings.Fields(line)
		if len(words) == 0 {
			continue
		}
		switch words[0] {
		case "touch":
			touches++
		case "wait":
			waits++
		case "key-down", "key-up":
			if len(words) != 2 {
				continue
			}
			key := ldPlayerMacroKey(words[1])
			if key != "" && !slices.Contains(references, key) {
				addFeature("key_reference")
				references = append(references, key)
			}
			if words[1] == "lbutton" {
				addFeature("mouse_input")
			}
		case "onup":
			addFeature("key_release")
		case "press-1", "press-2", "press-3", "press-4":
			addFeature("multi_touch")
		case "mouse-move", "type=lbutton":
			addFeature("mouse_input")
		}
	}
	if touches > 1 && waits > 0 {
		addFeature("tap_sequence")
	} else if touches > 0 {
		addFeature("fixed_point")
	}
	return features, references
}

func ldPlayerMacroKey(word string) string {
	if len(word) != 1 {
		return ""
	}
	switch c := word[0]; {
	case c >= 'a' && c <= 'z':
		return ldPlayerDisplayKey(int(c-'a') + 'A')
	case c >= 'A' && c <= 'Z' || c >= '0' && c <= '9':
		return ldPlayerDisplayKey(int(c))
	case c == '[':
		return "BracketLeft"
	case c == ']':
		return "BracketRight"
	default:
		return ""
	}
}

func ldPlayerMacroOmission(data vendorObject, lines []string, view Viewport, standard bool, key string, layout VendorKeyboardLayout) VendorReason {
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	if len(lines) != 4 {
		return VendorUnsupportedAction
	}
	sizes, sizeOK := ldPlayerMacroNumbers(lines[0], "size", 2)
	start, startOK := ldPlayerMacroNumbers(lines[1], "touch", 2)
	wait, waitOK := ldPlayerMacroNumbers(lines[2], "wait", 1)
	end, endOK := ldPlayerMacroNumbers(lines[3], "touch", 2)
	if !sizeOK || !startOK || !waitOK || !endOK {
		return VendorUnsupportedAction
	}
	if !standard || !ldPlayerOneShotFields(data, "origin", "macros") {
		return VendorUnsupportedOptions
	}
	if sizes[0] != view.Width || sizes[1] != view.Height {
		return VendorUnsupportedOptions
	}
	if _, ok := ldPlayerPosition(data, "origin"); !ok ||
		start[0] >= view.Width || start[1] >= view.Height || end[0] >= view.Width || end[1] >= view.Height {
		return VendorInvalidGeometry
	}
	if !duration(wait[0]) {
		return VendorUnsupportedOptions
	}
	if key == "" {
		return VendorUnsupportedTrigger
	}
	switch wait[0] {
	case 12, 30, 163:
		if !slices.Equal(start, end) {
			// LDPlayer preserved presses received during these two-point macros.
			// A native sequence ignores them during playback.
			return VendorIncompatibleRetrigger
		}
	}
	if key != "Space" && layout != VendorUSQWERTY {
		return VendorLayoutRequired
	}
	return VendorUnverifiedBehavior
}

func ldPlayerMacroNumbers(line, command string, count int) ([]int, bool) {
	words := strings.FieldsFunc(line, func(c rune) bool { return c == ' ' || c == '\t' })
	if len(words) != count+1 || words[0] != command {
		return nil, false
	}
	numbers := make([]int, 0, count)
	for _, word := range words[1:] {
		if strings.ContainsFunc(word, func(c rune) bool { return c < '0' || c > '9' }) {
			return nil, false
		}
		number, err := strconv.Atoi(word)
		if err != nil {
			return nil, false
		}
		numbers = append(numbers, number)
	}
	return numbers, true
}
