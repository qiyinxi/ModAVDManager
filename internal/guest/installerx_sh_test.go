package guest

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"modavd/internal/testutil"
)

type ixGuest struct {
	t        *testing.T
	sh, root string
	dir      string
	env      []string
}

const ixTestBootID = "e12bdc26-6dd3-4cb5-a597-0e40adce7814"

func newIXGuest(t *testing.T) *ixGuest {
	t.Helper()
	missing := func(reason string) {
		t.Helper()
		if os.Getenv("MODAVD_REQUIRE_INSTALLERX_SH") == "1" {
			t.Fatalf("InstallerX shell test prerequisites: %s", reason)
		}
		t.Skip(reason)
	}
	testutil.SkipGuestShellOnWindows(t)
	sh, err := exec.LookPath("sh")
	if err != nil {
		missing("no sh")
	}
	for _, tool := range []string{"sha256sum", "cut"} {
		if _, err := exec.LookPath(tool); err != nil {
			missing("no " + tool)
		}
	}
	base := testutil.TempDir(t)
	if strings.ContainsAny(base, " \t") {
		missing("the temporary directory has a space in its path")
	}
	g := &ixGuest{
		t:    t,
		sh:   sh,
		root: filepath.ToSlash(filepath.Join(base, "root")),
		dir:  filepath.ToSlash(filepath.Join(base, "push")),
	}
	bin := filepath.Join(base, "bin")
	for _, d := range []string{
		g.dir, bin,
		g.root + "/system/priv-app/GooglePackageInstaller",
		g.root + "/system/etc/permissions",
	} {
		if err := os.MkdirAll(filepath.FromSlash(d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	g.write(g.root+"/system/priv-app/GooglePackageInstaller/GooglePackageInstaller.apk", "stock")
	g.write(g.root+"/proc/sys/kernel/random/boot_id", ixTestBootID+"\n")
	g.write(g.root+"/system/priv-app/GooglePackageInstaller/oat/x86_64/GooglePackageInstaller.odex", "stock-odex")
	stub := func(name, body string) {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	stub("pm", `echo "$*" >> "$MODAVD_IX_ROOT/pm.log"
case "$1" in
path) if [ -f "$MODAVD_IX_ROOT/pm.path" ]; then
        cat "$MODAVD_IX_ROOT/pm.path"
      elif [ -f "$MODAVD_IX_ROOT/system/priv-app/InstallerXRevived/InstallerXRevived.apk" ]; then
        echo package:/system/priv-app/InstallerXRevived/InstallerXRevived.apk
      fi ;;
esac`)
	stub("cmd", `echo "$*" >> "$MODAVD_IX_ROOT/cmd.log"
if [ "$1" = overlay ] && [ "$2" = lookup ]; then
  if [ -f "$MODAVD_IX_ROOT/overlay.val" ]; then
    cat "$MODAVD_IX_ROOT/overlay.val"
  else
    echo com.android.packageinstaller
  fi
elif [ "$1" = overlay ] && [ "$2" = enable ]; then
  if [ -e "$MODAVD_IX_ROOT/overlay.fail" ]; then
    echo "overlay rejected" >&2
    exit 1
  fi
  echo com.rosan.installer.x.revived > "$MODAVD_IX_ROOT/overlay.val"
elif [ "$1" = overlay ] && [ "$2" = disable ]; then
  rm -f "$MODAVD_IX_ROOT/overlay.val"
fi`)
	if _, err := exec.LookPath("flock"); err != nil {
		stub("flock", `[ ! -e "$MODAVD_IX_ROOT/flock.fail" ]`)
	}
	stub("chcon", `shift
f=$(cat "$MODAVD_IX_ROOT/chcon.fail" 2>/dev/null)
if [ -n "$f" ]; then case "$1" in *"$f"*) exit 1 ;; esac; fi
exit 0`)
	stub("cp", `real_cp=/bin/cp
[ -x "$real_cp" ] || real_cp=/usr/bin/cp
if [ -f "$MODAVD_IX_ROOT/cp.fail" ]; then
  while IFS= read -r pat || [ -n "$pat" ]; do
    [ -n "$pat" ] || continue
    for a in "$@"; do
      case "$a" in *"$pat"*) exit 1 ;; esac
    done
  done < "$MODAVD_IX_ROOT/cp.fail"
fi
exec "$real_cp" "$@"`)
	stub("rm", `real_rm=/bin/rm
[ -x "$real_rm" ] || real_rm=/usr/bin/rm
fp=$(cat "$MODAVD_IX_ROOT/rm.partial" 2>/dev/null)
if [ -n "$fp" ]; then
  for a in "$@"; do
    case "$a" in *"$fp"*)
      # Simulate partial deletion: remove the stock APK and oat/ inside the directory, leave the directory behind, then fail.
      if [ -d "$a" ]; then
        "$real_rm" -rf "$a"/*.apk "$a"/oat "$a"/a_dir 2>/dev/null
      fi
      exit 1
    ;; esac
  done
fi
if [ -f "$MODAVD_IX_ROOT/rm.fail" ]; then
  while IFS= read -r pat || [ -n "$pat" ]; do
    [ -n "$pat" ] || continue
    for a in "$@"; do
      case "$a" in *"$pat"*) exit 1 ;; esac
    done
  done < "$MODAVD_IX_ROOT/rm.fail"
fi
exec "$real_rm" "$@"`)
	for _, name := range []string{"remount", "chown", "sync"} {
		stub(name, "exit 0")
	}
	g.env = append(os.Environ(), "MODAVD_IX_ROOT="+g.root, "MODAVD_PS_STUBS="+filepath.ToSlash(bin))
	return g
}

func (g *ixGuest) write(path, content string) string {
	g.t.Helper()
	p := filepath.FromSlash(path)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		g.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		g.t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(content))
	return hex.EncodeToString(sum[:])
}

func (g *ixGuest) stage(apk, xml string) (string, string) {
	apkSum := g.write(g.dir+"/InstallerXRevived.apk", apk)
	xmlSum := g.write(g.dir+"/privapp-permissions.xml", xml)
	g.write(g.dir+"/want.txt", apkSum+" "+xmlSum+" op\n")
	return apkSum, xmlSum
}

func (g *ixGuest) run(action string, extra ...string) (string, int) {
	g.t.Helper()
	scriptPath, err := LocalFile(filepath.FromSlash(g.dir+"/script"), InstallerX)
	if err != nil {
		g.t.Fatal(err)
	}
	args := []string{"-c", stubbedSh, "sh", filepath.ToSlash(scriptPath), action, g.dir, ixTestBootID}
	if action == "install" {
		args = append(args, "op")
	}
	cmd := exec.Command(g.sh, append(args, extra...)...)
	cmd.Env = g.env
	out, err := cmd.CombinedOutput()
	code := 0
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			code = ee.ExitCode()
		} else {
			g.t.Fatal(err)
		}
	}
	return string(out), code
}

func TestInstallerXScriptInstallAndIdempotent(t *testing.T) {
	g := newIXGuest(t)
	g.stage("apk-v1", "<permissions/>")

	out, code := g.run("status")
	if code != 0 || !strings.Contains(out, "RESULT absent") {
		t.Fatalf("status before install: code=%d out=%q", code, out)
	}

	out, code = g.run("install")
	if code != 0 || !strings.Contains(out, "RESULT installed") {
		t.Fatalf("install: code=%d out=%q", code, out)
	}
	if _, err := os.Stat(filepath.FromSlash(g.root + "/system/priv-app/GooglePackageInstaller")); !os.IsNotExist(err) {
		t.Fatalf("stock GooglePackageInstaller should be removed, err=%v", err)
	}
	if _, err := os.Stat(filepath.FromSlash(g.root + "/system/priv-app/InstallerXRevived/InstallerXRevived.apk")); err != nil {
		t.Fatalf("installed apk missing: %v", err)
	}
	if _, err := os.Stat(filepath.FromSlash(g.root + "/system/etc/permissions/privapp-permissions-com.rosan.installer.x.revived.xml")); err != nil {
		t.Fatalf("installed xml missing: %v", err)
	}

	out, code = g.run("status")
	if code != 0 || !strings.Contains(out, "RESULT installed") {
		t.Fatalf("status after install: code=%d out=%q", code, out)
	}
	out, code = g.run("install")
	if code != 0 || !strings.Contains(out, "RESULT unchanged") {
		t.Fatalf("second install should be unchanged: code=%d out=%q", code, out)
	}

	// Update APK: status becomes outdated, install replaces cleanly.
	g.stage("apk-v2", "<permissions/>")
	out, code = g.run("status")
	if code != 0 || !strings.Contains(out, "RESULT outdated") {
		t.Fatalf("status after update: code=%d out=%q", code, out)
	}
	out, code = g.run("install")
	if code != 0 || !strings.Contains(out, "RESULT installed") {
		t.Fatalf("upgrade install: code=%d out=%q", code, out)
	}
	got, err := os.ReadFile(filepath.FromSlash(g.root + "/system/priv-app/InstallerXRevived/InstallerXRevived.apk"))
	if err != nil || string(got) != "apk-v2" {
		t.Fatalf("upgraded apk content=%q err=%v", string(got), err)
	}

	// Postboot applies Settings Disable-button overlay and grants notification permission once without hiding launcher icon.
	out, code = g.run("postboot")
	if code != 0 || !strings.Contains(out, "RESULT ok") {
		t.Fatalf("postboot: code=%d out=%q", code, out)
	}
	pmLog, err := os.ReadFile(filepath.FromSlash(g.root + "/pm.log"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(pmLog), "grant com.rosan.installer.x.revived android.permission.POST_NOTIFICATIONS") != 1 {
		t.Fatalf("pm.log should have 1 notification grant: %s", pmLog)
	}
	if strings.Contains(string(pmLog), "LauncherAlias") {
		t.Fatalf("postboot should not disable LauncherAlias: %s", pmLog)
	}
	cmdLog, err := os.ReadFile(filepath.FromSlash(g.root + "/cmd.log"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(cmdLog), "overlay fabricate --target com.android.settings --name ModAVDInstallerX com.android.settings:string/config_package_installer_package_name string com.rosan.installer.x.revived") ||
		!strings.Contains(string(cmdLog), "overlay enable com.android.shell:ModAVDInstallerX") {
		t.Fatalf("cmd.log missing Settings overlay protection: %s", cmdLog)
	}
	if _, err := os.Stat(filepath.FromSlash(g.root + "/data/local/tmp/modavd-installerx.notified")); err != nil {
		t.Fatalf("postboot marker missing: %v", err)
	}

	// Simulate reboot clearing shell-fabricated overlay: second postboot re-applies overlay, skips pm grant.
	_ = os.Remove(filepath.FromSlash(g.root + "/overlay.val"))
	out, code = g.run("postboot")
	if code != 0 || !strings.Contains(out, "RESULT marked") {
		t.Fatalf("second postboot should be marked: code=%d out=%q", code, out)
	}
	pmLog, err = os.ReadFile(filepath.FromSlash(g.root + "/pm.log"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(pmLog), "grant com.rosan.installer.x.revived android.permission.POST_NOTIFICATIONS") != 1 {
		t.Fatalf("second postboot must not re-grant: %s", pmLog)
	}
	cmdLog, err = os.ReadFile(filepath.FromSlash(g.root + "/cmd.log"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(cmdLog), "overlay enable com.android.shell:ModAVDInstallerX") != 2 {
		t.Fatalf("second postboot should re-apply Settings overlay after reboot: %s", cmdLog)
	}
}

func TestInstallerXScriptPostBootIgnoresUserInstalledCopy(t *testing.T) {
	g := newIXGuest(t)
	g.write(g.root+"/pm.path", "package:/data/app/~~abc/com.rosan.installer.x.revived/base.apk\n")

	out, code := g.run("postboot")
	if code != 0 || !strings.Contains(out, "RESULT absent") {
		t.Fatalf("user-installed copy must be ignored: code=%d out=%q", code, out)
	}
	pmLog, _ := os.ReadFile(filepath.FromSlash(g.root + "/pm.log"))
	if strings.Contains(string(pmLog), "grant ") {
		t.Fatalf("must not grant permission to user-installed /data/app copy: %s", pmLog)
	}
	cmdLog, _ := os.ReadFile(filepath.FromSlash(g.root + "/cmd.log"))
	if strings.Contains(string(cmdLog), "overlay fabricate") {
		t.Fatalf("must not fabricate overlay for user-installed /data/app copy: %s", cmdLog)
	}
	if _, err := os.Stat(filepath.FromSlash(g.root + "/data/local/tmp/modavd-installerx.notified")); !os.IsNotExist(err) {
		t.Fatalf("marker should not be created for user-installed copy, err=%v", err)
	}
}

func TestInstallerXScriptProtectsUpdatedSystemInstaller(t *testing.T) {
	g := newIXGuest(t)
	g.write(g.root+"/system/priv-app/InstallerXRevived/InstallerXRevived.apk", "system")
	g.write(g.root+"/pm.path", "package:/data/app/com.rosan.installer.x.revived/base.apk\n")
	out, code := g.run("postboot")
	if code != 0 || !strings.Contains(out, "RESULT ok") || strings.Contains(out, "PROTECTION failed") {
		t.Fatalf("protect updated system app: code=%d out=%q", code, out)
	}
	if got, err := os.ReadFile(filepath.FromSlash(g.root + "/overlay.val")); err != nil || strings.TrimSpace(string(got)) != "com.rosan.installer.x.revived" {
		t.Fatalf("Settings overlay=%q err=%v", got, err)
	}
	g.write(g.root+"/overlay.val", "com.android.packageinstaller\n")
	g.write(g.root+"/overlay.fail", "1")
	out, code = g.run("postboot")
	if code != 0 || !strings.Contains(out, "RESULT marked") || !strings.Contains(out, "PROTECTION failed") ||
		!strings.Contains(out, "overlay rejected") {
		t.Fatalf("report protection failure: code=%d out=%q", code, out)
	}
}

func TestInstallerXScriptRollsBackWhenStockRemovalFails(t *testing.T) {
	g := newIXGuest(t)
	g.stage("apk-v1", "<permissions/>")
	g.write(g.root+"/rm.fail", "GooglePackageInstaller")

	out, code := g.run("install")
	if code == 0 || !strings.Contains(out, "RESULT failed") {
		t.Fatalf("expected failure when removing stock installer fails: code=%d out=%q", code, out)
	}
	assertSingleSystemInstaller(t, g.root, "GooglePackageInstaller/GooglePackageInstaller.apk", "stock")
	if _, err := os.Stat(filepath.FromSlash(g.root + "/system/priv-app/InstallerXRevived")); !os.IsNotExist(err) {
		t.Fatalf("InstallerXRevived must be rolled back when stock removal fails, err=%v", err)
	}
	if _, err := os.Stat(filepath.FromSlash(g.root + "/system/etc/permissions/privapp-permissions-com.rosan.installer.x.revived.xml")); !os.IsNotExist(err) {
		t.Fatalf("privapp xml must be rolled back when stock removal fails, err=%v", err)
	}
}

func TestInstallerXScriptRestoresStockOnPartialStockDelete(t *testing.T) {
	g := newIXGuest(t)
	g.stage("apk-v1", "<permissions/>")
	g.write(g.root+"/rm.partial", "GooglePackageInstaller")

	out, code := g.run("install")
	if code == 0 || !strings.Contains(out, "RESULT failed") {
		t.Fatalf("expected failure on partial stock delete: code=%d out=%q", code, out)
	}
	assertSingleSystemInstaller(t, g.root, "GooglePackageInstaller/GooglePackageInstaller.apk", "stock")
	if _, err := os.Stat(filepath.FromSlash(g.root + "/system/priv-app/InstallerXRevived")); !os.IsNotExist(err) {
		t.Fatalf("InstallerXRevived must be rolled back after stock is restored, err=%v", err)
	}
	if _, err := os.Stat(filepath.FromSlash(g.root + "/system/etc/permissions/privapp-permissions-com.rosan.installer.x.revived.xml")); !os.IsNotExist(err) {
		t.Fatalf("privapp xml must be rolled back after stock is restored, err=%v", err)
	}
	if _, err := os.Stat(filepath.FromSlash(g.root + "/data/local/tmp/modavd-installerx-backup")); !os.IsNotExist(err) {
		t.Fatalf("stock backup should be cleaned up, err=%v", err)
	}
	gotOdex, err := os.ReadFile(filepath.FromSlash(g.root + "/system/priv-app/GooglePackageInstaller/oat/x86_64/GooglePackageInstaller.odex"))
	if err != nil || string(gotOdex) != "stock-odex" {
		t.Fatalf("restored oat odex content=%q err=%v", string(gotOdex), err)
	}
}

func TestInstallerXScriptRollbackSkipsIntactStockWhenRestoreFails(t *testing.T) {
	// Stock was never deleted (rm failed immediately), and upper-layer writes during rollback fail (cp/chcon fail):
	// restore_dir must skip already-intact files, verify_stock_backup passes, InstallerX is removed -> 1 installer left.
	g := newIXGuest(t)
	g.stage("apk-v1", "<permissions/>")
	g.write(g.root+"/rm.fail", "GooglePackageInstaller\n")
	g.write(g.root+"/cp.fail", ".restore\n")
	g.write(g.root+"/chcon.fail", "GooglePackageInstaller")

	out, code := g.run("install")
	if code == 0 || !strings.Contains(out, "RESULT failed") {
		t.Fatalf("expected RESULT failed: code=%d out=%q", code, out)
	}
	assertSingleSystemInstaller(t, g.root, "GooglePackageInstaller/GooglePackageInstaller.apk", "stock")
	if _, err := os.Stat(filepath.FromSlash(g.root + "/system/priv-app/InstallerXRevived")); !os.IsNotExist(err) {
		t.Fatalf("InstallerXRevived must be removed when stock is intact, err=%v", err)
	}
}

func TestInstallerXScriptRollbackKeepsOneWhenOatRestoreFails(t *testing.T) {
	// Partial delete removes both stock APK and oat/; restoring oat/ fails while APK succeeds -> InstallerX must still
	// be removed because stock APK is intact, leaving exactly 1 installer instead of 2.
	g := newIXGuest(t)
	g.stage("apk-v1", "<permissions/>")
	g.write(g.root+"/rm.partial", "GooglePackageInstaller")
	g.write(g.root+"/cp.fail", "/oat/\n")

	out, code := g.run("install")
	if code == 0 || !strings.Contains(out, "RESULT failed") {
		t.Fatalf("expected RESULT failed when oat restore fails: code=%d out=%q", code, out)
	}
	assertSingleSystemInstaller(t, g.root, "GooglePackageInstaller/GooglePackageInstaller.apk", "stock")
	if _, err := os.Stat(filepath.FromSlash(g.root + "/system/priv-app/InstallerXRevived")); !os.IsNotExist(err) {
		t.Fatalf("InstallerXRevived must be removed once stock APK is verified, err=%v", err)
	}
}

func TestInstallerXScriptReportsUnsafeWhenBothInstallersRemain(t *testing.T) {
	// Both stock removal and rollback removal of InstallerX fail -> 2 installer APKs remain -> must emit RESULT unsafe.
	g := newIXGuest(t)
	g.stage("apk-v1", "<permissions/>")
	g.write(g.root+"/rm.fail", "GooglePackageInstaller\nInstallerXRevived\n")

	out, code := g.run("install")
	if code == 0 || !strings.Contains(out, "RESULT unsafe") || !strings.Contains(out, "GooglePackageInstaller InstallerXRevived") {
		t.Fatalf("expected RESULT unsafe when 2 installers remain: code=%d out=%q", code, out)
	}
	g.assertFile("/data/local/tmp/modavd-installerx-backup/previous", "GooglePackageInstaller\n")
	if out, code := g.run("check"); code == 0 || !strings.Contains(out, "RESULT unsafe") {
		t.Fatalf("check before recovery: code=%d out=%q", code, out)
	}
	if out, code := g.run("install"); code == 0 || !strings.Contains(out, "earlier installer transaction") {
		t.Fatalf("pending transaction must not overwrite its backup: code=%d out=%q", code, out)
	}
	if err := os.Remove(filepath.FromSlash(g.root + "/rm.fail")); err != nil {
		t.Fatal(err)
	}
	if out, code := g.run("recover"); code != 0 || !strings.Contains(out, "RESULT safe") {
		t.Fatalf("recover: code=%d out=%q", code, out)
	}
	assertSingleSystemInstaller(t, g.root, "GooglePackageInstaller/GooglePackageInstaller.apk", "stock")
	if _, err := os.Stat(filepath.FromSlash(g.dir + "/want.txt")); !os.IsNotExist(err) {
		t.Fatalf("the interrupted install was still armed: %v", err)
	}
}

func TestInstallerXScriptRestoreDirSubshellScoping(t *testing.T) {
	// Two subdirectories and a split APK must all survive rollback; the split still counts as one installer.
	g := newIXGuest(t)
	g.write(g.root+"/system/priv-app/GooglePackageInstaller/a_dir/sub.odex", "sub-data")
	g.write(g.root+"/system/priv-app/GooglePackageInstaller/z_after.apk", "extra-apk")
	g.stage("apk-v1", "<permissions/>")
	g.write(g.root+"/rm.partial", "GooglePackageInstaller")

	out, code := g.run("install")
	if code == 0 || !strings.Contains(out, "RESULT failed") || strings.Contains(out, "RESULT unsafe") {
		t.Fatalf("expected failure: code=%d out=%q", code, out)
	}
	for rel, want := range map[string]string{
		"/system/priv-app/GooglePackageInstaller/GooglePackageInstaller.apk":             "stock",
		"/system/priv-app/GooglePackageInstaller/a_dir/sub.odex":                         "sub-data",
		"/system/priv-app/GooglePackageInstaller/oat/x86_64/GooglePackageInstaller.odex": "stock-odex",
		"/system/priv-app/GooglePackageInstaller/z_after.apk":                            "extra-apk",
	} {
		got, err := os.ReadFile(filepath.FromSlash(g.root + rel))
		if err != nil || string(got) != want {
			t.Fatalf("restored %s = %q err=%v, want %q", rel, string(got), err, want)
		}
	}
}

func (g *ixGuest) assertFile(rel, want string) {
	g.t.Helper()
	got, err := os.ReadFile(filepath.FromSlash(g.root + rel))
	if err != nil || string(got) != want {
		g.t.Fatalf("%s=%q err=%v, want %q", rel, got, err, want)
	}
}

func TestInstallerXScriptRestoresPreviousAPKAndXMLOnUpgrade(t *testing.T) {
	g := newIXGuest(t)
	g.stage("old-apk", "old-xml")
	if out, code := g.run("install"); code != 0 || !strings.Contains(out, "RESULT installed") {
		t.Fatalf("first install: code=%d out=%q", code, out)
	}
	g.stage("new-apk", "new-xml")
	g.write(g.root+"/rm.fail", "GooglePackageInstaller\n")
	if out, code := g.run("install"); code == 0 || !strings.Contains(out, "RESULT failed") {
		t.Fatalf("failed upgrade: code=%d out=%q", code, out)
	}
	assertSingleSystemInstaller(t, g.root, "InstallerXRevived/InstallerXRevived.apk", "old-apk")
	g.assertFile("/system/etc/permissions/privapp-permissions-com.rosan.installer.x.revived.xml", "old-xml")
}

func TestInstallerXScriptCheckFencesInterruptedInstall(t *testing.T) {
	g := newIXGuest(t)
	apk, xml := g.stage("new-apk", "new-xml")
	if out, code := g.run("check"); code != 0 || !strings.Contains(out, "RESULT safe") {
		t.Fatalf("check: code=%d out=%q", code, out)
	}
	g.write(g.dir+"/want.txt", apk+" "+xml+" later-op\n")
	if out, code := g.run("install"); code == 0 || !strings.Contains(out, "RESULT bad-file") {
		t.Fatalf("delayed install used a newer request: code=%d out=%q", code, out)
	}
	assertSingleSystemInstaller(t, g.root, "GooglePackageInstaller/GooglePackageInstaller.apk", "stock")
}

func TestInstallerXScriptCheckRecognizesCommittedAPKAndXML(t *testing.T) {
	g := newIXGuest(t)
	apk, xml := g.stage("new-apk", "new-xml")
	if out, code := g.run("check", apk, xml); code != 0 || !strings.Contains(out, "RESULT safe") {
		t.Fatalf("check without deployment: code=%d out=%q", code, out)
	}
	g.stage("new-apk", "new-xml")
	if out, code := g.run("install"); code != 0 || !strings.Contains(out, "RESULT installed") {
		t.Fatalf("deploy: code=%d out=%q", code, out)
	}
	if out, code := g.run("check", apk, xml); code != 0 || !strings.Contains(out, "RESULT installed") {
		t.Fatalf("check after deployment: code=%d out=%q", code, out)
	}
	g.write(g.root+"/proc/sys/kernel/random/boot_id", "new-boot\n")
	for _, action := range []string{"check", "recover", "install"} {
		if out, code := g.run(action); code == 0 || !strings.Contains(out, "RESULT unsafe") {
			t.Fatalf("%s ignored a changed boot: code=%d out=%q", action, code, out)
		}
	}
}

func TestInstallerXScriptArchivesBackupOnlyOnStock(t *testing.T) {
	g := newIXGuest(t)
	backup := "/data/local/tmp/modavd-installerx-backup/previous"
	g.write(g.root+backup, "GooglePackageInstaller\n")
	g.write(g.root+"/proc/sys/kernel/random/boot_id", "new-boot\n")
	if out, code := g.run("recover-stock"); code == 0 || !strings.Contains(out, "RESULT unsafe") {
		t.Fatalf("restore on another boot: code=%d out=%q", code, out)
	}
	g.assertFile(backup, "GooglePackageInstaller\n")
	g.write(g.root+"/proc/sys/kernel/random/boot_id", ixTestBootID+"\n")
	g.write(g.root+"/overlay.val", "com.rosan.installer.x.revived\n")
	if out, code := g.run("recover-stock"); code != 0 || !strings.Contains(out, "RESULT safe") ||
		strings.Contains(out, "PROTECTION cleanup-unverified") {
		t.Fatalf("recover on stock: code=%d out=%q", code, out)
	}
	if _, err := os.Stat(filepath.FromSlash(g.root + "/overlay.val")); !os.IsNotExist(err) {
		t.Fatalf("protection overlay remains: %v", err)
	}
	tmp := filepath.FromSlash(g.root + "/data/local/tmp")
	entries, err := os.ReadDir(tmp)
	if err != nil {
		t.Fatal(err)
	}
	var archived string
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), "modavd-installerx-archive.") {
			archived = filepath.Join(tmp, entry.Name(), "backup", "previous")
		}
	}
	if archived == "" {
		t.Fatalf("journal archive missing in %v", entries)
	}
	if got, err := os.ReadFile(archived); err != nil || string(got) != "GooglePackageInstaller\n" {
		t.Fatalf("archived journal: %q %v", got, err)
	}
	g.write(g.root+"/system/priv-app/InstallerXRevived/InstallerXRevived.apk", "system")
	g.write(g.root+backup, "GooglePackageInstaller\n")
	if out, code := g.run("recover-stock"); code == 0 || !strings.Contains(out, "RESULT unsafe") {
		t.Fatalf("refuse to discard journal on non-stock layout: code=%d out=%q", code, out)
	}
	g.assertFile(backup, "GooglePackageInstaller\n")
}

func assertSingleSystemInstaller(t *testing.T, rootSlash, wantRel, wantContent string) {
	t.Helper()
	privApp := filepath.FromSlash(rootSlash + "/system/priv-app")
	var apks []string
	err := filepath.WalkDir(privApp, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() && strings.HasSuffix(d.Name(), ".apk") {
			rel, rerr := filepath.Rel(privApp, path)
			if rerr != nil {
				return rerr
			}
			apks = append(apks, filepath.ToSlash(rel))
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk priv-app: %v", err)
	}
	if len(apks) != 1 || apks[0] != wantRel {
		t.Fatalf("expected exactly one usable system installer APK [%s], got %v", wantRel, apks)
	}
	got, err := os.ReadFile(filepath.Join(privApp, filepath.FromSlash(wantRel)))
	if err != nil || string(got) != wantContent {
		t.Fatalf("restored installer %s content=%q err=%v, want %q", wantRel, string(got), err, wantContent)
	}
}

func TestInstallerXScriptKeepsStockOnFailure(t *testing.T) {
	g := newIXGuest(t)
	g.stage("apk-v1", "<permissions/>")
	g.write(g.root+"/chcon.fail", "privapp-permissions")

	out, code := g.run("install")
	if code == 0 || !strings.Contains(out, "RESULT failed") {
		t.Fatalf("expected failure when chcon fails: code=%d out=%q", code, out)
	}
	if _, err := os.Stat(filepath.FromSlash(g.root + "/system/priv-app/GooglePackageInstaller/GooglePackageInstaller.apk")); err != nil {
		t.Fatalf("stock installer must remain intact on failure: %v", err)
	}
}

func TestInstallerXScriptRejectsBadStagedFile(t *testing.T) {
	g := newIXGuest(t)
	g.stage("apk-v1", "<permissions/>")
	g.write(g.dir+"/InstallerXRevived.apk", "tampered")

	out, code := g.run("install")
	if code == 0 || !strings.Contains(out, "RESULT bad-file") {
		t.Fatalf("expected bad-file: code=%d out=%q", code, out)
	}
}
