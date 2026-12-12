package keymap

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
)

var ldReference = Viewport{Width: 1280, Height: 720}

func readVendorTestFixture(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestVendorPreviewLDPlayer(t *testing.T) {
	data := readVendorTestFixture(t, "ldplayer-ordinary-click.kmp")
	result, err := PreviewVendor(bytes.NewReader(data), VendorOptions{Source: VendorLDPlayer, Viewport: ldReference, KeyboardLayout: VendorUSQWERTY})
	if err != nil || result.Candidate == nil || !result.Partial || len(result.Rows) != 2 ||
		!result.Rows[0].Supported || result.Rows[1].Reason != VendorUnsupportedAction {
		t.Fatalf("unexpected preview: %+v, %v", result, err)
	}
	opts, err := ParseVendorOptions("ldplayer", "", "", "0", "us-qwerty")
	if err != nil {
		t.Fatal(err)
	}
	derived, err := PreviewVendor(bytes.NewReader(data), opts)
	if err != nil || !reflect.DeepEqual(derived, result) || derived.Viewport == nil || *derived.Viewport != ldReference {
		t.Fatalf("file reference differs from explicit reference: %+v, %v", derived, err)
	}
	if _, err := ParseVendorOptions("ldplayer", "1280", "", "0", "us-qwerty"); err == nil {
		t.Fatal("partial override was accepted")
	}
	if _, err := ParseVendorOptions("mumu", "", "", "0", ""); err == nil {
		t.Fatal("MuMu preview did not require explicit dimensions")
	}
	opts.KeyboardLayout = ""
	layoutPreview, err := PreviewVendor(bytes.NewReader(data), opts)
	if err != nil || layoutPreview.Candidate != nil || layoutPreview.Rows[0].Reason != VendorLayoutRequired {
		t.Fatalf("VK was converted without a layout confirmation: %+v, %v", layoutPreview, err)
	}
	spaceInput := strings.Replace(string(data), `"key": 49`, `"key": 32`, 1)
	spaceResult, err := PreviewVendor(strings.NewReader(spaceInput), opts)
	if err != nil || spaceResult.Candidate == nil ||
		spaceResult.Candidate.Profiles[0].Bindings[0].Trigger.Code != "Space" {
		t.Fatalf("Space required a positional layout: %+v, %v", spaceResult, err)
	}
	if _, err := result.Importable(false); err == nil {
		t.Fatal("a partial preview applied without consent")
	}
	exchange, err := result.Importable(true)
	if err != nil {
		t.Fatal(err)
	}
	profile := exchange.Profiles[0]
	binding := profile.Bindings[0]
	if binding.Trigger.Code != "Digit1" || binding.Action.Type != "hold" || binding.Action.DurationMS != 0 ||
		!slices.Equal(binding.Action.Point, []float64{0.25, 0.70}) || profile.Application.PackageName != "org.example.game" {
		t.Fatalf("stationary curve lost semantics: %+v %+v", binding, profile.Application)
	}
	if profile.VendorOrigin == nil || !slices.Equal(profile.VendorOrigin.Omitted,
		[]VendorOmission{{Row: 2, Reason: VendorUnsupportedAction}}) {
		t.Fatalf("missing durable omissions: %+v", profile.VendorOrigin)
	}
	buf, err := json.Marshal(exchange)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(buf, []byte("touch 120 350")) {
		t.Fatal("the exchange file contains a source macro")
	}
	if _, err := DecodeExchange(bytes.NewReader(buf)); err != nil {
		t.Fatal(err)
	}
}

func TestVendorPreviewRejectsAmbiguity(t *testing.T) {
	input := string(readVendorTestFixture(t, "ldplayer-ordinary-click.kmp"))
	opts := VendorOptions{Source: VendorLDPlayer, Viewport: ldReference, KeyboardLayout: VendorUSQWERTY}
	for _, example := range []struct{ name, before, after string }{
		{"bad point", `"x": 2500`, `"x": 25000`},
		{"missing point", `"timing": 15`, `"unrecognized": 15`},
		{"null point", `"x": 2500`, `"x": null`},
		{"null second key", `"secondKey": 0`, `"secondKey": null`},
		{"duplicate root key", `"configInfo":`, `"configInfo": {}, "configInfo":`},
		{"another KMP version", `"version": 0`, `"version": 1`},
		{"width mismatch", `"width": 1280`, `"width": 1600`},
	} {
		t.Run(example.name, func(t *testing.T) {
			data := strings.Replace(input, example.before, example.after, 1)
			if data == input {
				t.Fatal("fixture change did not match")
			}
			if result, err := PreviewVendor(strings.NewReader(data), opts); err == nil || result.Candidate != nil {
				t.Fatalf("ambiguous scheme accepted: %+v, %v", result, err)
			}
		})
	}
	for _, example := range []struct {
		name, before, after string
		reason              VendorReason
	}{
		{"moving curve", `"y": 7000`, `"y": 7001`, VendorUnsupportedAction},
		{"combo", `"secondKey": 0`, `"secondKey": 17`, VendorUnsupportedOptions},
		{"shared key", `"key": 50`, `"key": 49`, VendorTriggerConflict},
		{"mouse mode", `"mouseScrollType": 0`, `"mouseScrollType": 1`, VendorUnsupportedOptions},
		{"unknown mode", `"mouseScrollType": 0`, `"mouseScrollType": 0, "gestureOverride": true`, VendorUnsupportedOptions},
		{"unknown profile option", `"version": 0`, `"version": 0, "modifierMode": 1`, VendorUnsupportedOptions},
		{"search filter", `"version": 0`, `"version": 0, "search": "alternate"`, VendorUnsupportedOptions},
		{"unsupported VK", `"key": 49`, `"key": 112`, VendorUnsupportedTrigger},
		{"unrecognized row option", `"secondKey": 0`, `"secondKey": 0, "loop": true`, VendorUnsupportedOptions},
	} {
		t.Run(example.name, func(t *testing.T) {
			data := strings.Replace(input, example.before, example.after, 1)
			if data == input {
				t.Fatal("fixture change did not match")
			}
			result, err := PreviewVendor(strings.NewReader(data), opts)
			if err != nil || result.Candidate != nil || result.Rows[0].Reason != example.reason {
				t.Fatalf("unsupported scheme: %+v, %v", result, err)
			}
		})
	}
}

func TestVendorPreviewMuMuRecognizedControls(t *testing.T) {
	input := readVendorTestFixture(t, "mumu-click-and-macro.json")
	opts := VendorOptions{Source: VendorMuMu, Viewport: ldReference}
	result, err := PreviewVendor(bytes.NewReader(input), opts)
	if err != nil || result.Family != FamilyMuMuJSON || result.Candidate != nil ||
		len(result.Rows) != 2 || result.Rows[0].Reason != VendorUnverifiedBehavior ||
		result.Rows[1].Reason != VendorUnsupportedAction {
		t.Fatalf("unexpected MuMu preview: %+v, %v", result, err)
	}
	if _, err := result.Importable(true); err == nil {
		t.Fatal("unverified mappings can be imported")
	}
	conflicting := strings.Replace(string(input), `"scan_code": 16`, `"scan_code": 18`, 1)
	result, err = PreviewVendor(strings.NewReader(conflicting), opts)
	if err != nil || result.Rows[0].Reason != VendorUnsupportedTrigger {
		t.Fatalf("contradictory scan code accepted: %+v, %v", result, err)
	}
}

func TestMuMuClickPreviewBoundaries(t *testing.T) {
	input := string(readVendorTestFixture(t, "mumu-click-and-macro.json"))
	opts := VendorOptions{Source: VendorMuMu, Viewport: ldReference}
	for _, test := range []struct {
		name, old, replacement string
		reason                 VendorReason
		badGeometry            bool
	}{
		{"click", `"description": "Example"`, `"description": "Other hint"`, VendorUnverifiedBehavior, false},
		{"invalid point", `"rel_x": 0.25`, `"rel_x": 1.01`, "", true},
		{"mouse device", `"device": "keyboard"`, `"device": "mouse"`, VendorUnsupportedTrigger, false},
		{"unknown trigger option", `"virtual_key": 81`, `"virtual_key": 81, "modifiers": ["Shift"]`, VendorUnsupportedOptions, false},
		{"unknown click option", `"type": "Click"`, `"type": "Click", "repeat": true`, VendorUnsupportedOptions, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			src := strings.Replace(input, test.old, test.replacement, 1)
			if src == input {
				t.Fatal("mutation did not change the fixture")
			}
			preview, err := PreviewVendor(strings.NewReader(src), opts)
			if test.badGeometry {
				if err == nil {
					t.Fatalf("accepted invalid geometry: %+v", preview)
				}
				return
			}
			if err != nil || preview.Candidate != nil || len(preview.Rows) != 2 ||
				preview.Rows[0].Reason != test.reason || !slices.Equal(preview.Rows[0].Features, []string{"fixed_point"}) {
				t.Fatalf("unexpected MuMu preview: %+v, %v", preview, err)
			}
		})
	}
}

