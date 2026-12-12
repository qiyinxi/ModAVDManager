//go:build windows

package avd

import (
	"path/filepath"
	"testing"

	"modavd/internal/root"
)

func TestCreateUsesExplicitAPI37ImageProfile(t *testing.T) {
	r := newRoot(t)
	_, err := Create(r, 2, CreateOptions{
		ImageProfile:    root.ImageClassicAPI37,
		MemoryMB:        4096,
		CPU:             4,
		DataPartitionGB: 64,
		FPS:             60,
	})
	if err != nil {
		t.Fatal(err)
	}
	in, err := Get(r, 2)
	if err != nil {
		t.Fatal(err)
	}
	if got := in.Config.Value("target"); got != "android-37" {
		t.Fatalf("target = %q", got)
	}
	profile, ok := root.ImageProfileByID(root.ImageClassicAPI37)
	if !ok {
		t.Fatal("API 37 profile is not available on Windows")
	}
	if got := in.Config.Value("image.sysdir.1"); got != profile.SystemImageDir+string(filepath.Separator) {
		t.Fatalf("image.sysdir.1 = %q", got)
	}
}

func TestCreateRejectsAPI37BelowMinimumMemory(t *testing.T) {
	r := newRoot(t)
	_, err := Create(r, 3, CreateOptions{
		ImageProfile:    root.ImageClassicAPI37,
		MemoryMB:        3072,
		CPU:             4,
		DataPartitionGB: 64,
		FPS:             60,
	})
	wantCode(t, err, "invalid_argument")
}
