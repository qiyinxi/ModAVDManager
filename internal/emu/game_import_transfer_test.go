// Copyright 2026 jinghero. SPDX-License-Identifier: AGPL-3.0-or-later
package emu

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"modavd/internal/errs"
	"modavd/internal/logx"
)

func TestImportTarAcceptsOnlySelectedOrdinaryFiles(t *testing.T) {
	for _, tc := range []struct {
		name string
		kind byte
		ok   bool
	}{
		{"./assets/music.ogg", tar.TypeReg, true}, {"assets/", tar.TypeDir, true},
		{"./assets/../config", tar.TypeReg, false}, {"other", tar.TypeReg, false},
		{"assets/hardlink", tar.TypeLink, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var buf bytes.Buffer
			w := tar.NewWriter(&buf)
			if err := w.WriteHeader(&tar.Header{Name: tc.name, Typeflag: tc.kind, Mode: 0777}); err != nil {
				t.Fatal(err)
			}
			if err := w.Close(); err != nil {
				t.Fatal(err)
			}
			err := copyImportTar(io.Discard, &buf, "assets", &importProgress{})
			if (err == nil) != tc.ok {
				t.Fatalf("err=%v", err)
			}
		})
	}
}

// ModAVD/ModAVD#274: links and special files are left out (importSize does not count them either), the rest is copied.
func TestImportTarSkipsLinksAndSpecialFiles(t *testing.T) {
	var in bytes.Buffer
	w := tar.NewWriter(&in)
	for _, h := range []tar.Header{
		{Name: "./assets/", Typeflag: tar.TypeDir, Mode: 0755},
		{Name: "./assets/link", Typeflag: tar.TypeSymlink, Linkname: "../other", Mode: 0777},
		{Name: "./assets/music.ogg", Typeflag: tar.TypeReg, Size: 5, Mode: 0644},
		{Name: "./assets/pipe", Typeflag: tar.TypeFifo, Mode: 0644},
		{Name: "./assets/tty", Typeflag: tar.TypeChar, Mode: 0644},
		{Name: "./assets/disk", Typeflag: tar.TypeBlock, Mode: 0644},
	} {
		if err := w.WriteHeader(&h); err != nil {
			t.Fatal(err)
		}
		if h.Typeflag == tar.TypeReg {
			if _, err := w.Write([]byte("sound")); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	p := &importProgress{}
	if err := copyImportTar(&out, &in, "assets", p); err != nil {
		t.Fatal(err)
	}
	var names []string
	r := tar.NewReader(&out)
	for {
		h, err := r.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		names = append(names, h.Name)
	}
	if want := []string{"assets", "assets/music.ogg"}; !slices.Equal(names, want) {
		t.Fatalf("copied %q, want %q", names, want)
	}
	if p.done != 5 || p.skipped != 4 || p.skippedExample != "assets/link" {
		t.Fatalf("done=%d skipped=%d example=%q", p.done, p.skipped, p.skippedExample)
	}
	// Only links and special files: nothing of the item to publish.
	var only bytes.Buffer
	w = tar.NewWriter(&only)
	if err := w.WriteHeader(&tar.Header{Name: "assets", Typeflag: tar.TypeSymlink, Linkname: "x"}); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if err := copyImportTar(io.Discard, &only, "assets", &importProgress{}); err == nil {
		t.Fatal("copied a selection that is itself a link")
	}
}

// ModAVD/ModAVD#274: the skipped entries are logged once per item and the item is still published.
func TestCopyResourceLogsSkippedLinks(t *testing.T) {
	saved := importStreamFunc
	t.Cleanup(func() { importStreamFunc = saved })
	importStreamFunc = func(_ context.Context, _, _ importDevice, _, _ string, copyData func(io.Writer, io.Reader) error) error {
		var buf bytes.Buffer
		w := tar.NewWriter(&buf)
		w.WriteHeader(&tar.Header{Name: "assets/link", Typeflag: tar.TypeSymlink, Linkname: "x"})
		w.WriteHeader(&tar.Header{Name: "assets/a", Size: 10, Mode: 0660, Typeflag: tar.TypeReg})
		w.Write(make([]byte, 10))
		w.Close()
		return copyData(io.Discard, &buf)
	}
	var logged []string
	g := &scriptedGuest{m: &Manager{Log: logx.New(func(_ logx.Level, msg string) { logged = append(logged, msg) })}}
	dev := g.device()
	p := &importProgress{skipped: 7, skippedExample: "stale"}
	if err := copyResource(context.Background(), dev, dev, "/sdcard/Android/data/example.game/files/assets", 10, 0, "", false, p); err != nil {
		t.Fatal(err)
	}
	if !g.ran("publish()") || len(logged) != 1 || !strings.Contains(logged[0], "1 个符号链接或特殊文件") || !strings.Contains(logged[0], "assets/link") {
		t.Fatalf("logged=%q scripts=%q", logged, g.scripts)
	}
}

// The game can start while the resource is streamed. The completed staging copy must remain unpublished
// whenever either process query finds the game or fails to confirm that it is stopped.
func TestCopyResourceChecksGamesAfterTransfer(t *testing.T) {
	queryErr := errors.New("process query failed")
	for _, tc := range []struct {
		name, side, output string
		err                error
		code               string
	}{
		{"target starts", "target", "NAME\ninit\nexample.game:service\nexit:0\n", nil, errs.PrecheckFailed},
		{"source starts", "source", "NAME\ninit\nexample.game\nexit:0\n", nil, errs.PrecheckFailed},
		{"target query fails", "target", "", queryErr, ""},
		{"source query fails", "source", "", queryErr, ""},
		{"target query incomplete", "target", "NAME\ninit\n", nil, ""},
		{"source query incomplete", "source", "NAME\ninit\n", nil, ""},
	} {
		for _, overwrite := range []bool{false, true} {
			mode := "merge"
			if overwrite {
				mode = "overwrite"
			}
			t.Run(tc.name+"/"+mode, func(t *testing.T) {
				root := t.TempDir()
				target, stage := filepath.Join(root, "assets"), filepath.Join(root, ".modavd-import.AbCd1234")
				old, updated := []byte("old save\x00\n"), make([]byte, 16)
				if err := os.WriteFile(target, old, 0o600); err != nil {
					t.Fatal(err)
				}
				copied := false
				fakeStream(t, func(string, string) int { return len(updated) })
				stream := importStreamFunc
				importStreamFunc = func(ctx context.Context, src, dst importDevice, read, write string, copyData func(io.Writer, io.Reader) error) error {
					if err := stream(ctx, src, dst, read, write, copyData); err != nil {
						return err
					}
					writeStageFile(t, filepath.Join(stage, "assets"), string(updated))
					copied = true
					return nil
				}
				src, dst := &scriptedGuest{}, &scriptedGuest{}
				processes := func(side string) (string, error) {
					if !copied {
						t.Fatal("process query ran before the staging copy completed")
					}
					if side == tc.side {
						return tc.output, tc.err
					}
					return "NAME\ninit\nexit:0\n", nil
				}
				src.reply = func(script string) (string, error) {
					if strings.Contains(script, "ps -A -o NAME") {
						return processes("source")
					}
					return "", nil
				}
				cleanup := false
				dst.reply = func(script string) (string, error) {
					switch {
					case strings.Contains(script, "ps -A -o NAME"):
						if strings.Contains(script, "su 10123") {
							t.Fatal("process query used the app UID")
						}
						return processes("target")
					case strings.Contains(script, "publish()"):
						return "", os.WriteFile(target, updated, 0o600)
					case strings.Contains(script, "unstage "):
						if !strings.Contains(script, "su 10123,10123,9997") {
							t.Fatal("cleanup lost the app UID")
						}
						cleanup = true
						return "", os.RemoveAll(stage)
					}
					return "", nil
				}
				err := copyResource(context.Background(), src.device(), dst.device().as("10123,10123,9997"), "/sdcard/Android/data/example.game/files/assets", int64(len(updated)), 0, "", overwrite, &importProgress{})
				if err == nil || tc.code != "" && errs.CodeOf(err) != tc.code || tc.err != nil && !errors.Is(err, tc.err) {
					t.Fatalf("err=%v, want code=%q error=%v", err, tc.code, tc.err)
				}
				got, readErr := os.ReadFile(target)
				if readErr != nil || !bytes.Equal(got, old) {
					t.Fatalf("target=%q err=%v, want %q", got, readErr, old)
				}
				if !copied || dst.ran("publish()") || !cleanup {
					t.Fatalf("copied=%v published=%v cleanup=%v", copied, dst.ran("publish()"), cleanup)
				}
				if _, err := os.Stat(stage); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("staging copy left behind: %v", err)
				}
			})
		}
	}
}