func TestVendorPreviewLDPlayerDirectionWheel(t *testing.T) {
	data := readVendorTestFixture(t, "ldplayer-direction-wheel.kmp")
	opts := VendorOptions{Source: VendorLDPlayer, KeyboardLayout: VendorUSQWERTY}
	isolated, err := PreviewVendor(bytes.NewReader(data), opts)
	wheel := VendorRow{Row: 1, Kind: "ClassKeyboardDisc", Keys: []string{"KeyW", "KeyS", "KeyA", "KeyD"}, Supported: true}
	if err != nil || isolated.Candidate == nil || isolated.Partial || !reflect.DeepEqual(isolated.Rows, []VendorRow{wheel}) {
		t.Fatalf("native direction wheel changed: %+v, %v", isolated, err)
	}
	binding := isolated.Candidate.Profiles[0].Bindings[0]
	want := Binding{
		ID:      "vendor-1",
		Trigger: Trigger{Type: "directional", Up: "KeyW", Down: "KeyS", Left: "KeyA", Right: "KeyD"},
		Action:  Action{Type: ldPlayerJoystickAction, Center: []float64{0.2934, 0.5666}, Radius: 98.944 / 720},
	}
	if !reflect.DeepEqual(binding, want) {
		t.Errorf("wrong wheel geometry or key order: %+v, want %+v", binding, want)
	}
	exchange, err := json.Marshal(isolated.Candidate)
	if err != nil {
		t.Fatal(err)
	}
	roundTrip, err := DecodeExchange(bytes.NewReader(exchange))
	if err != nil || !reflect.DeepEqual(roundTrip, *isolated.Candidate) {
		t.Fatalf("native exchange changed the wheel: %+v, %v", roundTrip, err)
	}
	wheel.Supported = false

	var fixture struct {
		Mappings []json.RawMessage `json:"keyboardMappings"`
		Info     json.RawMessage   `json:"configInfo"`
		Config   json.RawMessage   `json:"keyboardConfig"`
	}
	if err := json.Unmarshal(data, &fixture); err != nil {
		t.Fatal(err)
	}
	wheelMapping := fixture.Mappings[0]
	var holds []json.RawMessage
	for _, key := range "WSADJ" {
		holds = append(holds, json.RawMessage(fmt.Sprintf(`{ "class": "ClassKeyboardCurve", "data": {
			"key": %d, "secondKey": 0, "extraData": "",
			"curve": [{ "x": 2500, "y": 7000, "timing": 0 }, { "x": 2500, "y": 7000, "timing": 15 },
				{ "x": 2500, "y": 7000, "timing": 31 }]
		} }`, key)))
	}

	duplicateMapping := bytes.Replace(wheelMapping, []byte(`"downKey": 83`), []byte(`"downKey": 87, "key": 83`), 1)
	for _, example := range []struct {
		name     string
		position int
		mapping  json.RawMessage
		key      string
		keys     []string
		reason   VendorReason
	}{
		{"wheel first", 0, wheelMapping, "", wheel.Keys, VendorTriggerConflict},
		{"wheel last", len(holds), wheelMapping, "", wheel.Keys, VendorTriggerConflict},
		{"duplicate direction and generic key", 0, duplicateMapping, "KeyS", []string{"KeyW", "KeyA", "KeyD"}, VendorUnsupportedOptions},
	} {
		t.Run(example.name, func(t *testing.T) {
			fixture.Mappings = slices.Insert(slices.Clone(holds), example.position, example.mapping)
			input, err := json.Marshal(fixture)
			if err != nil {
				t.Fatal(err)
			}
			report, err := PreviewVendor(bytes.NewReader(input), opts)
			if err != nil || report.Candidate == nil || !report.Partial {
				t.Fatalf("wrong mixed preview: %+v, %v", report, err)
			}
			imported, err := report.Importable(true)
			if err != nil {
				t.Fatal(err)
			}
			profile := imported.Profiles[0]
			wantOmitted := make([]VendorOmission, 0, len(holds))
			for i, row := range report.Rows {
				switch {
				case i == example.position:
					wantOmitted = append(wantOmitted, VendorOmission{Row: i + 1, Reason: example.reason})
					wantWheel := wheel
					wantWheel.Row, wantWheel.Key, wantWheel.Keys = i+1, example.key, example.keys
					wantWheel.Reason = example.reason
					if !reflect.DeepEqual(row, wantWheel) {
						t.Errorf("wheel row = %+v, want %+v", row, wantWheel)
					}
				case row.Key != "KeyJ":
					wantOmitted = append(wantOmitted, VendorOmission{Row: i + 1, Reason: VendorTriggerConflict})
					if row.Supported || row.Reason != VendorTriggerConflict {
						t.Errorf("row using wheel key was not omitted: %+v", row)
					}
				}
			}
			if len(profile.Bindings) != 1 || profile.Bindings[0].Trigger.Code != "KeyJ" ||
				profile.VendorOrigin == nil || !slices.Equal(profile.VendorOrigin.Omitted, wantOmitted) {
				t.Fatalf("mixed import candidate = %+v", profile)
			}
		})
	}
}

