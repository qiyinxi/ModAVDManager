package guest

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"testing"

	"modavd/internal/testutil"
)

// TestProxyDaemon checks both published payload names and exercises the normal runtime reader.
func TestProxyDaemon(t *testing.T) {
	allowed := map[string]bool{"README.md": true}
	for _, abi := range []string{"x86_64", "arm64-v8a"} {
		target, err := ProxyDaemonBuildTarget(abi)
		if err != nil {
			t.Fatal(err)
		}
		file := target.Filename
		if file == "" || allowed[file] {
			t.Fatalf("%s: empty or duplicate payload name %q", abi, file)
		}
		allowed[file] = true
		t.Run(abi, func(t *testing.T) {
			want, readErr := proxyd.ReadFile("proxyd/" + file)
			got, err := ProxyDaemonForABI(abi)
			if errors.Is(readErr, fs.ErrNotExist) {
				if err == nil || (abi == "x86_64" && !errors.Is(err, ErrNoProxyDaemon)) {
					t.Fatalf("missing %s returned %v", abi, err)
				}
				return
			}
			if readErr != nil || err != nil || !bytes.Equal(got, want) {
				t.Fatalf("cannot read %s: %v, %v", file, readErr, err)
			}
			p, err := LocalProxyDaemonForABI(testutil.TempDir(t), abi)
			if err != nil {
				t.Fatal(err)
			}
			if copied, err := os.ReadFile(p); err != nil || !bytes.Equal(copied, want) {
				t.Fatalf("host copy differs: %v", err)
			}
		})
	}
	entries, err := fs.ReadDir(proxyd, "proxyd")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if !allowed[e.Name()] {
			t.Errorf("unexpected embedded guest proxy file: %s", e.Name())
		}
	}
}
