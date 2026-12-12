//go:build windows

package report

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The whole collection: the game's section after the emulator logs, the saved kernel log in logs\, and the live
// kernel log of every running instance (ModAVD/ModAVD#89).
func TestCollectArknightsAndKernelLogs(t *testing.T) {
	f := newFixture(t, "full", testTempDir(t), "")
	guardDials(t, f.adbPort)
	setLimits(t, f.sc)
	saved := logCapBytes
	t.Cleanup(func() { logCapBytes = saved })
	logCapBytes = 64 << 20
	var l fakeLogcat
	l.procStart("16:00:00.000", 3001, arkPkg, arkPkg)
	l.initFailed("16:00:05.000", 3001, arkInitDeep, arkReload)
	logs := filepath.Join(f.root, "logs")
	kernel := "# 实例 1 关机前的客体内核日志，读于 2026-01-02T03:04:05+01:00；来源 adb shell su 0 logcat -b kernel -d\n\n<6>[    0.000000] Linux version\n"
	for name, text := range map[string]string{
		"logcat-mas_1-20991231-235959.txt": l.text(),
		"mas_1-20991231-235959-kernel.txt": kernel,
	} {
		if err := os.MkdirAll(logs, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(logs, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	res, _, files := runCollect(t, f)
	for _, w := range []string{
		"mas_1：关机前的内核日志 1 份（取最新 3 份）",
		"\r\n== " + sectionArknights + " ==\r\n",
		"  mas_1 11-29 16:00:00.000 pid 3001：重载失败；Init failed 16:00:05.000 B（点开始后的重载）\r\n",
	} {
		if !strings.Contains(res.Summary, w) {
			t.Errorf("no %q in summary:\n%s", w, res.Summary)
		}
	}
	if strings.Index(res.Summary, "== "+sectionArknights+" ==") < strings.Index(res.Summary, `== 模拟器日志（logs\） ==`) {
		t.Error("the game's section is before the emulator logs")
	}
	if string(files["logs/mas_1-20991231-235959-kernel.txt"]) != kernel {
		t.Error("the saved kernel log is not in the package")
	}
	for _, name := range []string{"live/mas_1-dmesg.txt", "live/mas_3-dmesg.txt"} {
		if _, ok := files[name]; !ok {
			t.Errorf("no %s", name)
		}
	}
}
