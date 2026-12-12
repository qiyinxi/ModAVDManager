package emu

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

func prefetchTestFile(t *testing.T, size int) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "userdata-qemu.img.qcow2")
	if err := os.WriteFile(p, bytes.Repeat([]byte{0x5a}, size), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

// prefetchFile reads min(size, limit) bytes: the limit when the file is longer, the whole file when it is shorter.
func TestPrefetchFileReadsUpToLimit(t *testing.T) {
	const mib = 1 << 20
	p := prefetchTestFile(t, 5*mib+123)
	for _, c := range []struct {
		name  string
		limit int64
		want  int64
	}{
		{"limit inside the file, not a multiple of the block", 2*mib + 7, 2*mib + 7},
		{"limit is the file size", 5*mib + 123, 5*mib + 123},
		{"file shorter than the limit", 64 * mib, 5*mib + 123},
		{"no limit left", 0, 0},
	} {
		n, err := prefetchFile(context.Background(), p, c.limit)
		if err != nil || n != c.want {
			t.Errorf("%s: read %d, %v; want %d", c.name, n, err, c.want)
		}
	}
	empty := prefetchTestFile(t, 0)
	if n, err := prefetchFile(context.Background(), empty, 1<<30); err != nil || n != 0 {
		t.Errorf("empty file: %d %v", n, err)
	}
}

// A file that is not there is fs.ErrNotExist, nothing read.
func TestPrefetchFileMissing(t *testing.T) {
	n, err := prefetchFile(context.Background(), filepath.Join(t.TempDir(), "nope.qcow2"), 1<<20)
	if n != 0 || !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("missing file: %d %v", n, err)
	}
}

// A canceled context ends it before the next read.
func TestPrefetchFileCanceled(t *testing.T) {
	p := prefetchTestFile(t, 4<<20)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	n, err := prefetchFile(ctx, p, 1<<30)
	if n != 0 || !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled: %d %v", n, err)
	}
}