func TestVendorPreviewLDPlayerWheelBoundaries(t *testing.T) {
	input := string(readVendorTestFixture(t, "ldplayer-direction-wheel.kmp"))
	opts := VendorOptions{Source: VendorLDPlayer, KeyboardLayout: VendorUSQWERTY}
	for _, test := range []struct {
		name, before, after string
		reason              VendorReason
	}{
		{"nondefault mode", `"type": 0`, `"type": 1`, VendorUnsupportedAction},
		{"custom per-wheel option", `"type": 0`, `"type": 0, "acceleration": 1`, VendorUnsupportedOptions},
		{"custom global mode", `"discType": 0`, `"discType": 1`, VendorUnsupportedOptions},
		{"custom cancel point", `"cancelPoint": {`, `"cancelPoint": {"extra": true,`, VendorUnsupportedOptions},
		{"variable viewport", `"resolutionType": 1`, `"resolutionType": 0`, VendorUnsupportedOptions},
		{"unsupported VK", `"downKey": 83`, `"downKey": 112`, VendorUnsupportedTrigger},
		{"duplicate VK", `"downKey": 83`, `"downKey": 87`, VendorUnsupportedTrigger},
		{"outside left", `"x": 2934`, `"x": 772`, VendorInvalidGeometry},
		{"outside bottom", `"y": 5666`, `"y": 9000`, VendorInvalidGeometry},
		{"zero radius", `"radius": 773`, `"radius": 0`, VendorInvalidGeometry},
		{"touches right edge", `"x": 2934`, `"x": 9227`, ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			source := strings.Replace(input, test.before, test.after, 1)
			if source == input {
				t.Fatal("fixture change did not match")
			}
			preview, err := PreviewVendor(strings.NewReader(source), opts)
			if err != nil || len(preview.Rows) != 1 || preview.Rows[0].Reason != test.reason ||
				preview.Rows[0].Supported != (test.reason == "") {
				t.Fatalf("unexpected wheel preview: %+v, %v", preview, err)
			}
		})
	}

	opts.KeyboardLayout = ""
	preview, err := PreviewVendor(strings.NewReader(input), opts)
	if err != nil || len(preview.Rows) != 1 || preview.Rows[0].Reason != VendorLayoutRequired || preview.Candidate != nil {
		t.Fatalf("wheel did not require layout confirmation: %+v, %v", preview, err)
	}
	opts.Viewport.Rotation = 90
	if _, err := PreviewVendor(strings.NewReader(input), opts); err == nil {
		t.Fatal("wheel accepted a mismatched rotation")
	}
}

