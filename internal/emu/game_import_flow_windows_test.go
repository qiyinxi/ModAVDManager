//go:build windows

// Copyright 2026 jinghero. SPDX-License-Identifier: AGPL-3.0-or-later
package emu

import (
	"context"
	"slices"
	"strings"
	"testing"

	"modavd/internal/errs"
	"modavd/internal/logx"
)

const (
	flowSum = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	flowDF  = "Filesystem 1K-blocks Used Available Use% Mounted on\n/dev/block 100000000 1 99999999 1% /data\n"
)

// flowGuests are a source and a target answering importGame's queries. The target holds the app already when
// installed is true.
func flowGuests(t *testing.T, installed bool) (src, dst *scriptedGuest) {
	t.Helper()
	m := &Manager{Root: managerTestRoot(t, 1), Log: logx.Nop()}
	apk := "package:/data/app/~~x/example.game-1/base.apk\n"
	common := func(script string) (string, bool) {
		switch {
		case strings.Contains(script, "ps -A -o NAME"):
			return "NAME\ninit\nexit:0\n", true
		case strings.Contains(script, "pm path --user 0"):
			return apk, true
		case strings.Contains(script, "sha256sum"):
			return flowSum + "  /data/app/~~x/example.game-1/base.apk\n", true
		}
		return "", false
	}
	src = &scriptedGuest{reply: func(script string) (string, error) {
		if out, ok := common(script); ok {
			return out, nil
		}
		switch {
		case strings.Contains(script, "-printf '%s"):
			if strings.Contains(script, "/sdcard/") {
				return "200", nil
			}
			return "100", nil
		}
		return "", nil
	}}
	dst = &scriptedGuest{reply: func(script string) (string, error) {
		if out, ok := common(script); ok {
			return out, nil
		}
		switch {
		case strings.Contains(script, "pm list packages -u"):
			if installed {
				return "package:example.game\n", nil
			}
			return "", nil
		case strings.Contains(script, "pm list packages -U"):
			return "package:example.game uid:10123\n", nil
		case strings.Contains(script, "df -Pk") && !strings.Contains(script, "publish()"):
			return flowDF, nil
		case strings.Contains(script, "pm install"):
			return "Success\n", nil
		}
		return "", nil
	}}
	src.m, dst.m = m, m
	return src, dst
}

func (g *scriptedGuest) index(sub string) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.IndexFunc(g.scripts, func(s string) bool { return strings.Contains(s, sub) })
}

// ModAVD/ModAVD#272: the leftovers are gone before the space check, whether or not the app is installed yet, and
// the ones in the package's own directories are removed as the app's UID.
func TestImportGameRemovesStaleDirsBeforeCopying(t *testing.T) {
	for _, installed := range []bool{false, true} {
		name := "installing"
		if installed {
			name = "already installed"
		}
		t.Run(name, func(t *testing.T) {
			fakeStream(t, func(read, write string) int {
				if strings.HasPrefix(write, "cat > ") {
					return 100
				}
				return 200
			})
			src, dst := flowGuests(t, installed)
			sd, dd := src.device(), dst.device()
			g := ImportGame{Package: "example.game", Data: []string{"files/assets"}}
			res, err := importGame(context.Background(), sd, dd, g, nil)
			if err != nil {
				t.Fatal(err)
			}
			if res.ResourceBytes != 200 {
				t.Fatalf("result=%+v", res)
			}
			tmp := dst.index("for s in")
			df := dst.index("df -Pk")
			if tmp < 0 || df < 0 || tmp > df || !strings.Contains(dst.scripts[tmp], "/data/local/tmp") || strings.Contains(dst.scripts[tmp], "su 10123") {
				t.Fatalf("/data/local/tmp cleanup at %d, space check at %d: %q", tmp, df, dst.scripts)
			}
			app := "/sdcard/Android/data/example.game/files"
			appClean := -1
			for i, s := range dst.scripts {
				if strings.Contains(s, "for s in") && strings.Contains(s, app) && strings.Contains(s, "su 10123,10123,9997") {
					appClean = i
					break
				}
			}
			stage := dst.index(app + "/.modavd-import.XXXXXXXX") // the first staging directory in the app's directory
			if appClean < 0 || stage < 0 || appClean > stage {
				t.Fatalf("app directory cleanup at %d, staging at %d: %q", appClean, stage, dst.scripts)
			}
			if installed && appClean > df {
				t.Fatalf("an installed app's directories must be cleaned before the space check: %d > %d", appClean, df)
			}
		})
	}
}

