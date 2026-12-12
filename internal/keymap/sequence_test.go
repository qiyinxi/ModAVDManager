package keymap

import (
	"bytes"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"modavd/internal/errs"
)

func TestSequenceValidation(t *testing.T) {
	tap := `{"type":"tap","point":[0,1],"durationMs":10000}`
	wait := `{"type":"wait","durationMs":10000}`
	fiveWaits := strings.Repeat(wait+",", 5)
	sequence := func(steps string) string { return `{"type":"sequence","steps":[` + steps + `]}` }
	valid := sequence(fiveWaits + tap)
	for _, test := range []struct {
		name, action string
		valid        bool
	}{
		{"total boundary", valid, true},
		{"step count boundary", sequence(strings.Repeat(`{"type":"wait","durationMs":1},`, 63) + tap), true},
		{"missing steps", `{"type":"sequence"}`, false},
		{"empty", sequence(""), false},
		{"too many steps", sequence(strings.Repeat(`{"type":"wait","durationMs":1},`, 64) + tap), false},
		{"wait only", sequence(wait), false},
		{"too much time", sequence(fiveWaits + tap + `,{"type":"wait","durationMs":1}`), false},
		{"wait point", sequence(tap + `,{"type":"wait","point":[],"durationMs":1}`), false},
		{"out of bounds", sequence(strings.Replace(tap, "[0,1]", "[0,1.1]", 1)), false},
		{"wrong point length", sequence(strings.Replace(tap, "[0,1]", "[0,1,0]", 1)), false},
		{"null coordinate", sequence(strings.Replace(tap, "[0,1]", "[0,null]", 1)), false},
		{"missing duration", sequence(`{"type":"tap","point":[0,1]}`), false},
		{"fractional duration", sequence(strings.Replace(tap, ":10000", ":1.5", 1)), false},
		{"zero duration", sequence(strings.Replace(tap, ":10000", ":0", 1)), false},
		{"duration too large", sequence(strings.Replace(tap, ":10000", ":10001", 1)), false},
		{"nested sequence", sequence(valid), false},
		{"unknown step", sequence(`{"type":"release","durationMs":1}`), false},
		{"wrong field case", sequence(strings.Replace(tap, "durationMs", "DurationMS", 1)), false},
		{"duplicate member", sequence(strings.Replace(tap, `"type":`, `"type":"tap","type":`, 1)), false},
		{"null steps", `{"type":"sequence","steps":null}`, false},
		{"foreign action field", strings.Replace(valid, `"steps":`, `"durationMs":0,"steps":`, 1), false},
		{"steps on old action", strings.Replace(valid, `"sequence"`, `"hold","point":[0,0]`, 1), false},
	} {
		t.Run(test.name, func(t *testing.T) {
			source := sequenceExchangeJSON(`{"type":"button","device":"keyboard","code":"KeyR"}`, test.action)
			_, err := DecodeExchange(strings.NewReader(source))
			if test.valid && err != nil || !test.valid && errs.CodeOf(err) != errs.InvalidArgument {
				t.Fatalf("valid=%t, decode error=%v", test.valid, err)
			}
		})
	}

	for _, trigger := range []string{
		`{"type":"modifier","key":"Shift","mode":"isolatedTap"}`,
		`{"type":"directional","up":"KeyW","down":"KeyS","left":"KeyA","right":"KeyD"}`,
	} {
		if _, err := DecodeExchange(strings.NewReader(sequenceExchangeJSON(trigger, valid))); errs.CodeOf(err) != errs.InvalidArgument {
			t.Errorf("accepted sequence with trigger %s: %v", trigger, err)
		}
	}
}

func TestSequenceStoreRoundTrip(t *testing.T) {
	r := keymapRoot(t)
	ctx := t.Context()
	_, old := fixture(t)
	legacy, err := Import(ctx, r, 1, 0, old)
	if err != nil {
		t.Fatal(err)
	}
	source := sequenceExchangeJSON(
		`{"type":"button","device":"mouse","code":"MouseRight","modifiers":["Shift"]}`,
		`{"type":"sequence","steps":[{"type":"tap","point":[0,1],"durationMs":12},{"type":"wait","durationMs":30},{"type":"tap","point":[1,0],"durationMs":15}]}`)
	incoming, err := DecodeExchange(strings.NewReader(source))
	if err != nil {
		t.Fatal(err)
	}
	doc, err := Import(ctx, r, 1, legacy.Revision, incoming)
	if err != nil || doc.Enabled || doc.ActiveProfileID != "" || len(doc.Profiles) != 2 {
		t.Fatalf("unexpected import: %+v, %v", doc, err)
	}
	want := incoming.Profiles[0].Bindings[0]
	binding := doc.Profiles[1].Bindings[0]
	if binding.ID == want.ID {
		t.Fatal("import reused the exchange binding ID")
	}
	want.ID = binding.ID
	if !reflect.DeepEqual(binding, want) {
		t.Fatalf("import changed sequence: got %+v, want %+v", binding, want)
	}
	doc.ActiveProfileID, doc.Enabled = doc.Profiles[1].ID, true
	encoded, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	draft, err := DecodeDraft(bytes.NewReader(encoded))
	if err != nil {
		t.Fatal(err)
	}
	saved, err := Save(ctx, r, 1, doc.Revision, draft)
	if err != nil {
		t.Fatal(err)
	}
	replaced, err := Replace(ctx, r, 1, saved.Revision, doc.ActiveProfileID, old)
	if err != nil {
		t.Fatal(err)
	}
	restored, err := UndoReplacement(ctx, r, 1, replaced.Revision)
	if err != nil || !restored.Enabled || !reflect.DeepEqual(restored.Profiles, saved.Profiles) {
		t.Fatalf("replacement backup lost the sequence: %+v, %v", restored, err)
	}
	reloaded, err := Load(r, 1)
	if err != nil || !reflect.DeepEqual(reloaded, restored) {
		t.Fatalf("load changed the sequence: %+v, %v", reloaded, err)
	}
	exported, err := Export(reloaded, "")
	if err != nil {
		t.Fatal(err)
	}
	encoded, err = json.Marshal(exported)
	if err != nil {
		t.Fatal(err)
	}
	exchange, err := DecodeExchange(bytes.NewReader(encoded))
	if err != nil || !reflect.DeepEqual(exchange.Profiles, saved.Profiles) {
		t.Fatalf("export changed the profiles: %+v, %v", exchange, err)
	}
}

func sequenceExchangeJSON(trigger, action string) string {
	return `{"format":"modavd-keymap","schemaVersion":1,"profiles":[{"id":"new","name":"Sequence","viewport":{"displayId":0,"width":1280,"height":720,"rotation":0},"bindings":[{"id":"binding","trigger":` +
		trigger + `,"action":` + action + `}]}]}`
}
