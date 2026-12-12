package emu

import "testing"

func TestResWatchReport(t *testing.T) {
	// both loops run, one listed game is installed and watched, with a scene recorded
	status := "watchers: 5481 \r\nerrwatch: 5490 \r\ncom.hypergryph.arknights: watching 5 files, 1 missing; last scene at 11-29 12:00:01\r\n" +
		"com.hypergryph.arknights.bilibili: not installed\r\n"
	warn, msg := resWatchReport(3, "", status)
	if warn || msg != "实例 3 资源文件监视: 守护已起（pid 5481，读日志 pid 5490）；com.hypergryph.arknights（盯着 5 个文件，1 个不在，上次出错现场 11-29 12:00:01）" {
		t.Errorf("watched: %v %q", warn, msg)
	}
	// none of them installed
	warn, msg = resWatchReport(3, "", "watchers: 5481\nerrwatch: 5490\ncom.hypergryph.arknights: not installed\n")
	if warn || msg != "实例 3 资源文件监视: 守护已起（pid 5481，读日志 pid 5490），名单里的游戏都没装" {
		t.Errorf("none installed: %v %q", warn, msg)
	}
	// every state the script reports, and one this build does not know
	for state, want := range map[string]string{
		"not scanned yet":             "还没扫过",
		"watching 4 files, 0 missing": "盯着 4 个文件，0 个不在",
		"something new":               "something new",
	} {
		warn, msg = resWatchReport(1, "", "watchers: 7\nerrwatch: 8\ncom.hypergryph.arknights: "+state+"\n")
		if warn || msg != "实例 1 资源文件监视: 守护已起（pid 7，读日志 pid 8）；com.hypergryph.arknights（"+want+"）" {
			t.Errorf("%s: %v %q", state, warn, msg)
		}
	}
	// either loop missing: a warning with what the script said
	warn, msg = resWatchReport(2, "oops\n", "watchers: 7\nerrwatch: \ncom.hypergryph.arknights: not installed\n")
	if !warn || msg != "实例 2 资源文件监视没起来: oops / watchers: 7\nerrwatch: \ncom.hypergryph.arknights: not installed" {
		t.Errorf("no logcat loop: %v %q", warn, msg)
	}
	if warn, _ = resWatchReport(2, "", "watchers: \nerrwatch: 8\n"); !warn {
		t.Error("no pass loop: no warning")
	}
	if warn, _ = resWatchReport(2, "", ""); !warn {
		t.Error("empty status: no warning")
	}
}
