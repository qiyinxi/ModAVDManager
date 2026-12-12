package keymap

import (
	"os"
	"reflect"
	"testing"

	"modavd/internal/errs"
	"modavd/internal/gamesource"
)

func TestDiscoveredVendorPreviewGuardsReviewedSource(t *testing.T) {
	data, err := os.ReadFile("testdata/ldplayer-ordinary-click.kmp")
	if err != nil {
		t.Fatal(err)
	}
	selection := VendorSelection{Install: "inst-id", Index: "2", File: "file-id"}
	read := func(source gamesource.Source, file string, limit int) ([]byte, error) {
		if source.Kind != "ldplayer" || source.Index != 2 || source.Install != selection.Install || file != selection.File || limit != MaxBytes {
			t.Fatalf("wrong source selection: %+v, %s, %d", source, file, limit)
		}
		return data, nil
	}
	opts := VendorOptions{Source: VendorLDPlayer, KeyboardLayout: VendorUSQWERTY}
	preview, err := selection.preview(nil, opts, false, read)
	if err != nil || preview.Candidate == nil || preview.SourceHash == "" {
		t.Fatalf("unexpected preview: %+v (%v)", preview, err)
	}
	if _, err := selection.preview(nil, opts, true, read); errs.CodeOf(err) != errs.InvalidArgument {
		t.Fatalf("import without hash: %v", err)
	}
	selection.Hash = preview.SourceHash
	imported, err := selection.preview(nil, opts, true, read)
	if err != nil || !reflect.DeepEqual(imported.Candidate, preview.Candidate) {
		t.Fatalf("matching source hash: %+v (%v)", imported, err)
	}
	data = append(data, '\n')
	if _, err := selection.preview(nil, opts, true, read); errs.CodeOf(err) != errs.Busy {
		t.Fatalf("import of changed source: %v", err)
	}
}