func TestVendorPreviewLDPlayerTwoPointHold(t *testing.T) {
	data := readVendorTestFixture(t, "ldplayer-direction-and-companion.kmp")
	opts := VendorOptions{Source: VendorLDPlayer, KeyboardLayout: VendorUSQWERTY}
	report, err := PreviewVendor(bytes.NewReader(data), opts)
	if err != nil || report.Candidate == nil || report.Partial || len(report.Rows) != 2 ||
		!report.Rows[0].Supported || !report.Rows[1].Supported {
		t.Fatalf("unexpected preview of the native wheel and J hold: %+v, %v", report, err)
	}
	profile := report.Candidate.Profiles[0]
	if len(profile.Bindings) != 2 ||
		!reflect.DeepEqual(profile.Bindings[1], Binding{
			ID: "vendor-2", Trigger: Trigger{Type: "button", Device: "keyboard", Code: "KeyJ"},
			Action: Action{Type: "hold", Point: []float64{0.7403, 0.3899}},
		}) {
		t.Fatalf("unexpected companion binding: %+v", profile.Bindings)
	}
	outside := bytes.Replace(data, []byte(`"x": 3461`), []byte(`"x": 0`), 1)
	geometry, err := PreviewVendor(bytes.NewReader(outside), opts)
	if err != nil || geometry.Candidate == nil || len(geometry.Rows) != 2 || geometry.Rows[0].Reason != VendorInvalidGeometry {
		t.Fatalf("invalid geometry did not preserve the companion: %+v, %v", geometry, err)
	}
	compatible := geometry.Candidate.Profiles[0]
	if len(compatible.Bindings) != 1 || compatible.Bindings[0].Action.Type != "hold" || compatible.VendorOrigin == nil ||
		!slices.Equal(compatible.VendorOrigin.Omitted, []VendorOmission{{Row: 1, Reason: VendorUnsupportedOptions}}) {
		t.Fatalf("legacy-compatible exchange changed: %+v", compatible)
	}
	conflicting := bytes.Replace(data, []byte(`"secondKey": 0`), []byte(`"secondKey": 87`), 1)
	conflict, err := PreviewVendor(bytes.NewReader(conflicting), opts)
	if err != nil || conflict.Candidate != nil || len(conflict.Rows) != 2 ||
		conflict.Rows[0].Reason != VendorTriggerConflict || conflict.Rows[1].SecondKey != "KeyW" ||
		conflict.Rows[1].Reason != VendorUnsupportedOptions {
		t.Fatalf("second key did not reserve a wheel direction: %+v, %v", conflict, err)
	}
	for _, example := range []struct {
		timing    int
		supported bool
	}{{1, false}, {2, true}, {6, true}, {11, true}, {12, false}, {700, false}} {
		input := bytes.Replace(data, []byte(`"timing": 7`), fmt.Appendf(nil, `"timing": %d`, example.timing), 1)
		preview, err := PreviewVendor(bytes.NewReader(input), opts)
		if err != nil || len(preview.Rows) != 2 || preview.Rows[1].Supported != example.supported ||
			preview.Candidate == nil || preview.Partial == example.supported ||
			(!example.supported && preview.Rows[1].Reason != VendorUnverifiedBehavior) {
			t.Errorf("unexpected preview for a two-point curve with end time %d ms: %+v, %v", example.timing, preview, err)
		}
	}
}

