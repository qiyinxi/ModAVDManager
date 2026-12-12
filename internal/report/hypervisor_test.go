package report

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"modavd/internal/root"
	"modavd/internal/testutil"
)

// The emulator logs of boots whose virtual machine Windows refused (WHPX hr=80070005, ModAVD/ModAVD#301) are named
// in the log section; other WHPX failures and logcat files are not, and without such a log nothing is said.
func TestCollectHypervisorDenied(t *testing.T) {
	r := testutil.TempDir(t)
	dir := filepath.Join(r, root.LogsDir)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	const head = "INFO    | Android emulator version 36.1.9.0\r\nINFO    | Windows Hypervisor Platform accelerator is operational\r\n"
	files := map[string]string{
		"mas_1-20261129-011500.log":        head + "WHPX: Failed to setup partition, hr=80070005\r\n",
		"mas_1-20261129-012000.log":        head + "WHPX: Failed to setup partition, hr=80070057\r\n", // another cause
		"mas_2-20261129-011000.log":        head + "WHPX: Failed to create partition, hr=80070005\r\n",
		"mas_2-20261129-013000.log":        head + "INFO    | boot completed\r\n",
		"logcat-mas_1-20261129-011500.txt": "WHPX: Failed to setup partition, hr=80070005\n", // not an emulator log
	}
	for n, text := range files {
		if err := os.WriteFile(filepath.Join(dir, n), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	c := &collector{root: r, stage: testutil.TempDir(t), instances: []string{"mas_1", "mas_2"}}
	if err := c.emulatorLogs(); err != nil {
		t.Fatal(err)
	}
	out := strings.Join(c.lines, "\n")
	const want = "Windows 拒绝了创建虚拟机（WHPX hr=80070005，多半是开着带内核级反作弊的游戏或安全软件在阻止）的开机：" +
		"mas_1-20261129-011500.log、mas_2-20261129-011000.log"
	if !strings.Contains(out, want) || strings.Count(out, "拒绝了创建虚拟机") != 1 {
		t.Errorf("summary:\n%s", out)
	}

	for _, n := range []string{"mas_1-20261129-011500.log", "mas_2-20261129-011000.log", "logcat-mas_1-20261129-011500.txt"} {
		os.Remove(filepath.Join(dir, n))
	}
	c = &collector{root: r, stage: testutil.TempDir(t), instances: []string{"mas_1", "mas_2"}}
	if err := c.emulatorLogs(); err != nil {
		t.Fatal(err)
	}
	if out := strings.Join(c.lines, "\n"); strings.Contains(out, "拒绝了创建虚拟机") {
		t.Errorf("no refused boot, but:\n%s", out)
	}
}
