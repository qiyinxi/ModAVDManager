package emu

import (
	"bytes"
	"context"
	"crypto/sha256"
	"debug/elf"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"modavd/internal/avd"
	"modavd/internal/guest"
	"modavd/internal/instsettings"
	"modavd/internal/root"
)

// The launch prefetch (guest.LaunchPrefetch, ModAVD/ModAVD#509). The first start of a game after a cold boot took
// about 3.7 s longer than a second start in the same boot (Arknights, 12-11), about 2.2 s of it before the title
// page, and read 200-300 MB more from the disk. A guest daemon replays, right after the boot, the file ranges the game
// played last had in the page cache at its last start (recorded with mincore once it has run 2 minutes without a
// record), reading them at nice 10 in the background. Read-only for the game's files: what it costs at worst is page
// cache that nobody uses, which is the first to be reclaimed. The script's header has the details.
//
// The guest program (guest.PrefetchTool) is not in modavd: the package carries it next to the execution bridge, built
// from ModAVD's prefetch/ with the NDK. A package without it (an older SDK) only gets an info line.
//
// On by default (only gains, nothing changed). Windows and x86_64 guests only, like the tool.

// MODAVD_LAUNCH_PREFETCH=0, or launch_prefetch = false in the instance's modavd.toml (instsettings), stops the daemon
// and a replay or record in flight and starts none; the manifests stay in the guest.

// launchPrefetchTimeout: daemon starts the replay and the watcher in the background and waits up to a second for the
// watcher.
const launchPrefetchTimeout = 20 * time.Second

// guestPrefetchTool is where the tool goes in the guest (the script's default BIN).
var guestPrefetchTool = guest.Remote(guest.PrefetchTool)

// prefetchToolPath is the tool in the SDK the instance runs on.
func (m *Manager) prefetchToolPath() string {
	return filepath.Join(m.bridgePayloadDir(), guest.PrefetchTool)
}

// setupLaunchPrefetch pushes the tool when the guest's copy differs from the package's, then starts the daemon (once
// per boot it replays; an adopted instance keeps its watcher). settings: off by launch_prefetch.
func (m *Manager) setupLaunchPrefetch(ctx context.Context, inst *avd.Instance, settings instsettings.Settings) {
	if !root.CurrentPlatform().Windows() || !bridgeGuestSupported(inst.Config) {
		return
	}
	i := inst.Index
	remote, ok := m.pushGuestScript(ctx, i, guest.LaunchPrefetch)
	if !ok {
		return
	}
	if !settings.LaunchPrefetch {
		m.shell(ctx, i, "su 0 sh "+remote+" off", launchPrefetchTimeout)
		m.Log.Infof("实例 %d 启动预读: 已按 %s 关闭", i, settings.Origin(instsettings.KeyLaunchPrefetch))
		return
	}
	local := m.prefetchToolPath()
	b, err := os.ReadFile(local)
	if errors.Is(err, os.ErrNotExist) {
		m.Log.Infof("实例 %d 启动预读: 这个包里没有客体程序 %s，跳过", i, local)
		return
	}
	if err == nil {
		err = prefetchToolCheck(b)
	}
	if err != nil {
		m.Log.Warnf("实例 %d 启动预读: 包里的客体程序不能用（%v），跳过", i, err)
		return
	}
	if !m.ensurePrefetchTool(ctx, i, local, b) {
		return
	}
	started := m.shell(ctx, i, "su 0 sh "+remote+" daemon", launchPrefetchTimeout).Out
	status := m.shell(ctx, i, "su 0 sh "+remote+" status", 0).Out
	if warn, msg := launchPrefetchReport(i, started, status); warn {
		m.Log.Warnf("%s", msg)
	} else {
		m.Log.Infof("%s", msg)
	}
}

// prefetchToolCheck: the package's tool is an x86_64 Linux executable (a damaged or wrong file is not pushed).
func prefetchToolCheck(b []byte) error {
	if len(b) == 0 || len(b) > 16<<20 {
		return fmt.Errorf("大小 %d 字节不对", len(b))
	}
	exe, err := elf.NewFile(bytes.NewReader(b))
	if err != nil {
		return fmt.Errorf("不是 ELF: %w", err)
	}
	defer exe.Close()
	if exe.Class != elf.ELFCLASS64 || exe.Machine != elf.EM_X86_64 || (exe.Type != elf.ET_EXEC && exe.Type != elf.ET_DYN) {
		return errors.New("不是 x86_64 的可执行文件")
	}
	return nil
}

