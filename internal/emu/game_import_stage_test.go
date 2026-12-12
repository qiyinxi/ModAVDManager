// Copyright 2026 jinghero. SPDX-License-Identifier: AGPL-3.0-or-later
package emu

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"modavd/internal/errs"
	"modavd/internal/logx"
	"modavd/internal/testutil"
)

// posixShell runs guest scripts with a real POSIX shell on this computer (the test is skipped without one). Git for
// Windows keeps its tools in ..\usr\bin; Windows' own find.exe and sort.exe must not be the ones that run.
func posixShell(t *testing.T) (string, func(script string) (string, error)) {
	t.Helper()
	testutil.SkipGuestShellOnWindows(t)
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	bin := filepath.Dir(sh)
	path := "PATH=" + bin + string(os.PathListSeparator) + filepath.Join(bin, "..", "usr", "bin") + string(os.PathListSeparator) + os.Getenv("PATH")
	run := func(script string) (string, error) {
		cmd := exec.Command(sh, "-c", script)
		cmd.Env = append(os.Environ(), path)
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	// The guest's mv (toybox) and GNU mv know -T; BSD mv (macOS) does not. There, -nT is played by a mv that
	// renames only when the target does not exist. Replacement is exercised only on regular files.
	shim := ""
	if _, err := run(`d=$(mktemp -d) && mkdir "$d/a" && mv -nT "$d/a" "$d/b" && [ -d "$d/b" ]; s=$?; rm -rf "$d"; exit $s`); err != nil {
		shim = `mv() { if [ "$1" = -nT ] && [ $# = 3 ]; then [ -e "$3" ] || [ -L "$3" ] || command mv -n "$2" "$3"; return; fi; if [ "$1" = -fT ] && [ -f "$3" ]; then command mv -f "$2" "$3"; return; fi; command mv "$@"; }` + "\n"
	}
	return sh, func(script string) (string, error) { return run(shim + script) }
}

func writeStageFile(t *testing.T, name, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func stagingDirsIn(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var found []string
	for _, e := range entries {
		if e.IsDir() && len(e.Name()) == len(".modavd-import.XXXXXXXX") && strings.HasPrefix(e.Name(), ".modavd-import.") {
			found = append(found, e.Name())
		}
	}
	return found
}

// Run both guest commands and the same host-side check used between preparation and renaming.
func publishOnDisk(posix func(string) (string, error), fake, stage, name, target string, overwrite bool, check func() error) error {
	dst := importDevice{exec: func(_ context.Context, args ...string) (string, error) {
		// Supply the test tree's mount IDs on hosts without Linux fdinfo.
		script := strings.Replace(args[len(args)-1], importMountID, "", 1)
		return posix(fake + script)
	}}
	return publishResource(context.Background(), dst, stage, stage+"/"+name, target, overwrite, check)
}

func gamesStopped() error { return nil }

// ModAVD/ModAVD#281 (1): a resource merged into a directory that is another mount gets a staging directory of its
// own in there, deeper than the cleanup of the resource's parent looks. The publish writes that directory down in
// the item's staging directory before it makes it, so the cleanup after an interruption removes both. The other mount
// is played by giving the directory a different mount ID; the interruption kills the copy's subshell
// right after cp, as an ended adb session would.
func TestPublishOnOtherMountIsCleanedAfterInterruption(t *testing.T) {
	_, posix := posixShell(t)
	for _, killed := range []bool{false, true} {
		name := "finishes"
		if killed {
			name = "killed after the copy"
		}
		t.Run(name, func(t *testing.T) {
			root := filepath.ToSlash(t.TempDir())
			parent := root + "/files"
			mount := parent + "/dl" // the selected resource, already there and another mount
			stage := parent + "/.modavd-import.AbCd1234"
			writeStageFile(t, mount+"/old.bin", "old")
			writeStageFile(t, mount+"/.modavd-import.short/keep", "x") // not a staging name
			writeStageFile(t, stage+"/dl/new.bin", "new")
			// Not below the resource's parent: a list naming it must not make the cleanup touch it.
			writeStageFile(t, root+"/elsewhere/.modavd-import.ZZZZ9999/keep", "x")
			fake := `mount_id() { case "$1" in "` + mount + `"|"` + mount + `"/*) echo 2 ;; *) echo 1 ;; esac; }
df() { printf 'Filesystem 1K-blocks Used Available Use%% Mounted\nx 9 1 999999 1%% /\n'; }
`
			if killed {
				// The copy runs in a subshell of its own. POSIX sh has no variable for a subshell's PID ($$ is the
				// main shell's; $BASHPID is bash only, and dash and macOS' bash 3.2 leave it empty), so a child
				// shell kills its parent, the subshell. The command after it keeps the child from being exec'd
				// in the subshell's place.
				fake += "cp() { command cp \"$@\" || return; command sh -c 'kill -9 \"$PPID\"'; return 99; }\n"
			}
			err := publishOnDisk(posix, fake, stage, "dl", mount, false, gamesStopped)
			if killed != (err != nil) {
				t.Fatalf("publish err=%v", err)
			}
			list, err := os.ReadFile(stage + "/" + importMounts)
			if err != nil || strings.TrimSpace(string(list)) != mount {
				t.Fatalf("list %q, err=%v", list, err)
			}
			deep := stagingDirsIn(t, mount)
			_, published := os.Stat(mount + "/new.bin")
			if killed {
				if len(deep) != 1 || published == nil {
					t.Fatalf("an interrupted copy left %q, published=%v", deep, published == nil)
				}
				// Another line naming a directory outside the parent, and a repeated one.
				f, err := os.OpenFile(stage+"/"+importMounts, os.O_APPEND|os.O_WRONLY, 0)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := f.WriteString(root + "/elsewhere\n" + mount + "\n"); err != nil {
					t.Fatal(err)
				}
				f.Close()
			} else if len(deep) != 1 || published != nil {
				t.Fatalf("left %q, published=%v", deep, published == nil)
			}
			// The next import's cleanup of the resource's parent.
			g := &scriptedGuest{reply: posix}
			if err := removeStaleImportDirs(context.Background(), g.device(), []string{parent}); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(stage); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("staging directory still there: %v", err)
			}
			if left := stagingDirsIn(t, mount); len(left) != 0 {
				t.Fatalf("staging directory on the other mount still there: %q", left)
			}
			for _, keep := range []string{mount + "/old.bin", mount + "/.modavd-import.short/keep", root + "/elsewhere/.modavd-import.ZZZZ9999/keep"} {
				if _, err := os.Stat(keep); err != nil {
					t.Fatalf("removed %s: %v", keep, err)
				}
			}
		})
	}
}

// Simulate a launch during a real comparison or destination-volume copy. The first file
// in the selection is also pending, so a blocked publish must preserve both old files.
func TestPublishChecksAfterResourcePreparation(t *testing.T) {
	_, posix := posixShell(t)
	for _, operation := range []string{"cmp", "cp"} {
		for _, side := range []string{"source", "target"} {
			t.Run(operation+"/"+side, func(t *testing.T) {
				parent := filepath.ToSlash(t.TempDir())
				stage, target := parent+"/.modavd-import.AbCd1234", parent+"/files"
				marker := parent + "/running"
				for _, name := range []string{"a.bin", "z 'quoted'.bin"} {
					writeStageFile(t, stage+"/files/"+name, "updated")
					writeStageFile(t, target+"/"+name, "old")
				}
				fake := "mount_id() { echo 1; }\n"
				if operation == "cp" {
					fake = `mount_id() { case "$1" in "` + target + `"|"` + target + `"/*) echo 2 ;; *) echo 1 ;; esac; }
df() { printf 'Filesystem 1K-blocks Used Available Use%% Mounted\nx 9 1 999999 1%% /\n'; }
`
				}
				// Start the game as the operation begins and let the real cmp/cp finish.
				fake += operation + "() { touch " + importQuote(marker) + " && command " + operation + " \"$@\"; }\n"
				started := &scriptedGuest{reply: func(string) (string, error) {
					if _, err := os.Stat(marker); err == nil {
						return "NAME\ninit\nexample.game:service\nexit:0\n", nil
					}
					return "NAME\ninit\nexit:0\n", nil
				}}
				src, dst := &scriptedGuest{}, started
				if side == "source" {
					src, dst = started, src
				}
				check := func() error {
					return checkGamesStopped(context.Background(), src.device(), dst.device(), []ImportGame{{Package: "example.game"}})
				}
				if err := check(); err != nil {
					t.Fatal(err)
				}
				err := publishOnDisk(posix, fake, stage, "files", target, true, check)
				if errs.CodeOf(err) != errs.PrecheckFailed {
					t.Fatalf("publish: %v", err)
				}
				for _, name := range []string{"a.bin", "z 'quoted'.bin"} {
					got, err := os.ReadFile(target + "/" + name)
					if err != nil || string(got) != "old" {
						t.Fatalf("%s: %q, %v", name, got, err)
					}
				}
				if _, err := posix(importUnstage + "\nunstage " + importQuote(stage) + " " + importQuote(parent)); err != nil {
					t.Fatal(err)
				}
				if len(stagingDirsIn(t, parent))+len(stagingDirsIn(t, target)) != 0 {
					t.Fatal("staging directories left after cleanup")
				}
			})
		}
	}
}

// A game starting after an earlier batch stops the remaining, already-prepared moves.
func TestPublishRechecksEachBatch(t *testing.T) {
	const stage, target = "/files/.modavd-import.AbCd1234/item", "/files/item"
	var plan strings.Builder
	for i := range 100 {
		suffix := fmt.Sprintf("/%03d.bin", i)
		plan.WriteString("-fT\x00" + stage + suffix + "\x00" + target + suffix + "\x00")
	}
	renamed, checks := 0, 0
	dst := importDevice{exec: func(_ context.Context, args ...string) (string, error) {
		s := args[len(args)-1]
		if strings.Contains(s, "publish()") {
			return plan.String(), nil
		}
		renamed += strings.Count(s, "\nrename_item -fT ")
		return "", nil
	}}
	running := errors.New("game started")
	check := func() error {
		checks++
		if checks == 2 {
			return running
		}
		return nil
	}
	err := publishResource(context.Background(), dst, "/files/.modavd-import.AbCd1234", stage, target, true, check)
	if !errors.Is(err, running) || checks != 2 || renamed <= 0 || renamed >= 100 {
		t.Fatalf("checks=%d renamed=%d err=%v", checks, renamed, err)
	}
}

// Android can create a download directory between the existence check and mv -nT.
// Merge that directory as if it had existed at the start, keeping its own files.
func TestPublishMergesDirectoryCreatedDuringRename(t *testing.T) {
	_, posix := posixShell(t)
	for _, overwrite := range []bool{false, true} {
		parent := filepath.ToSlash(t.TempDir())
		stage, target := parent+"/.modavd-import.AbCd1234", parent+"/files"
		writeStageFile(t, stage+"/files/assets", "source")
		fake := `mount_id() { echo 1; }
mv() {
 if [ "$1" = -nT ] && [ "$3" = "` + target + `" ] && [ ! -e "$3" ]; then
   mkdir "$3" && printf local > "$3/save" || return 1
 fi
 if [ "$1" = -nT ]; then
   [ -e "$3" ] || [ -L "$3" ] || command mv -n "$2" "$3"
   return
 fi
 command mv "$@"
}
`
		err := publishOnDisk(posix, fake, stage, "files", target, overwrite, gamesStopped)
		if err != nil {
			t.Fatalf("overwrite=%v: %v", overwrite, err)
		}
		for file, content := range map[string]string{"assets": "source", "save": "local"} {
			got, err := os.ReadFile(target + "/" + file)
			if err != nil || string(got) != content {
				t.Fatalf("overwrite=%v %s: %q, %v", overwrite, file, got, err)
			}
		}
	}
}

func TestPublishOverwriteMergesResources(t *testing.T) {
	_, posix := posixShell(t)
	parent := filepath.ToSlash(t.TempDir())
	stage, target := parent+"/.modavd-import.AbCd1234", parent+"/files"
	writeStageFile(t, stage+"/files/assets", "updated")
	writeStageFile(t, target+"/assets", "old")
	writeStageFile(t, target+"/save", "local")
	// Model a separate resource mount, including the staging copy used for replacement.
	fake := `mount_id() { case "$1" in "` + target + `"|"` + target + `"/*) echo 2 ;; *) echo 1 ;; esac; }
df() { printf 'Filesystem 1K-blocks Used Available Use%% Mounted\nx 9 1 999999 1%% /\n'; }
`
	for _, overwrite := range []bool{false, true, true} {
		err := publishOnDisk(posix, fake, stage, "files", target, overwrite, gamesStopped)
		var exit *exec.ExitError
		if overwrite && err != nil || !overwrite && (!errors.As(err, &exit) || exit.ExitCode() != 73) {
			t.Fatalf("overwrite=%v: %v", overwrite, err)
		}
		want := "old"
		if overwrite {
			want = "updated"
		}
		for file, content := range map[string]string{"assets": want, "save": "local"} {
			got, err := os.ReadFile(target + "/" + file)
			if err != nil || string(got) != content {
				t.Fatalf("%s: %q, %v", file, got, err)
			}
		}
	}
	writeStageFile(t, stage+"/files/save/child", "file-directory conflict")
	if err := publishOnDisk(posix, fake, stage, "files", target, true, gamesStopped); err == nil {
		t.Fatal("replaced a file with a directory")
	}
}

// A staging directory whose other ones cannot all be removed is kept, with its list, for the next cleanup; the
// cleanup goes on with the next one and reports the failure.
func TestUnstageKeepsTheListWhenARemovalFails(t *testing.T) {
	_, posix := posixShell(t)
	root := filepath.ToSlash(t.TempDir())
	parent := root + "/files"
	stuck, done := parent+"/.modavd-import.AbCd1234", parent+"/.modavd-import.EfGh5678"
	writeStageFile(t, stuck+"/"+importMounts, parent+"/dl\n")
	writeStageFile(t, parent+"/dl/.modavd-import.QwEr5678/item", "x")
	writeStageFile(t, done+"/item", "x")
	// rm fails for the directory on the other mount only.
	fake := `rm() { case "$2" in */dl/*) return 1 ;; esac; command rm "$@"; }` + "\n"
	var logged []string
	g := &scriptedGuest{m: &Manager{Log: logx.New(func(_ logx.Level, msg string) { logged = append(logged, msg) })}, reply: func(script string) (string, error) { return posix(fake + script) }}
	dev := g.device()
	if err := removeStaleImportDirs(context.Background(), dev, []string{parent}); err != nil {
		t.Fatal(err)
	}
	if len(logged) != 1 {
		t.Fatalf("logged %q", logged)
	}
	if _, err := os.Stat(stuck + "/" + importMounts); err != nil {
		t.Fatalf("the list went with a failed removal: %v", err)
	}
	if _, err := os.Stat(done); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the next staging directory was not removed: %v", err)
	}
}