func TestImportGameUpdatesInstalledAPKs(t *testing.T) {
	for _, tc := range []struct {
		name                 string
		overwrite, different bool
		installResult        string
		wantError            string
	}{
		{"default rejects different APKs", false, true, "", "目标已有不同的"},
		{"same APK is reused", true, false, "", ""},
		{"update in place", true, true, "Success", ""},
		{"Android rejects update", true, true, "Failure [INSTALL_FAILED_UPDATE_INCOMPATIBLE]", "INSTALL_FAILED_UPDATE_INCOMPATIBLE"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fakeStream(t, func(read, write string) int {
				if strings.HasPrefix(write, "cat > ") {
					return 100
				}
				return 200
			})
			src, dst := flowGuests(t, true)
			reply := dst.reply
			dst.reply = func(script string) (string, error) {
				switch {
				case tc.different && strings.Contains(script, "sha256sum"):
					return strings.Repeat("a", 64) + "  /data/app/game/base.apk", nil
				case strings.Contains(script, "pm install"):
					return tc.installResult, nil
				}
				return reply(script)
			}
			g := ImportGame{Package: "example.game", Data: []string{"files/assets"}, Overwrite: tc.overwrite}
			res, err := importGame(context.Background(), src.device(), dst.device(), g, nil)
			if tc.wantError == "" && err != nil || tc.wantError != "" && (err == nil || !strings.Contains(err.Error(), tc.wantError)) {
				t.Fatalf("got %v, want %q", err, tc.wantError)
			}
			if dst.ran("pm install -r --user 0 --pkg example.game") != (tc.overwrite && tc.different) || dst.ran("uninstall") {
				t.Fatalf("unexpected install: %q", dst.scripts)
			}
			if dst.ran("overwrite=true") != (tc.wantError == "") {
				t.Fatalf("unexpected resource publish: %q", dst.scripts)
			}
			var wantAPKBytes int64
			if tc.different {
				wantAPKBytes = 100
			}
			if tc.wantError == "" && (res.ResourceBytes != 200 || res.APKBytes != wantAPKBytes) {
				t.Fatalf("unexpected transfer: %+v", res)
			}
		})
	}
}

// Installation may start the updated app's receivers, or the user may start either game while APKs transfer.
func TestImportGameStopsIfGameStartsDuringInstall(t *testing.T) {
	for _, side := range []string{"target", "source"} {
		t.Run(side, func(t *testing.T) {
			resourceWrites := 0
			fakeStream(t, func(read, write string) int {
				if !strings.HasPrefix(write, "cat > ") {
					resourceWrites++
				}
				return 100
			})
			src, dst := flowGuests(t, true)
			installed := false
			sourceReply, targetReply := src.reply, dst.reply
			src.reply = func(script string) (string, error) {
				if side == "source" && installed && strings.Contains(script, "ps -A -o NAME") {
					return "NAME\ninit\nexample.game:service\nexit:0\n", nil
				}
				return sourceReply(script)
			}
			dst.reply = func(script string) (string, error) {
				switch {
				case strings.Contains(script, "sha256sum"):
					return strings.Repeat("a", 64) + "  /data/app/game/base.apk", nil
				case strings.Contains(script, "pm install"):
					installed = true
				case side == "target" && installed && strings.Contains(script, "ps -A -o NAME"):
					return "NAME\ninit\nexample.game:service\nexit:0\n", nil
				}
				return targetReply(script)
			}
			g := ImportGame{Package: "example.game", Data: []string{"files/assets"}, Overwrite: true}
			_, err := importGame(context.Background(), src.device(), dst.device(), g, nil)
			if errs.CodeOf(err) != errs.PrecheckFailed || !strings.Contains(err.Error(), "example.game 正在运行") {
				t.Fatalf("expected a running game to block resource writes, got %v", err)
			}
			if !installed || resourceWrites != 0 || dst.ran("publish()") {
				t.Fatalf("installed=%v resource writes=%d scripts=%q", installed, resourceWrites, dst.scripts)
			}
		})
	}
}

