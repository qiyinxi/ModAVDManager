package keymap

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestLDPlayerOneShotPreview(t *testing.T) {
	data := string(readVendorTestFixture(t, "ldplayer-point-and-macros.kmp"))
	opts := VendorOptions{Source: VendorLDPlayer, KeyboardLayout: VendorUSQWERTY}
	preview, err := PreviewVendor(strings.NewReader(data), opts)
	if err != nil || len(preview.Rows) != 9 || !preview.Partial {
		t.Fatalf("unexpected preview: %+v, %v", preview, err)
	}
	points := [][]float64{{.19, .21}, {.37, .49}, {.81, .72}}
	for i, key := range []string{"KeyD", "Space", "Digit1", "KeyR", "KeyT", "KeyY"} {
		row := preview.Rows[i]
		if i < len(points) {
			if row.Key != key || !reflect.DeepEqual(row.Features, []string{"fixed_point"}) || !row.Supported || row.Reason != "" {
				t.Errorf("fixed-point row %d: %+v", i+1, row)
			}
		} else if row.Key != key || !reflect.DeepEqual(row.Features, []string{"tap_sequence"}) ||
			row.Supported || row.Reason != VendorIncompatibleRetrigger {
			t.Errorf("macro row %d: %+v", i+1, row)
		}
	}
	exchange, err := preview.Importable(true)
	if err != nil {
		t.Fatal(err)
	}
	profile := exchange.Profiles[0]
	if profile.Application != nil || len(profile.Bindings) != len(points) || profile.VendorOrigin == nil ||
		len(profile.VendorOrigin.Omitted) != 6 {
		t.Fatalf("unexpected wildcard import: %+v", profile)
	}
	for i, omission := range profile.VendorOrigin.Omitted[:3] {
		if omission != (VendorOmission{Row: i + 4, Reason: VendorUnsupportedAction}) {
			t.Errorf("incompatible macro stored a preview-only reason: %+v", omission)
		}
	}
	for i, binding := range profile.Bindings {
		want := Action{Type: "hold", Point: points[i]}
		if binding.Trigger.Code != preview.Rows[i].Key || !reflect.DeepEqual(binding.Action, want) {
			t.Errorf("fixed-point binding %d = %+v, want %+v", i+1, binding, want)
		}
	}
	dependencies := preview.Rows[6]
	if dependencies.Key != "MouseBack" ||
		!reflect.DeepEqual(dependencies.Features, []string{"key_reference", "mouse_input", "key_release"}) ||
		!reflect.DeepEqual(dependencies.References, []VendorReference{{Key: "Digit1", Row: 3}, {Key: "BracketLeft", Row: 8}, {Key: "Digit0"}}) ||
		dependencies.Reason != VendorUnsupportedAction {
		t.Errorf("incorrect dependency preview: %+v", dependencies)
	}
	if row := preview.Rows[7]; row.Key != "BracketLeft" ||
		!reflect.DeepEqual(row.Features, []string{"multi_touch", "key_release"}) || row.Reason != VendorUnsupportedAction {
		t.Errorf("incorrect multi-touch preview: %+v", row)
	}
	if preview.Rows[8].Reason != VendorUnsupportedOptions {
		t.Error("one-shot settings applied to legacy stationary curves")
	}
	wire, err := json.Marshal(preview)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(wire), "touch 300 140") || strings.Contains(string(wire), "org.example") {
		t.Fatal("preview includes raw source data")
	}
}

