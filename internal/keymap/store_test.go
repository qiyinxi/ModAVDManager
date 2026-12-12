package keymap

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"modavd/internal/avd"
	"modavd/internal/errs"
	"modavd/internal/root"
	"modavd/internal/testutil"
)

func keymapRoot(t *testing.T) *root.Root {
	t.Helper()
	r, err := root.New(testutil.TempDir(t))
	if err != nil {
		t.Fatal(err)
	}
	for _, index := range []int{1, 2} {
		if err := os.MkdirAll(avd.Dir(r, index), 0o755); err != nil {
			t.Fatal(err)
		}
		for _, path := range []string{avd.IniPath(r, index), avd.ConfigPath(r, index)} {
			if err := os.WriteFile(path, []byte("avd.ini.encoding=UTF-8\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	return r
}

func fixture(t *testing.T) ([]byte, Exchange) {
	t.Helper()
	data, err := os.ReadFile("testdata/example.modavd-keymap.json")
	if err != nil {
		t.Fatal(err)
	}
	exchange, err := DecodeExchange(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	return data, exchange
}

func TestInvalidExchange(t *testing.T) {
	data, _ := fixture(t)
	source := string(data)
	cases := []struct{ name, from, to, problem string }{
		{"unknown version", `"schemaVersion": 1`, `"schemaVersion": 2`, "schemaVersion"},
		{"duplicate member", `"schemaVersion": 1`, `"schemaVersion": 1, "SchemaVersion": 2`, "duplicate key"},
		{"exchange field case", `"schemaVersion"`, `"schemaversion"`, "schemaversion"},
		{"nested field case", `"displayId"`, `"displayID"`, "displayID"},
		{"binding field case", `"trigger"`, `"Trigger"`, "Trigger"},
		{"unsupported action", `"type": "tap"`, `"type": "macro"`, "not allowed"},
		{"irrelevant zero", `"type": "hold"`, `"type": "hold", "durationMs": 0`, "not allowed"},
		{"null value", `"modifiers": []`, `"modifiers": null`, "null is not allowed"},
		{"unsupported key", `"code": "KeyQ"`, `"code": "Meta"`, "profiles[0].bindings[5].trigger.code"},
		{"reserved key", `"code": "KeyQ"`, `"code": "Escape"`, "profiles[0].bindings[5].trigger"},
		{"modifier conflict", `["Control"]`, `["Shift"]`, "profiles[0].bindings[5].trigger"},
		{"joystick crosses edge", `[0.2, 0.78]`, `[0.2, 0.03]`, "profiles[0].bindings[0].action"},
		{"duration too large", `"durationMs": 50`, `"durationMs": 10001`, "profiles[0].bindings[5].action.durationMs"},
		{"duplicate binding", `"code": "MouseForward"`, `"code": "MouseBack"`, "profiles[0].bindings[3].trigger"},
		{"extra value", "\n}", "\n} {}", "JSON"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			input := strings.Replace(source, tc.from, tc.to, 1)
			if input == source {
				t.Fatal("fixture did not contain value to replace")
			}
			if _, err := DecodeExchange(strings.NewReader(input)); errs.CodeOf(err) != errs.InvalidArgument ||
				!strings.Contains(err.Error(), tc.problem) {
				t.Fatalf("expected rejection mentioning %q, got %v", tc.problem, err)
			}
		})
	}
}

func TestDocumentFieldCase(t *testing.T) {
	document := `{"schemaVersion":1,"revision":0,"activeProfileId":"","Enabled":false,"profiles":[]}`
	for _, decode := range []func(io.Reader) (Document, error){DecodeDocument, DecodeDraft} {
		if _, err := decode(strings.NewReader(document)); errs.CodeOf(err) != errs.InvalidArgument || !strings.Contains(err.Error(), "Enabled") {
			t.Fatalf("accepted misspelled enabled or returned the wrong error: %v", err)
		}
	}
}

func TestUndoLegacyReplacement(t *testing.T) {
	r := keymapRoot(t)
	_, exchange := fixture(t)
	original := exchange.Profiles[0]
	doc := emptyDocument()
	doc.Revision = 1
	doc.Profiles = []Profile{original, original}
	doc.Profiles[0].ID, doc.Profiles[0].Name = "active", "Active"
	doc.Profiles[1].Name = "Replacement"
	doc.ActiveProfileID, doc.Enabled = "active", true
	doc.ReplacementBackup = &ReplacementBackup{Profile: original, ReplacedRevision: 1}
	if err := write(t.Context(), Path(r, 1), doc); err != nil {
		t.Fatal(err)
	}
	restored, err := UndoReplacement(t.Context(), r, 1, 1)
	if err != nil || !restored.Enabled || restored.ActiveProfileID != "active" || restored.Profiles[1].Name != original.Name {
		t.Fatalf("undo of legacy backup: %+v, %v", restored, err)
	}
}

func TestRevisionedStore(t *testing.T) {
	r := keymapRoot(t)
	ctx := context.Background()
	_, exchange := fixture(t)
	fresh, err := Load(r, 1)
	if err != nil || fresh.Revision != 0 || fresh.HintOpacity != 0.75 || fresh.Enabled || fresh.Profiles == nil {
		t.Fatalf("initial load: %+v, %v", fresh, err)
	}
	first, err := Import(ctx, r, 1, 0, exchange)
	if err != nil || first.Revision != 1 || len(first.Profiles) != 1 || first.Profiles[0].ID == exchange.Profiles[0].ID ||
		first.Profiles[0].Bindings[0].ID == exchange.Profiles[0].Bindings[0].ID || first.Enabled || first.ActiveProfileID != "" {
		t.Fatalf("first import: %+v, %v", first, err)
	}
	next, err := Import(ctx, r, 1, 1, exchange)
	if err != nil || len(next.Profiles) != 2 || next.Profiles[0].ID != first.Profiles[0].ID ||
		next.Profiles[0].Name == next.Profiles[1].Name {
		t.Fatalf("second import: %+v, %v", next, err)
	}
	exported, err := Export(next, next.Profiles[1].ID)
	if err != nil || len(exported.Profiles) != 1 {
		t.Fatalf("export: %+v, %v", exported, err)
	}
	exported.Profiles = append([]Profile(nil), exported.Profiles...)
	exported.Profiles[0].ID = exchange.Profiles[0].ID
	exported.Profiles[0].Name = exchange.Profiles[0].Name
	exported.Profiles[0].Bindings = append([]Binding(nil), exported.Profiles[0].Bindings...)
	for i := range exported.Profiles[0].Bindings {
		exported.Profiles[0].Bindings[i].ID = exchange.Profiles[0].Bindings[i].ID
	}
	want, _ := json.Marshal(exchange)
	got, _ := json.Marshal(exported)
	if !bytes.Equal(got, want) {
		t.Fatalf("round trip changed exchange: %s", got)
	}

	next.Enabled, next.ActiveProfileID = true, next.Profiles[0].ID
	completed := make(chan error, 2)
	for range 2 {
		go func() {
			_, err := Save(ctx, r, 1, next.Revision, next)
			completed <- err
		}()
	}
	firstError, secondError := <-completed, <-completed
	if firstError != nil {
		firstError, secondError = secondError, firstError
	}
	if firstError != nil || errs.DetailsOf(secondError)[errs.Reason] != "revision_conflict" {
		t.Fatalf("parallel saves: %v and %v", firstError, secondError)
	}
	saved, err := Load(r, 1)
	if err != nil || saved.Revision != 3 || !saved.Enabled || saved.ActiveProfileID != next.ActiveProfileID {
		t.Fatalf("saved document: %+v, %v", saved, err)
	}
	other, err := Load(r, 2)
	if err != nil || len(other.Profiles) != 0 || other.Revision != 0 {
		t.Fatalf("other instance: %+v, %v", other, err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	saved.Enabled = false
	if _, err := Save(cancelled, r, 1, 3, saved); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled save: %v", err)
	}
	reloaded, err := Load(r, 1)
	if err != nil || reloaded.Revision != 3 || !reloaded.Enabled {
		t.Fatalf("cancelled save changed document: %+v, %v", reloaded, err)
	}
}

func TestUnreadableDocumentIsPreserved(t *testing.T) {
	r := keymapRoot(t)
	bad := []byte(`{"schemaVersion":2,"revision":0,"profiles":[],"enabled":false,"activeProfileId":""}`)
	path := Path(r, 1)
	if err := os.WriteFile(path, bad, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Save(context.Background(), r, 1, 0, emptyDocument()); err == nil {
		t.Fatal("saved over an unsupported stored schema")
	}
	got, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(bad, got) {
		t.Fatalf("stored document changed: %s, %v", got, err)
	}
	temps, err := filepath.Glob(filepath.Join(avd.Dir(r, 1), "*.tmp"))
	if err != nil || len(temps) != 0 {
		t.Fatalf("left temp files: %v, %v", temps, err)
	}
}