// A MuMu source keeps some games in /pcgame/game-app/<random>.apk with no base.apk. The single APK installs as is.
func TestImportGameFromSinglePCGameAPK(t *testing.T) {
	fakeStream(t, func(read, write string) int { return 100 })
	src, dst := flowGuests(t, false)
	orig := src.reply
	src.reply = func(script string) (string, error) {
		switch {
		case strings.Contains(script, "pm path --user 0"):
			return "package:/pcgame/game-app/Yxmrfz2.apk\n", nil
		case strings.Contains(script, "sha256sum"):
			return flowSum + "  /pcgame/game-app/Yxmrfz2.apk\n", nil
		}
		return orig(script)
	}
	res, err := importGame(context.Background(), src.device(), dst.device(), ImportGame{Package: "example.game"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.APKBytes != 100 {
		t.Fatalf("result=%+v", res)
	}
	i := dst.index("pm install")
	if i < 0 || !strings.Contains(dst.scripts[i], "pm install -R ") || !strings.Contains(dst.scripts[i], "/Yxmrfz2.apk") || strings.Contains(dst.scripts[i], "base.apk") {
		t.Fatalf("install at %d: %q", i, dst.scripts)
	}
}

// Files the shell user cannot read (a game's crash dumps) are left out: the size, the read command and the log
// follow, and the rest of the resource is imported. Without such files the read command is unchanged.
func TestImportGameSkipsUnreadableFiles(t *testing.T) {
	for _, unreadable := range []bool{true, false} {
		name := "none unreadable"
		if unreadable {
			name = "unreadable"
		}
		t.Run(name, func(t *testing.T) {
			var reads []string
			want := 200
			if unreadable {
				want = 150
			}
			fakeStream(t, func(read, write string) int {
				if !strings.HasPrefix(write, "cat > ") {
					reads = append(reads, read)
				}
				return want
			})
			src, dst := flowGuests(t, true)
			orig := src.reply
			src.reply = func(script string) (string, error) {
				if strings.Contains(script, "[ -r ") {
					if unreadable {
						return "30\t/sdcard/Android/data/example.game/files/assets/tombstone_00\n20\t/sdcard/Android/data/example.game/files/assets/a b\n", nil
					}
					return "", nil
				}
				return orig(script)
			}
			var logged []string
			dst.m.Log = logx.New(func(_ logx.Level, msg string) { logged = append(logged, msg) })

			g := ImportGame{Package: "example.game", Data: []string{"files/assets"}}
			res, err := importGame(context.Background(), src.device(), dst.device(), g, nil)
			if err != nil {
				t.Fatal(err)
			}
			if res.ResourceBytes != int64(want) {
				t.Fatalf("result=%+v", res)
			}
			if len(reads) != 1 || strings.Contains(reads[0], "|| [ $? = 1 ]") != unreadable {
				t.Fatalf("reads=%q", reads)
			}
			warned := len(logged) == 1 && strings.Contains(logged[0], "跳过了 2 个读不了的文件") && strings.Contains(logged[0], "tombstone_00")
			if warned != unreadable || (!unreadable && len(logged) != 0) {
				t.Fatalf("logged=%q", logged)
			}
			if !dst.ran("publish()") {
				t.Fatalf("not published: %q", dst.scripts)
			}
		})
	}
}