func TestVendorPreviewLDPlayerSecondKeyConflict(t *testing.T) {
	data := readVendorTestFixture(t, "ldplayer-ordinary-click.kmp")
	var fixture map[string]json.RawMessage
	if err := json.Unmarshal(data, &fixture); err != nil {
		t.Fatal(err)
	}
	var rows []json.RawMessage
	if err := json.Unmarshal(fixture["keyboardMappings"], &rows); err != nil {
		t.Fatal(err)
	}
	ordinaryJ := bytes.Replace(rows[0], []byte(`"key": 49`), []byte(`"key": 74`), 1)
	chord := bytes.Replace(ordinaryJ, []byte(`"key": 74`), []byte(`"key": 75`), 1)
	chord = bytes.Replace(chord, []byte(`"secondKey": 0`), []byte(`"secondKey": 74`), 1)
	sameKey := bytes.Replace(chord, []byte(`"secondKey": 74`), []byte(`"secondKey": 75`), 1)
	for _, example := range []struct {
		name    string
		mapping []json.RawMessage
		want    []VendorReason
	}{
		{"ordinary first", []json.RawMessage{ordinaryJ, chord}, []VendorReason{VendorTriggerConflict, VendorUnsupportedOptions}},
		{"chord first", []json.RawMessage{chord, ordinaryJ}, []VendorReason{VendorUnsupportedOptions, VendorTriggerConflict}},
		{"same key twice", []json.RawMessage{sameKey}, []VendorReason{VendorUnsupportedOptions}},
	} {
		t.Run(example.name, func(t *testing.T) {
			var err error
			fixture["keyboardMappings"], err = json.Marshal(append(example.mapping, rows[0]))
			if err != nil {
				t.Fatal(err)
			}
			input, err := json.Marshal(fixture)
			if err != nil {
				t.Fatal(err)
			}
			report, err := PreviewVendor(bytes.NewReader(input), VendorOptions{Source: VendorLDPlayer, KeyboardLayout: VendorUSQWERTY})
			if err != nil || report.Candidate == nil || !report.Partial || len(report.Rows) != len(example.want)+1 {
				t.Fatalf("unexpected preview: %+v, %v", report, err)
			}
			for i, reason := range example.want {
				if row := report.Rows[i]; row.Supported || row.Reason != reason {
					t.Errorf("row %d = %+v, want omission %s", i+1, row, reason)
				}
			}
			bindings := report.Candidate.Profiles[0].Bindings
			if len(bindings) != 1 || bindings[0].Trigger.Code != "Digit1" {
				t.Fatalf("the import should contain only the unrelated key: %+v", bindings)
			}
		})
	}
}
