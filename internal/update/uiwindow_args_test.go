package update

import (
	"testing"

	"modavd/internal/host"
)

func TestIsUIWindowArgs(t *testing.T) {
	root := t.TempDir()
	key := host.ManagerRootKey(root)
	exe := `C:\ModAVD\ModAVD.exe`
	page := "http://127.0.0.1:31234/?t=secret"
	real := []string{exe, "__ui-window", page, key, "4242", "light"}
	if !isUIWindowArgs(real, root) {
		t.Fatalf("the manager's own Wails child was not recognised: %q", real)
	}
	otherKey := host.ManagerRootKey(t.TempDir())
	for _, args := range [][]string{
		{exe},
		{exe, "list"},
		{exe, "__ui-window"},
		{exe, "__ui-window", page},
		{exe, "__ui-window", page, otherKey, "4242", "light"},
		{exe, key},
		{exe, "__ui-window", key},
	} {
		if isUIWindowArgs(args, root) {
			t.Fatalf("%q was taken for the manager's Wails child", args)
		}
	}
}
