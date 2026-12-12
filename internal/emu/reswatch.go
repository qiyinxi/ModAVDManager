package emu

import (
	"context"
	"fmt"
	"strings"
	"time"

	"modavd/internal/guest"
	"modavd/internal/instsettings"
	"modavd/internal/root"
)

// The resource file watch (guest.ResWatch, ModAVD/ModAVD#89). Now and then Arknights fails right after START on its
// title page ("[ResourceManager] Init failed"), takes its local resources for invalid and downloads all of them again
// at the next start. The cause is unknown; what decides between the emulator's storage and the game is what the game
// read at that moment. A guest watcher logs every change of the game's resource index and manifests (size, mtime,
// md5), and on the game's error what those files hold in each view of the storage, against the last pass, plus the
// memory state and the kernel log: all in logcat, which the problem report carries. Read-only; the script's header has
// the details.
//
// On by default: it is for the user's machine, where the failure happens and where nobody would turn on a switch
// beforehand. Windows only so far, like the download disk next to it.

// MODAVD_RES_WATCH=0, or resource_watch = false in the instance's modavd.toml (instsettings), stops the watcher and
// starts none.

// resWatchTimeout: daemon only starts the two loops in the background and waits up to a second for them (the
// baseline pass with its md5s runs in the watcher, not here).
const resWatchTimeout = 20 * time.Second

// setupResWatch starts the watcher and the logcat reader of the resource files, unless they run already (an adopted
// instance: the script starts at most one of each). settings: off by resource_watch.
func (m *Manager) setupResWatch(ctx context.Context, i int, settings instsettings.Settings) {
	if !root.CurrentPlatform().Windows() {
		return
	}
	remote, ok := m.pushGuestScript(ctx, i, guest.ResWatch)
	if !ok {
		return
	}
	if !settings.ResourceWatch {
		m.shell(ctx, i, "su 0 sh "+remote+" off", resWatchTimeout)
		m.Log.Infof("实例 %d 资源文件监视: 已按 %s 关闭", i, settings.Origin(instsettings.KeyResourceWatch))
		return
	}
	started, status := cutStatus(m.shell(ctx, i, withStatus("su 0 sh "+remote+" daemon", remote), resWatchTimeout).Out)
	if warn, msg := resWatchReport(i, started, status); warn {
		m.Log.Warnf("%s", msg)
	} else {
		m.Log.Infof("%s", msg)
	}
}

// resWatchReport judges `modavd-reswatch.sh daemon` + `status`: running when both the pass loop and the logcat loop
// list a pid. The message names the listed games that are installed and what the script says about each.
func resWatchReport(i int, started, status string) (warn bool, msg string) {
	lines := parseStatusLines(status)
	if lines["watchers"] == "" || lines["errwatch"] == "" {
		return true, fmt.Sprintf("实例 %d 资源文件监视没起来: %s", i, tail(strings.TrimSpace(started)+" / "+status, 300))
	}
	var games []string
	for _, line := range outputLines(status) {
		pkg, state, ok := strings.Cut(line, ":")
		state = strings.TrimSpace(state)
		if !ok || pkg == "watchers" || pkg == "errwatch" || state == "" || state == "not installed" {
			continue
		}
		games = append(games, pkg+"（"+resWatchState(state)+"）")
	}
	if len(games) == 0 {
		return false, fmt.Sprintf("实例 %d 资源文件监视: 守护已起（pid %s，读日志 pid %s），名单里的游戏都没装", i,
			lines["watchers"], lines["errwatch"])
	}
	return false, fmt.Sprintf("实例 %d 资源文件监视: 守护已起（pid %s，读日志 pid %s）；%s", i, lines["watchers"],
		lines["errwatch"], strings.Join(games, "，"))
}

// resWatchState puts the script's status of a package into the log's language: "not scanned yet", or "watching N
// files, M missing" with "; last scene at <time>" after it; one it does not know stays as it is.
func resWatchState(state string) string {
	if state == "not scanned yet" {
		return "还没扫过"
	}
	watched, scene, _ := strings.Cut(state, "; last scene at ")
	var files, missing int
	if n, err := fmt.Sscanf(watched, "watching %d files, %d missing", &files, &missing); err != nil || n != 2 {
		return state
	}
	text := fmt.Sprintf("盯着 %d 个文件，%d 个不在", files, missing)
	if scene = strings.TrimSpace(scene); scene != "" {
		text += fmt.Sprintf("，上次出错现场 %s", scene)
	}
	return text
}