func TestLDPlayerOneShotBoundaries(t *testing.T) {
	data := string(readVendorTestFixture(t, "ldplayer-point-and-macros.kmp"))
	opts := VendorOptions{Source: VendorLDPlayer, KeyboardLayout: VendorUSQWERTY}
	for _, test := range []struct {
		name, old, replacement string
		row                    int
		reason                 VendorReason
	}{
		{"fixed mode", `"type": 0`, `"type": 1`, 1, VendorUnsupportedAction},
		{"fixed duration override", `"upDurationEx": 0`, `"upDurationEx": 40`, 1, VendorUnsupportedOptions},
		{"fixed invalid geometry", `"x": 1900`, `"x": -1`, 1, VendorInvalidGeometry},
		{"fixed unknown option", `"upDurationEx": 0`, `"upDurationEx": 0, "repeat": true`, 1, VendorUnsupportedOptions},
		{"wrong size", "size 1280 720", "size 1281 720", 4, VendorUnsupportedOptions},
		{"out of bounds tap", "touch 300 140", "touch 1280 140", 4, VendorInvalidGeometry},
		{"loop", "wait 12", "loop 12", 4, VendorUnsupportedAction},
		{"zero wait", "wait 12", "wait 0", 4, VendorUnsupportedOptions},
		{"too long wait", "wait 12", "wait 10001", 4, VendorUnsupportedOptions},
		{"unverified wait", "wait 12", "wait 42", 4, VendorUnverifiedBehavior},
		{"same point twice", "touch 400 210", "touch 300 140", 4, VendorUnverifiedBehavior},
		{"extra release command", `touch 400 210"`, `touch 400 210\ronup"`, 4, VendorUnsupportedAction},
		{"signed coordinate", "touch 300 140", "touch +300 140", 4, VendorUnsupportedAction},
		{"Unicode separator", "touch 300 140", "touch\u00a0300 140", 4, VendorUnsupportedAction},
		{"ambiguous package", "org.example.*", "org.*.example", 4, VendorUnsupportedOptions},
		{"unknown package mode", `"packageNameType": 1`, `"packageNameType": 2`, 4, VendorUnsupportedOptions},
		{"unknown latency", `"hireslatency": 0`, `"hireslatency": 1`, 4, VendorUnsupportedOptions},
		{"unknown scroll", `"mouseScrollType": 2`, `"mouseScrollType": 1`, 4, VendorUnsupportedOptions},
		{"unknown config field", `"hireslatency": 0`, `"hireslatency": 0, "otherOption": false`, 4, VendorUnsupportedOptions},
		{"mouse trigger", `"key": 82`, `"key": 6`, 4, VendorUnsupportedTrigger},
		{"combination trigger", `"key": 82, "secondKey": 0`, `"key": 82, "secondKey": 32`, 4, VendorUnsupportedOptions},
	} {
		t.Run(test.name, func(t *testing.T) {
			source := strings.Replace(data, test.old, test.replacement, 1)
			if source == data {
				t.Fatal("mutation did not change the fixture")
			}
			preview, err := PreviewVendor(strings.NewReader(source), opts)
			if err != nil || len(preview.Rows) < test.row || preview.Rows[test.row-1].Supported ||
				preview.Rows[test.row-1].Reason != test.reason {
				t.Fatalf("want row %d omitted as %s, got %+v, %v", test.row, test.reason, preview, err)
			}
		})
	}
	opts.KeyboardLayout = ""
	preview, err := PreviewVendor(strings.NewReader(data), opts)
	if err != nil || len(preview.Rows) != 9 || preview.Rows[0].Reason != VendorLayoutRequired ||
		preview.Rows[2].Reason != VendorLayoutRequired || preview.Rows[3].Reason != VendorIncompatibleRetrigger ||
		!preview.Rows[1].Supported || preview.Candidate == nil ||
		len(preview.Candidate.Profiles[0].Bindings) != 1 || preview.Candidate.Profiles[0].Bindings[0].Trigger.Code != "Space" {
		t.Fatalf("missing layout requirement: %+v, %v", preview, err)
	}
}

func TestLDPlayerPreviewPreservesLegacyPartialImport(t *testing.T) {
	data := readVendorTestFixture(t, "ldplayer-point-and-macros.kmp")
	var fixture vendorObject
	if err := json.Unmarshal(data, &fixture); err != nil {
		t.Fatal(err)
	}
	fixture["configInfo"] = json.RawMessage(`{"version":0,"packageNameType":0,"packageNamePattern":"org.example.game",
		"resolutionType":1,"resolutionPattern":{"width":1280,"height":720}}`)
	fixture["keyboardConfig"] = json.RawMessage(`{"discType":0,"cancelKey":0,"cancelMode":0,"extraData":"","mouseScrollType":0,"cursor":""}`)
	encoded, err := json.Marshal(fixture)
	if err != nil {
		t.Fatal(err)
	}
	preview, err := PreviewVendor(strings.NewReader(string(encoded)), VendorOptions{Source: VendorLDPlayer, KeyboardLayout: VendorUSQWERTY})
	if err != nil || preview.Candidate == nil || !preview.Partial {
		t.Fatalf("legacy binding did not survive: %+v, %v", preview, err)
	}
	if _, err := preview.Importable(false); err == nil {
		t.Fatal("partial preview accepted without confirmation")
	}
	exchange, err := preview.Importable(true)
	if err != nil {
		t.Fatal(err)
	}
	profile := exchange.Profiles[0]
	if len(profile.Bindings) != 4 || profile.Bindings[3].Trigger.Code != "KeyJ" || profile.Bindings[3].Action.Type != "hold" ||
		profile.Application == nil || profile.Application.PackageName != "org.example.game" || profile.VendorOrigin == nil {
		t.Fatalf("unexpected imported profile: %+v", profile)
	}
	var want []VendorOmission
	for row := 4; row <= 8; row++ {
		want = append(want, VendorOmission{Row: row, Reason: VendorUnsupportedAction})
	}
	if !slices.Equal(profile.VendorOrigin.Omitted, want) {
		t.Fatalf("wrong omissions: %+v", profile.VendorOrigin.Omitted)
	}
}
