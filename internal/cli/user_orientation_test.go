//go:build windows

package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"modavd/internal/avd"
	"modavd/internal/root"
	"modavd/internal/testutil"
)

func TestSaveUserOrientation(t *testing.T) {
	r, err := root.New(testutil.TempDir(t))
	if err != nil {
		t.Fatal(err)
	}
	_, err = avd.Create(r, 2, avd.CreateOptions{MemoryMB: 6144, CPU: 6, DataPartitionGB: 64, FPS: 60})
	if err != nil {
		t.Fatal(err)
	}
	path := avd.ConfigPath(r, 2)
	// Old portrait instances can have a tall canvas, custom DPI and automatic memory.
	legacy := []byte("hw.lcd.width=1080\nhw.lcd.height=1920\nhw.lcd.density=323\nhw.ramSize=auto\nother.key=keep\n")
	if err := os.WriteFile(path, legacy, 0644); err != nil {
		t.Fatal(err)
	}
	meta, err := os.ReadFile(filepath.Join(r.Dir, "mas-avd.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, orientation := range []string{"landscape", "portrait", "portrait", "bad"} {
		var output bytes.Buffer
		code := Main([]string{"__save-user-orientation", r.Dir, "2", orientation}, nil, &output, &output)
		want := orientation
		if orientation == "bad" {
			want = "portrait"
			if code == 0 {
				t.Fatal("invalid orientation accepted")
			}
		} else if code != 0 {
			t.Fatalf("save: %d %s", code, &output)
		}
		cfg, err := avd.ReadIni(path)
		if err != nil {
			t.Fatal(err)
		}
		wantCfg := "hw.lcd.width=1080\nhw.lcd.height=1920\nhw.lcd.density=323\nhw.ramSize=auto\nother.key=keep\nhw.initialOrientation=" + want + "\n"
		if string(cfg.Encode()) != wantCfg {
			t.Fatalf("unexpected config: %s", cfg.Encode())
		}
	}
	after, err := os.ReadFile(filepath.Join(r.Dir, "mas-avd.json"))
	if err != nil || !bytes.Equal(after, meta) {
		t.Fatalf("metadata changed: %v", err)
	}
}