// ensurePrefetchTool makes the guest's tool the package's (b, read from local): pushed beside it and moved over it
// when the hashes differ. A replay running the old one goes on with it.
func (m *Manager) ensurePrefetchTool(ctx context.Context, i int, local string, b []byte) bool {
	s := sha256.Sum256(b)
	sum := hex.EncodeToString(s[:])
	if sumOf(m.shell(ctx, i, "sha256sum "+guestPrefetchTool+" 2>/dev/null", 0).Out) == sum {
		return true
	}
	if !m.push(ctx, i, local, guestPrefetchTool+".new") {
		return false
	}
	if r := m.shell(ctx, i, "chmod 755 "+guestPrefetchTool+".new && mv -f "+guestPrefetchTool+".new "+guestPrefetchTool, 0); r.Code != 0 {
		m.Log.Warnf("实例 %d 启动预读: 换不了客体程序: %s", i, orText(tail(r.Out, 200), fmt.Sprintf("退出码 %d", r.Code)))
		return false
	}
	return true
}

// launchPrefetchReport judges `modavd-prefetch.sh daemon` + `status`: running when a watcher pid is listed. The
// message says what this boot's replay does and which manifests there are.
func launchPrefetchReport(i int, started, status string) (warn bool, msg string) {
	lines := parseStatusLines(status)
	if lines["watchers"] == "" {
		return true, fmt.Sprintf("实例 %d 启动预读没起来: %s", i, tail(strings.TrimSpace(started)+" / "+status, 300))
	}
	var manifests []string
	for _, line := range outputLines(status) {
		pkg, state, ok := strings.Cut(line, ":")
		state = strings.TrimSpace(state)
		if !ok || pkg == "watchers" || pkg == "boot" || state == "" {
			continue
		}
		manifests = append(manifests, pkg+"（"+prefetchManifestState(state)+"）")
	}
	text := fmt.Sprintf("实例 %d 启动预读: 守护已起（pid %s）；%s", i, lines["watchers"], prefetchBootState(lines["boot"]))
	if len(manifests) == 0 {
		return false, text + "；还没有清单（游戏开着 2 分钟后录）"
	}
	return false, text + "；清单: " + strings.Join(manifests, "，")
}

// prefetchBootState puts the script's "boot:" line into the log's language; one it does not know stays as it is.
func prefetchBootState(state string) string {
	switch {
	case state == "" || state == "not started":
		return "本次开机还没回放"
	case strings.HasPrefix(state, "none"):
		return "本次开机不回放（还没有够大的清单）"
	case strings.HasPrefix(state, "replaying "):
		return "本次开机在后台回放 " + strings.TrimPrefix(state, "replaying ")
	case strings.HasPrefix(state, "replayed "):
		pkg, rest, _ := strings.Cut(strings.TrimPrefix(state, "replayed "), ":")
		return "本次开机已回放 " + pkg + "（" + strings.TrimSpace(rest) + "）"
	case strings.HasPrefix(state, "partial "):
		pkg, rest, _ := strings.Cut(strings.TrimPrefix(state, "partial "), ":")
		return "本次开机只回放了 " + pkg + " 的一部分（" + strings.TrimSpace(rest) + "）"
	case strings.HasPrefix(state, "stale "):
		return "本次开机的清单已过期（游戏更新过），删掉了，下次玩的时候重录: " + strings.TrimPrefix(state, "stale ")
	case strings.HasPrefix(state, "failed "):
		return "本次开机回放失败: " + strings.TrimPrefix(state, "failed ")
	}
	return state
}

// prefetchManifestState: "<n> MB, recorded <h> h ago" as 「<n> MB，<h> 小时前录的」.
func prefetchManifestState(state string) string {
	var mb, hours int
	if n, err := fmt.Sscanf(state, "%d MB, recorded %d h ago", &mb, &hours); err != nil || n != 2 {
		return state
	}
	return fmt.Sprintf("%d MB，%d 小时前录的", mb, hours)
}
