//go:build windows

package ui

import (
	"os"
	"reflect"
	"slices"
	"testing"

	"modavd/internal/avd"
	"modavd/internal/emu"
	"modavd/internal/errs"
	"modavd/internal/keymap"
)

func TestKeymapProfileRoundTrip(t *testing.T) {
	h := newHarness(t, nil)
	if err := os.MkdirAll(avd.Dir(h.s.root, 1), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{avd.ConfigPath(h.s.root, 1), avd.IniPath(h.s.root, 1)} {
		if err := os.WriteFile(path, []byte("avd.ini.encoding=UTF-8\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	const route = "/api/instances/1/keymap"
	data, err := os.ReadFile("../keymap/testdata/example.modavd-keymap.json")
	if err != nil {
		t.Fatal(err)
	}
	var doc keymap.Document
	expect(t, h.do("POST", route+"/import?revision=0", data), 200, &doc)
	if doc.Revision != 1 || len(doc.Profiles) != 1 || doc.Enabled {
		t.Fatalf("import: %+v", doc)
	}
	expectError(t, h.do("POST", route+"/import?revision=0", data), 409, errs.Busy)
	doc.Enabled, doc.ActiveProfileID = true, doc.Profiles[0].ID
	expect(t, h.do("PUT", route+"?revision=1", doc), 200, nil)
	expect(t, h.do("GET", route, nil), 200, &doc)
	if !doc.Enabled || doc.Revision != 2 || doc.ActiveProfileID != doc.Profiles[0].ID {
		t.Fatalf("saved: %+v", doc)
	}
	var e keymap.Exchange
	expect(t, h.do("GET", route+"/export?profile="+doc.ActiveProfileID, nil), 200, &e)
	if len(e.Profiles) != 1 || e.Profiles[0].Name != doc.Profiles[0].Name || e.Format != keymap.ExchangeFormat {
		t.Fatalf("export: %+v", e)
	}
	// The offline editor sends a complete draft through the existing write endpoint.
	original := doc.Profiles[0]
	duplicate := original
	duplicate.ID, duplicate.Name = "cabinet-copy", "Custom cabinet"
	duplicate.Bindings = slices.Clone(original.Bindings)
	for i := range duplicate.Bindings {
		duplicate.Bindings[i].ID = "copy-" + duplicate.Bindings[i].ID
	}
	draft := doc
	draft.Profiles = []keymap.Profile{
		duplicate,
		{
			ID: "portrait", Name: "Portrait draft",
			Viewport: keymap.Viewport{DisplayID: 0, Width: 720, Height: 1280, Rotation: 270},
			Bindings: []keymap.Binding{},
		},
	}
	draft.ActiveProfileID, draft.Enabled = duplicate.ID, false
	var committed keymap.Document
	expect(t, h.do("PUT", route+"?revision=2", draft), 200, &committed)
	if committed.Revision != 3 || committed.Enabled || committed.ActiveProfileID != duplicate.ID ||
		len(committed.Profiles) != 2 || committed.Profiles[0].Name != "Custom cabinet" ||
		committed.Profiles[1].Viewport.Rotation != 270 {
		t.Fatalf("saved offline draft: %+v", committed)
	}
	draft.Profiles[0].Name = "Stale named draft"
	expectError(t, h.do("PUT", route+"?revision=2", draft), 409, errs.Busy)
	var backup keymap.Exchange
	expect(t, h.do("POST", "/api/keymap/draft-export", draft), 200, &backup)
	if len(backup.Profiles) != 2 || backup.Profiles[0].Name != "Stale named draft" {
		t.Fatalf("exported offline draft: %+v", backup)
	}
	var current keymap.Document
	expect(t, h.do("GET", route, nil), 200, &current)
	if !reflect.DeepEqual(current, committed) {
		t.Fatalf("stale draft changed the saved document: %+v", current)
	}
}

func TestKeymapCapabilityInInfoAndInstances(t *testing.T) {
	h := newHarness(t, nil)
	h.s.mgr = managerBackend{emu.New(h.s.root, h.s.log)}
	var info struct {
		Root emu.RootInfo `json:"root"`
	}
	var list emu.ListResult
	expect(t, h.do("GET", "/api/info", nil), 200, &info)
	expect(t, h.do("GET", "/api/instances", nil), 200, &list)
	if !info.Root.KeymapSupported || !list.KeymapSupported {
		t.Fatalf("keymap_supported: info=%v instances=%v", info.Root.KeymapSupported, list.KeymapSupported)
	}
}

func TestVendorKeymapPreviewAndImport(t *testing.T) {
	h := newHarness(t, nil)
	if err := os.MkdirAll(avd.Dir(h.s.root, 1), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{avd.ConfigPath(h.s.root, 1), avd.IniPath(h.s.root, 1)} {
		if err := os.WriteFile(path, []byte("avd.ini.encoding=UTF-8\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	data, err := os.ReadFile("../keymap/testdata/ldplayer-ordinary-click.kmp")
	if err != nil {
		t.Fatal(err)
	}
	const query = "vendor=ldplayer&rotation=0&keyboardLayout=us-qwerty"
	var preview keymap.VendorPreview
	expect(t, h.do("POST", "/api/keymap/vendor-preview?"+query, data), 200, &preview)
	if preview.Candidate == nil || !preview.Partial || !preview.Rows[0].Supported ||
		preview.Viewport == nil || preview.Viewport.Width != 1280 || preview.Viewport.Height != 720 {
		t.Fatalf("missing preview or conversion report: %+v", preview)
	}
	const route = "/api/instances/1/keymap"
	if _, err := os.Stat(keymap.Path(h.s.root, 1)); !os.IsNotExist(err) {
		t.Fatalf("preview wrote instance file: %v", err)
	}
	importPath := route + "/import?revision=0&" + query
	expectError(t, h.do("POST", importPath, data), 400, errs.InvalidArgument)
	if _, err := os.Stat(keymap.Path(h.s.root, 1)); !os.IsNotExist(err) {
		t.Fatalf("unconfirmed import wrote instance file: %v", err)
	}
	var doc keymap.Document
	expect(t, h.do("POST", importPath+"&allowPartial=1", data), 200, &doc)
	if doc.Revision != 1 || doc.Enabled || doc.ActiveProfileID != "" || len(doc.Profiles) != 1 ||
		doc.Profiles[0].VendorOrigin == nil || doc.Profiles[0].Bindings[0].Action.Type != "hold" {
		t.Fatalf("unexpected import state: %+v", doc)
	}
	expectError(t, h.do("POST", importPath+"&allowPartial=1", data), 409, errs.Busy)
	var saved keymap.Document
	expect(t, h.do("GET", route, nil), 200, &saved)
	if !reflect.DeepEqual(saved, doc) {
		t.Fatalf("revision conflict changed the imported profile: %+v", saved)
	}
}
