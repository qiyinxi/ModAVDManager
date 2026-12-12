package report

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"modavd/internal/instsettings"
	"modavd/internal/root"
	"modavd/internal/testutil"
)

// The selected instance's modavd.toml does not go into the report as it is (ModAVD/ModAVD#491): it is hand-edited and
// may hold anything. The report gets a tidied version: each known switch auto (and what that is now) or pinned to which
// value where, plus the
// warnings. An instance that is not selected, or has no file, adds nothing, and the file alone does not make an
// instance count as complete.
func TestCollectInstanceSettingsFile(t *testing.T) {
	r := clockRoot(t, nil)
	avdDir := filepath.Join(r, root.AvdDir)
	for _, name := range []string{"mas_1", "mas_2"} {
		text := "# private note: " + name + " belongs to Dave\n[guest]\ndownload_disk = false # SecretComment\nSecretSwitch = \"SecretValue\"\n"
		if err := os.WriteFile(filepath.Join(avdDir, name+".avd", instsettings.FileName), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	c := &collector{root: r, stage: testutil.TempDir(t), opt: CollectOptions{Instances: []int{1}}}
	if err := c.instanceFiles(); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(c.stage, root.AvdDir, "mas_1.avd")
	if _, err := os.Stat(filepath.Join(out, instsettings.FileName)); err == nil {
		t.Fatal("the settings file itself is in the report")
	}
	b, err := os.ReadFile(filepath.Join(out, instsettings.EffectiveFileName))
	if err != nil {
		t.Fatal(err)
	}
	got := string(b)
	for _, want := range []string{
		"guest.download_disk = 固定为 false（modavd.toml 第 3 行）",
		"emulator.sync_io = auto（开）",
		"guest.bridge_games = auto（阴阳师（7 个渠道包）、如鸢国服）",
		"guest.ndk_fast_sigsegv = auto（明日方舟官服、B 服）",
		"modavd.toml 第 4 行有一个不认识的开关，不用它",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("the tidied file lacks %q:\n%s", want, got)
		}
	}
	for _, leak := range []string{"Dave", "private note", "SecretComment", "SecretSwitch", "SecretValue"} {
		if strings.Contains(got, leak) {
			t.Errorf("what the person wrote (%q) is in the report:\n%s", leak, got)
		}
	}
	// the file list names the settings file, never its contents
	if files, _ := os.ReadFile(filepath.Join(out, "_files.txt")); strings.Contains(string(files), "Secret") {
		t.Errorf("_files.txt: %s", files)
	}
	if _, err := os.Stat(filepath.Join(c.stage, root.AvdDir, "mas_2.avd", instsettings.EffectiveFileName)); err == nil {
		t.Fatal("the file of an instance that was not selected is in the report")
	}
	// it passes the archive's filter
	if forbiddenEntry("avd/mas_1.avd/" + instsettings.EffectiveFileName) {
		t.Fatal("left out of the archive")
	}

	// no file: nothing, no error line
	os.Remove(filepath.Join(avdDir, "mas_1.avd", instsettings.FileName))
	c = &collector{root: r, stage: testutil.TempDir(t), opt: CollectOptions{Instances: []int{1}}}
	if err := c.instanceFiles(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(c.stage, root.AvdDir, "mas_1.avd", instsettings.EffectiveFileName)); err == nil {
		t.Fatal("a file that is not there was reported")
	}

	// only the settings file: still broken
	dir := filepath.Join(avdDir, "mas_2.avd")
	os.Remove(filepath.Join(dir, "config.ini"))
	c = &collector{root: r, stage: testutil.TempDir(t), opt: CollectOptions{Instances: []int{2}}}
	if err := c.instanceFiles(); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, l := range c.lines {
		if l == "mas_2：残缺——mas_2.avd 里 config.ini、hardware-qemu.ini、emulator-user.ini 一个都没有（多半是删实例删到一半）" {
			found = true
		}
	}
	if !found {
		t.Errorf("an instance with only modavd.toml is not called broken: %q", c.lines)
	}
}
