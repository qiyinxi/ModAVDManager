package gamesource

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"modavd/internal/testutil"
)

func TestLDKeymapDiscoveryUsesSelectedInstallation(t *testing.T) {
	root := keymapFixtureRoot(t)
	first := ldKeymapFixture(t, root, "first", "mounted-data", "original")
	second := ldKeymapFixture(t, root, "second", "second-data", "different")
	const name = "org.example.game_1280x720.kmp"
	read := func(i installation, want string) string {
		t.Helper()
		if list, err := i.keymapInstances(); err != nil || len(list) != 2 || list[0].Index != 0 || list[1].Index != 2 {
			t.Fatalf("instances: %+v (%v)", list, err)
		}
		var id string
		if err := i.withKeymapFiles(2, func(schemes *os.Root, files []KeymapFile) error {
			if len(files) != 1 || files[0].Name != name || !files[0].Shared {
				t.Fatalf("files: %+v", files)
			}
			id = files[0].ID
			body, err := readKeymapFile(schemes, name, 100)
			if string(body) != want {
				t.Fatalf("read from wrong installation: %q, want %q", body, want)
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return id
	}
	if a, b := read(first, "original"), read(second, "different"); a == b || a == "" || b == "" {
		t.Fatal("file IDs must identify the installation even when the filenames match")
	}
	if err := first.withKeymapFiles(0, func(_ *os.Root, files []KeymapFile) error {
		if len(files) != 0 {
			t.Fatalf("a different instance exposed an uninstalled app: %+v", files)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(filepath.Join(first.data, "customizeConfigs", name))
	if err != nil || string(body) != "original" {
		t.Fatalf("source changed: %q (%v)", body, err)
	}
}

func TestMuMuKeymapDiscoveryChecksOwnerAndEngineRoots(t *testing.T) {
	root := keymapFixtureRoot(t)
	appData := filepath.Join(root, "roaming")
	t.Setenv("APPDATA", appData)
	shared := filepath.Join(appData, "Netease", "MuMuPlayer")
	base := filepath.Join(root, "mumu-one")
	other := filepath.Join(root, "mumu-two")
	data12 := filepath.Join(root, "data12")
	data15 := filepath.Join(root, "data15")
	var cfg muMuKeymapConfig
	cfg.Product.InstallDir = base
	engines := map[string]any{}
	for engine, path := range map[string]string{"nemux": data12, "mumu15": data15} {
		engines[engine] = map[string]any{"vms": map[string]string{"install_dir": path}}
	}
	metadata, err := json.Marshal(map[string]any{"product": cfg.Product, "engines": engines})
	if err != nil {
		t.Fatal(err)
	}
	putKeymapFixture(t, filepath.Join(base, "configs", "install_config.json"), string(metadata))
	putKeymapFixture(t, filepath.Join(shared, "install_config.json"), string(metadata))
	putKeymapFixture(t, filepath.Join(data12, "MuMuPlayer-12.0-2", "configs", "extra_config.json"), `{"playerName":"Android 12"}`)
	putKeymapFixture(t, filepath.Join(data15, "MuMuPlayer-15.0-3", "configs", "extra_config.json"), `{"playerName":"Android 15"}`)
	putKeymapFixture(t, filepath.Join(other, "vms", "MuMuPlayer-12.0-2", "configs", "extra_config.json"), `{"playerName":"Unrelated install"}`)
	putKeymapFixture(t, filepath.Join(shared, "data", "keymapConfig", "org.example.app.json"), `{"Config":[]}`)
	putKeymapFixture(t, filepath.Join(shared, "data", "keymapConfig", "org.example.app-Mine.json"), `{}`)
	first := installation{kind: "mumu", exe: filepath.Join(base, "nx_main", "MuMuManager.exe"), data: filepath.Join(base, "vms")}
	second := installation{kind: "mumu", exe: filepath.Join(other, "nx_main", "MuMuManager.exe"), data: filepath.Join(other, "vms")}
	if rows, err := first.keymapInstances(); err != nil || len(rows) != 2 || rows[0].Name != "Android 12" || rows[1].Name != "Android 15" {
		t.Fatalf("custom engine roots: %+v (%v)", rows, err)
	}
	assertFiles := func(i installation, index, count int) {
		t.Helper()
		if err := i.withKeymapFiles(index, func(_ *os.Root, files []KeymapFile) error {
			if len(files) != count {
				t.Fatalf("wrong shared catalogue: %+v", files)
			}
			if count != 0 && (files[0].Name != "org.example.app-Mine.json" || !files[0].Shared) {
				t.Fatalf("unexpected shared file: %+v", files[0])
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	assertFiles(first, 2, 1)
	assertFiles(first, 3, 1)
	assertFiles(second, 2, 0)
	if err := os.MkdirAll(filepath.Join(data15, "MuMuPlayer-15.0-2"), 0o755); err != nil {
		t.Fatal(err)
	}
	assertFiles(first, 2, 1)
	putKeymapFixture(t, filepath.Join(data15, "MuMuPlayer-15.0-2", "configs", "extra_config.json"), `{"playerName":"Conflicting index"}`)
	if rows, err := first.keymapInstances(); err != nil || len(rows) != 1 || rows[0].Index != 3 {
		t.Fatalf("ambiguous engine index was listed: %+v (%v)", rows, err)
	}
	if err := first.withKeymapFiles(2, func(*os.Root, []KeymapFile) error {
		t.Fatal("ambiguous index resolved to a profile")
		return nil
	}); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("ambiguous index: %v", err)
	}
}

func TestKeymapDiscoveryRejectsAnOverfullDirectory(t *testing.T) {
	root := keymapFixtureRoot(t)
	for n := range keymapMaxEntries + 1 {
		if err := os.WriteFile(filepath.Join(root, strconv.Itoa(n)), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	i := installation{kind: "ldplayer", data: root}
	if _, err := i.keymapInstances(); !errors.Is(err, errKeymapBudget) {
		t.Fatalf("overfull directory: %v", err)
	}
}

func TestKeymapReadsRejectLinksAndOversize(t *testing.T) {
	root := keymapFixtureRoot(t)
	outside := filepath.Join(root, "outside", "scheme.kmp")
	data := filepath.Join(root, "data")
	putKeymapFixture(t, outside, "external file")
	putKeymapFixture(t, filepath.Join(data, "large.kmp"), strings.Repeat("a", 50))
	dir, err := openKeymapRoot(data)
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	if _, err := readKeymapFile(dir, "large.kmp", 49); !errors.Is(err, errKeymapBudget) {
		t.Fatalf("oversized file: %v", err)
	}
	if err := os.Link(outside, filepath.Join(data, "hard.kmp")); err != nil {
		t.Fatal(err)
	}
	if _, err := readKeymapFile(dir, "hard.kmp", 100); !errors.Is(err, errKeymapUnsafe) {
		t.Fatalf("external hard link: %v", err)
	}
	t.Run("symlinked folder", func(t *testing.T) {
		if err := os.Symlink(filepath.Dir(outside), filepath.Join(data, "linked")); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
		if _, err := readKeymapFile(dir, filepath.Join("linked", "scheme.kmp"), 100); !errors.Is(err, errKeymapUnsafe) {
			t.Fatalf("external directory link: %v", err)
		}
	})
}

func keymapFixtureRoot(t *testing.T) string {
	t.Helper()
	// The system temp directory can have a linked ancestor, such as /var on macOS.
	root, err := filepath.EvalSymlinks(testutil.TempDir(t))
	if err != nil {
		t.Fatal(err)
	}
	return root
}

func ldKeymapFixture(t *testing.T, root, install, data, body string) installation {
	t.Helper()
	i := installation{kind: "ldplayer", exe: filepath.Join(root, install, "ldconsole.exe"), data: filepath.Join(root, data)}
	for _, index := range []string{"leidian0", "leidian2"} {
		putKeymapFixture(t, filepath.Join(i.data, "config", index+".config"), `{}`)
		putKeymapFixture(t, filepath.Join(i.data, index, "appsinfo.data"), `[]`)
	}
	putKeymapFixture(t, filepath.Join(i.data, "leidian2", "appsinfo.data"), `[{"packageName":"org.example.game"}]`)
	putKeymapFixture(t, filepath.Join(i.data, "customizeConfigs", "org.example.game_1280x720.kmp"), body)
	putKeymapFixture(t, filepath.Join(i.data, "customizeConfigs", "org.example.game.kmp"), "unknown layout")
	putKeymapFixture(t, filepath.Join(i.data, "customizeConfigs", "org.example.other_1280x720.kmp"), "different package")
	return i
}

func putKeymapFixture(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}