// The item's own name cannot be the list's.
func TestCopyResourceRefusesTheListName(t *testing.T) {
	g := &scriptedGuest{}
	err := copyResource(context.Background(), g.device(), g.device(), "/sdcard/Android/data/example.game/files/"+importMounts, 1, 0, "", false, &importProgress{})
	if errs.CodeOf(err) != errs.InvalidArgument || len(g.scripts) != 0 {
		t.Fatalf("err=%v scripts=%q", err, g.scripts)
	}
}

// ModAVD/ModAVD#281 (2): an import does not start while a command of an earlier one still runs on the target.
func TestCheckNoLiveImport(t *testing.T) {
	for _, tc := range []struct {
		name  string
		reply string
		err   error
		code  string
	}{
		{"nothing running", "", nil, ""},
		{"blank lines", "\n\r\n", nil, ""},
		{"a publish still running", "/proc/4321/cmdline\n", nil, errs.PrecheckFailed},
		{"adb failed", "", errors.New("adb: boom"), "error"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := &scriptedGuest{reply: func(string) (string, error) { return tc.reply, tc.err }}
			err := checkNoLiveImport(context.Background(), g.device())
			if (tc.code == "") != (err == nil) || tc.code == errs.PrecheckFailed && errs.CodeOf(err) != tc.code || tc.code == "error" && errs.CodeOf(err) == errs.PrecheckFailed {
				t.Fatalf("err=%v", err)
			}
			if len(g.scripts) != 1 || strings.Contains(g.scripts[0], "modavd-import-live") {
				t.Fatalf("the check would find itself: %q", g.scripts)
			}
		})
	}
	// The commands that can outlive their adb client carry the mark.
	if cmd := preparePublishCommand("/a/.modavd-import.AbCd1234", "/a/.modavd-import.AbCd1234/x", "/a/x", false); !strings.HasPrefix(cmd, importLive) {
		t.Fatalf("publish: %q", cmd)
	}
	fakeStream(t, func(string, string) int { return 10 })
	g := &scriptedGuest{reply: func(script string) (string, error) {
		if strings.Contains(script, "ps -A -o NAME") {
			return "NAME\ninit\nexit:0\n", nil
		}
		if strings.Contains(script, "pm install") {
			return "Success\n", nil
		}
		return "", nil
	}}
	if err := copyAPKs(context.Background(), g.device(), g.device(), "example.game", []string{"/data/app/x/base.apk"}, false, 10, &importProgress{}); err != nil {
		t.Fatal(err)
	}
	installs := 0
	for _, s := range g.scripts {
		if strings.Contains(s, "pm install") {
			if installs++; !strings.HasPrefix(s, importLive) {
				t.Fatalf("pm install: %q", s)
			}
		}
	}
	if installs != 1 {
		t.Fatalf("scripts=%q", g.scripts)
	}
}

