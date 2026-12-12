package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"modavd/internal/avd"
	"modavd/internal/keymap"
	"modavd/internal/root"
	"modavd/internal/testutil"
)

func TestKeymapCLI(t *testing.T) {
	r, err := root.New(testutil.TempDir(t))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(avd.Dir(r, 3), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{avd.IniPath(r, 3), avd.ConfigPath(r, 3)} {
		if err := os.WriteFile(name, []byte("avd.ini.encoding=UTF-8\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	call := func(in string, wantCode int, args ...string) string {
		t.Helper()
		var out, stderr bytes.Buffer
		code := run(context.Background(), append([]string{"--root", r.Dir, "keymap"}, args...), strings.NewReader(in), &out, &stderr, defaultDeps())
		if code != wantCode {
			t.Fatalf("%v exited %d, want %d. stdout %s, stderr %s", args, code, wantCode, out.String(), stderr.String())
		}
		return out.String()
	}
	want := call("", 0, "get", "mas_3")
	if _, err := keymap.DecodeDocument(strings.NewReader(want)); err != nil {
		t.Fatalf("get: %v (%s)", err, want)
	}
	got := call(want, 0, "save", "3", "--expect-revision", "0")
	doc, err := keymap.DecodeDocument(strings.NewReader(got))
	if err != nil || doc.Revision != 1 {
		t.Fatalf("invalid save result: %s (%v)", got, err)
	}
	conflict := call(want, 5, "save", "3", "--expect-revision", "0", "--json")
	var resp struct {
		Error ErrorInfo `json:"error"`
	}
	if err := json.Unmarshal([]byte(conflict), &resp); err != nil || resp.Error.Details["reason"] != "revision_conflict" ||
		resp.Error.Details["current_revision"] != "1" {
		t.Fatalf("stale write did not report conflict: %s (%v)", conflict, err)
	}
	if after := call("", 0, "get", "3"); got != after {
		t.Fatalf("conflict changed current file: %s", after)
	}

	fixture, err := os.ReadFile("../keymap/testdata/example.modavd-keymap.json")
	if err != nil {
		t.Fatal(err)
	}
	imported := call(string(fixture), 0, "import", "3", "--expect-revision", "1")
	doc, err = keymap.DecodeDocument(strings.NewReader(imported))
	if err != nil || doc.Revision != 2 || len(doc.Profiles) != 1 {
		t.Fatalf("invalid import result: %s (%v)", imported, err)
	}
	doc.Enabled, doc.ActiveProfileID = true, doc.Profiles[0].ID
	draft, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	call(string(draft), 0, "save", "3", "--expect-revision", "2")
	id := doc.Profiles[0].ID
	exchanged := strings.Replace(string(fixture), doc.Profiles[0].Name, "Alternate controls", 1)
	replaced := call(exchanged, 0, "replace", "3", "--profile", id, "--expect-revision", "3")
	doc, err = keymap.DecodeDocument(strings.NewReader(replaced))
	if err != nil || doc.Revision != 4 || doc.ReplacementBackup == nil || doc.Enabled ||
		doc.ActiveProfileID != id || doc.Profiles[0].Name != "Alternate controls" ||
		doc.ReplacementBackup.Profile.Name != "练习方案" {
		t.Fatalf("invalid replacement: %s (%v)", replaced, err)
	}
	exported := call("", 0, "export", "3", "--profile", id)
	if _, err := keymap.DecodeExchange(strings.NewReader(exported)); err != nil ||
		strings.Contains(exported, "replacementBackup") || strings.Contains(exported, "revision") {
		t.Fatalf("invalid export: %s (%v)", exported, err)
	}
	reverted := call("", 0, "undo-replace", "3", "--expect-revision", "4")
	doc, err = keymap.DecodeDocument(strings.NewReader(reverted))
	if err != nil || doc.Revision != 5 || doc.ReplacementBackup != nil || !doc.Enabled || doc.ActiveProfileID != id || doc.Profiles[0].Name != "练习方案" {
		t.Fatalf("invalid undo: %s (%v)", reverted, err)
	}
	doc.ReplacementBackup = &keymap.ReplacementBackup{Profile: doc.Profiles[0], ReplacedRevision: 3}
	doc.ReplacementBackup.Profile.ID = "bogus"
	draft, err = json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := keymap.DecodeDocument(bytes.NewReader(draft)); err == nil {
		t.Fatal("stored documents must reject stale backup metadata")
	}
	saved := call(string(draft), 0, "save", "3", "--expect-revision", "5")
	doc, err = keymap.DecodeDocument(strings.NewReader(saved))
	if err != nil || doc.Revision != 6 || doc.ReplacementBackup != nil {
		t.Fatalf("draft can persist a forged backup: %s (%v)", saved, err)
	}
	call("", 3, "undo-replace", "3", "--expect-revision", "6")
}