// The check on real processes: a shell carrying the mark is found until it ends, and the check does not find itself.
func TestCheckNoLiveImportOnDisk(t *testing.T) {
	sh, posix := posixShell(t)
	// The check reads the guest's /proc, which a Linux kernel has (and Git for Windows plays); macOS has none, and
	// there the check would find nothing. grep exits 1 for no match, and only more than 1 is an error.
	if out, err := posix(`set -- /proc/[0-9]*/cmdline; [ -e "$1" ] || exit 1; grep -lsF -e x /dev/null; [ $? -le 1 ]`); err != nil {
		t.Skip("no /proc with command lines here: ", out, err)
	}
	g := &scriptedGuest{reply: posix}
	if err := checkNoLiveImport(context.Background(), g.device()); err != nil {
		t.Fatalf("found something before any import: %v", err)
	}
	live := exec.Command(sh, "-c", importLive+"read x; true")
	in, err := live.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := live.Start(); err != nil {
		t.Fatal(err)
	}
	pid := live.Process.Pid
	ended := false
	end := func() {
		if !ended {
			ended = true
			in.Close()
			if err := waitTimeout(live, 10*time.Second); err != nil {
				t.Errorf("the marked shell %d did not end: %v", pid, err)
			}
		}
	}
	t.Cleanup(end)
	deadline := time.Now().Add(10 * time.Second)
	for {
		err := checkNoLiveImport(context.Background(), g.device())
		if errs.CodeOf(err) == errs.PrecheckFailed {
			break
		}
		if err != nil || time.Now().After(deadline) {
			t.Fatalf("the marked shell was not found: %v", err)
		}
		time.Sleep(200 * time.Millisecond)
	}
	end()
	if err := checkNoLiveImport(context.Background(), g.device()); err != nil {
		t.Fatalf("still found after it ended: %v", err)
	}
}

// waitTimeout waits for cmd, and ends its own process (by the PID it started) when it does not exit in time.
func waitTimeout(cmd *exec.Cmd, d time.Duration) error {
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		return err
	case <-time.After(d):
		cmd.Process.Kill()
		<-done
		return io.ErrNoProgress
	}
}
