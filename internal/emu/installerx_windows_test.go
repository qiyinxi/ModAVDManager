//go:build windows

package emu

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"modavd/internal/errs"
	"modavd/internal/guest"
	"modavd/internal/host"
	"modavd/internal/testutil"
)

func TestSetupGuestInstallerRunsThroughSu(t *testing.T) {
	m, i := opsTestInstance(t)
	copyTestExe(t, m.Root.AdbExe())
	startFake(t, m.Root.AdbExe(), "server", m.Root.AdbServerPort())
	logPath := filepath.Join(testutil.TempDir(t), "adb.log")
	t.Setenv(fakeAdbEnv, "client")
	t.Setenv(fakeAdbLogEnv, logPath)

	ctx := context.Background()

	// Without bridge marker, setupGuestInstaller is a no-op and does not invoke adb.
	_ = os.Remove(bridgeMarker(m.Root, i))
	m.setupGuestInstaller(ctx, i)
	if _, err := os.Stat(logPath); !os.IsNotExist(err) {
		t.Fatalf("non-bridged instance should not run postboot adb commands, err=%v", err)
	}

	// With bridge marker, setupGuestInstaller pushes installerx.sh and executes `sh <remote> postboot` through m.su.
	if err := writeBridgeMarker(m.Root, i); err != nil {
		t.Fatal(err)
	}
	m.setupGuestInstaller(ctx, i)
	raw, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("expected adb invocations after bridge marker: %v", err)
	}
	got := string(raw)
	wantRemote := guest.Remote(guest.InstallerX)
	if !strings.Contains(got, `"push"`) || !strings.Contains(got, wantRemote) {
		t.Fatalf("adb log missing guest script push (%s):\n%s", wantRemote, got)
	}
	wantSu := "su 0 sh -c 'sh " + wantRemote + " postboot'"
	if !strings.Contains(got, wantSu) {
		t.Fatalf("adb log missing m.su postboot execution (%s):\n%s", wantSu, got)
	}
}

func TestInstallerXStockInstallerCreationKeepsTheBridge(t *testing.T) {
	m, existing := opsTestInstance(t)
	i := existing + 1
	if i == 5 {
		i++
	}
	ctx := context.Background()
	if _, err := m.Create(ctx, CreateRequest{Index: &i, StockInstaller: true, filesOnly: true}); err != nil {
		t.Fatal(err)
	}
	if !m.keepsStockInstaller(i) || !regularFile(bridgeMarker(m.Root, i)) {
		t.Fatal("the stock installer option must persist independently of the execution bridge")
	}
	if m.installerXOutdated(ctx, i) {
		t.Fatal("a stock instance must not request an InstallerX update")
	}
	if changed, err := m.installGuestInstaller(ctx, i); changed || err != nil {
		t.Fatalf("a stock instance must not attempt InstallerX installation: changed=%v, err=%v", changed, err)
	}
	if _, err := m.recoverGuestInstaller(ctx, i, &BridgeResult{Action: keepStockInstallerAction}, true); errs.CodeOf(err) != errs.NotReady {
		t.Fatalf("using the stock installer is an offline operation: %v", err)
	}
}

func TestUpdateBridgeWithInstallerX(t *testing.T) {
	m, i := opsTestInstance(t)
	copyTestExe(t, m.Root.AdbExe())
	startFake(t, m.Root.AdbExe(), "server", m.Root.AdbServerPort())
	t.Setenv(fakeAdbEnv, "client")
	t.Setenv(fakeAdbLogEnv, filepath.Join(testutil.TempDir(t), "adb.log"))
	t.Setenv(fakeAdbForegroundEnv, "top: topResumedActivity=null\nhome: de.jrpie.android.launcher/de.jrpie.android.launcher.ui.HomeActivity")
	if err := writeBridgeMarker(m.Root, i); err != nil {
		t.Fatal(err)
	}

	origStart, origGuest, origScript, origBridgeOutdated := bridgeStart, bridgeGuest, bridgeScript, bridgeOutdatedHook
	origOutdated, origInstall := installerXOutdatedHook, installerXInstallHook
	t.Cleanup(func() {
		bridgeStart, bridgeGuest, bridgeScript, bridgeOutdatedHook = origStart, origGuest, origScript, origBridgeOutdated
		installerXOutdatedHook, installerXInstallHook = origOutdated, origInstall
	})

	ctx := context.Background()
	bridgeGuest = func(*Manager, context.Context, int) string { return bridgeProp }

	// 1) Only InstallerX is outdated (bridge up to date): installs InstallerX and reboots once.
	restarts, bridgeRuns, ixInstalls := 0, 0, 0
	bridgeOutdatedHook = func(*Manager, context.Context, int) bool { return false }
	bridgeStart = func(_ *Manager, _ context.Context, _ int, _ StartOptions) (*StartResult, error) {
		restarts++
		return &StartResult{Launched: true}, nil
	}
	bridgeScript = func(*Manager, context.Context, int, string, bool) (bridgeRun, error) {
		bridgeRuns++
		return bridgeRun{Code: 0, Last: "updated"}, nil
	}
	installerXOutdatedHook = func(*Manager, context.Context, int) bool { return true }
	installerXInstallHook = func(*Manager, context.Context, int) (bool, error) {
		ixInstalls++
		return true, nil
	}
	res, err := m.updateBridgeLocked(ctx, i, StartOptions{}, &StartResult{Launched: true})
	if err != nil {
		t.Fatalf("installer-only update: %v", err)
	}
	if bridgeRuns != 0 || ixInstalls != 1 || restarts != 1 {
		t.Fatalf("installer-only update: bridgeRuns=%d ixInstalls=%d restarts=%d, want 0/1/1", bridgeRuns, ixInstalls, restarts)
	}
	if len(res.Warnings) != 0 {
		t.Fatalf("clean installer-only update should have no warnings, got: %v", res.Warnings)
	}

	// 2) InstallerX install failure warns without rebooting or failing Start.
	restarts, bridgeRuns, ixInstalls = 0, 0, 0
	installerXInstallHook = func(*Manager, context.Context, int) (bool, error) {
		ixInstalls++
		return false, errors.New("boom")
	}
	res, err = m.updateBridgeLocked(ctx, i, StartOptions{}, &StartResult{Launched: true})
	if err != nil {
		t.Fatalf("installer failure should not fail start: %v", err)
	}
	if bridgeRuns != 0 || ixInstalls != 1 || restarts != 0 {
		t.Fatalf("installer failure: bridgeRuns=%d ixInstalls=%d restarts=%d, want 0/1/0", bridgeRuns, ixInstalls, restarts)
	}
	if !strings.Contains(strings.Join(res.Warnings, "\n"), "没装上应用安装器 InstallerX-Revived") {
		t.Fatalf("expected failure warning, got: %v", res.Warnings)
	}

	// 3) Both bridge and InstallerX outdated: runs both and performs a single combined cold reboot.
	restarts, bridgeRuns, ixInstalls = 0, 0, 0
	bridgeOutdatedHook = func(*Manager, context.Context, int) bool { return restarts == 0 }
	installerXInstallHook = func(*Manager, context.Context, int) (bool, error) {
		ixInstalls++
		return true, nil
	}
	if _, err := m.updateBridgeLocked(ctx, i, StartOptions{}, &StartResult{Launched: true}); err != nil {
		t.Fatalf("combined update: %v", err)
	}
	if bridgeRuns != 1 || ixInstalls != 1 || restarts != 1 {
		t.Fatalf("combined update: bridgeRuns=%d ixInstalls=%d restarts=%d, want 1/1/1", bridgeRuns, ixInstalls, restarts)
	}
}

func TestInstallAndUpdateBridgeSkipRestartOnInstallerXUnsafe(t *testing.T) {
	m, i := opsTestInstance(t)
	copyTestExe(t, m.Root.AdbExe())
	startFake(t, m.Root.AdbExe(), "server", m.Root.AdbServerPort())
	t.Setenv(fakeAdbEnv, "client")
	t.Setenv(fakeAdbLogEnv, filepath.Join(testutil.TempDir(t), "adb.log"))
	t.Setenv(fakeAdbForegroundEnv, "top: topResumedActivity=null\nhome: de.jrpie.android.launcher/de.jrpie.android.launcher.ui.HomeActivity")
	if err := writeBridgeMarker(m.Root, i); err != nil {
		t.Fatal(err)
	}

	origStart, origGuest, origScript, origBridgeOutdated := bridgeStart, bridgeGuest, bridgeScript, bridgeOutdatedHook
	origOutdated, origInstall := installerXOutdatedHook, installerXInstallHook
	t.Cleanup(func() {
		bridgeStart, bridgeGuest, bridgeScript, bridgeOutdatedHook = origStart, origGuest, origScript, origBridgeOutdated
		installerXOutdatedHook, installerXInstallHook = origOutdated, origInstall
	})

	ctx := context.Background()
	restarts := 0
	bridgeStart = func(_ *Manager, _ context.Context, _ int, _ StartOptions) (*StartResult, error) {
		restarts++
		return &StartResult{Launched: true}, nil
	}
	bridgeScript = func(*Manager, context.Context, int, string, bool) (bridgeRun, error) {
		return bridgeRun{Code: 0, Last: "installed"}, nil
	}
	installerXInstallHook = func(*Manager, context.Context, int) (bool, error) {
		return false, errors.Join(errInstallerXUnsafe, errors.New("unsafe installer apk count after rollback: 2"))
	}

	// A windowed start enters the headless preparation path; neither it nor a headless start may reboot.
	bridgeGuest = func(*Manager, context.Context, int) string { return "libndk_translation.so" }
	for _, window := range []bool{false, true} {
		_, err := m.afterStartBridge(ctx, i, StartOptions{Window: window}, true, &StartResult{Launched: true})
		if errs.DetailsOf(err)[errs.Reason] != installerXUnsafeReason || !strings.Contains(err.Error(), "recover-installer") {
			t.Fatalf("start (window=%t) recovery error: %v", window, err)
		}
		if restarts != 0 {
			t.Fatalf("start (window=%t) rebooted the unsafe instance", window)
		}
	}

	// An upgrade must not reboot even when both the bridge and installer changed.
	bridgeGuest = func(*Manager, context.Context, int) string { return bridgeProp }
	bridgeOutdatedHook = func(*Manager, context.Context, int) bool { return true }
	installerXOutdatedHook = func(*Manager, context.Context, int) bool { return true }
	if _, err := m.updateBridgeLocked(ctx, i, StartOptions{}, &StartResult{Launched: true}); errs.DetailsOf(err)[errs.Reason] != installerXUnsafeReason {
		t.Fatalf("upgrade recovery error: %v", err)
	}
	if restarts != 0 {
		t.Fatal("upgrade rebooted the unsafe instance")
	}
}

func TestInstallerXPendingPreventsStartAndBridgeRestart(t *testing.T) {
	m, i := opsTestInstance(t)
	ctx := context.Background()
	if err := m.beginInstallerX(i, ""); err != nil {
		t.Fatal(err)
	}
	for name, call := range map[string]func() error{
		"start": func() error {
			_, err := m.Start(ctx, i, StartOptions{Window: true, NoBridge: true})
			return err
		},
		"restart": func() error {
			_, err := m.bridgeRestart(ctx, i, StartOptions{})
			return err
		},
		"bridge install": func() error {
			_, err := m.Bridge(ctx, i, "install")
			return err
		},
	} {
		if err := call(); errs.DetailsOf(err)[errs.Reason] != installerXUnsafeReason {
			t.Errorf("%s recovery error: %v", name, err)
		}
	}
	if err := writeBridgeMarker(m.Root, i); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Bridge(ctx, i, "recover-installer"); errs.DetailsOf(err)[errs.Reason] != installerXUnsafeReason {
		t.Fatalf("offline recovery without archive: %v", err)
	}
}

func TestInstallerXOnlineRecoveryRefusesDifferentBoot(t *testing.T) {
	m, i := opsTestInstance(t)
	if err := writeBridgeMarker(m.Root, i); err != nil {
		t.Fatal(err)
	}
	if err := m.beginInstallerX(i, "e12bdc26-6dd3-4cb5-a597-0e40adce7814"); err != nil {
		t.Fatal(err)
	}
	saved := guestBootRead
	t.Cleanup(func() { guestBootRead = saved })
	for bootID, message := range map[string]string{
		"148cae1f-a856-4ddc-b5ff-f5bb5f456276": "与部署时的开机不同",
		"":                                     "读不到客体开机编号",
	} {
		guestBootRead = func(int, bool) (bool, string, bool) { return bootID != "", bootID, false }
		_, err := m.recoverGuestInstaller(context.Background(), i, &BridgeResult{Index: i}, true)
		if !installerXNeedsRecovery(err) || !strings.Contains(err.Error(), message) ||
			!strings.Contains(err.Error(), fmt.Sprintf("modavd stop %d", i)) || !strings.Contains(err.Error(), "recover-installer") {
			t.Fatalf("online recovery with boot ID %q: %v", bootID, err)
		}
		if regularFile(bridgeMarker(m.Root, i)) || !m.installerXPending(i) {
			t.Fatal("unsafe writable-system marker was restored without the original boot")
		}
	}
}

func TestInstallerXOfflineRecoveryArchivesOnlyPendingOfflineOverlays(t *testing.T) {
	m, i := opsTestInstance(t)
	dir := filepath.Dir(m.installerXPendingPath(i))
	overlays := []string{bridgeMarkerName, "system.img.qcow2", "vendor.img.qcow2"}
	for _, name := range append(overlays, "userdata-qemu.img") {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(name), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	check := func(dir, name string) {
		t.Helper()
		if got, err := os.ReadFile(filepath.Join(dir, name)); err != nil || string(got) != name {
			t.Fatalf("%s in %s: got %q, %v", name, dir, got, err)
		}
	}
	ctx := context.Background()
	savedFind, savedStart := bridgeFindQemu, bridgeStart
	t.Cleanup(func() { bridgeFindQemu, bridgeStart = savedFind, savedStart })
	running := false
	scans := 0
	bridgeFindQemu = func(*Manager, int) (host.Process, bool, error) {
		scans++
		return host.Process{}, running && scans == 2, nil
	}
	starts := 0
	bridgeStart = func(_ *Manager, _ context.Context, _ int, opt StartOptions) (*StartResult, error) {
		starts++
		if !opt.NoBridge || !opt.installerXStockRecovery || !m.installerXStockRecoveryReady(i) || !m.installerXPending(i) {
			t.Fatalf("unsafe stock boot: %+v", opt)
		}
		return nil, errs.New(errs.Timeout, "boot timed out")
	}
	if _, err := m.Bridge(ctx, i, "recover-installer"); !installerXNeedsRecovery(err) || starts != 0 {
		t.Fatalf("non-pending recovery started: starts=%d err=%v", starts, err)
	}
	if err := m.beginInstallerX(i, ""); err != nil {
		t.Fatal(err)
	}
	running, scans = true, 0 // QEMU appears between the bridge's first probe and the check under lifecycle locks.
	_, err := m.Bridge(ctx, i, "recover-installer")
	if !installerXNeedsRecovery(err) || errs.DetailsOf(err)[errs.QemuRunning] != "true" || starts != 0 {
		t.Fatalf("running recovery started: starts=%d err=%v", starts, err)
	}
	for _, name := range overlays {
		check(dir, name)
	}
	running = false
	for _, kind := range []string{bridgeTaskLock, "start"} {
		lock, ok, err := m.tryOperationLock(i, kind)
		if err != nil || !ok {
			t.Fatalf("lock %s: %t, %v", kind, ok, err)
		}
		_, err = m.Bridge(ctx, i, "recover-installer")
		lock.Unlock()
		if errs.CodeOf(err) != errs.Busy || errs.DetailsOf(err)[errs.Lock] != kind || starts != 0 {
			t.Fatalf("archive during %s: starts=%d err=%v", kind, starts, err)
		}
	}
	for _, name := range overlays {
		check(dir, name)
	}
	holdOverlay := func(name string) error {
		t.Helper()
		path, err := syscall.UTF16PtrFromString(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		handle, err := syscall.CreateFile(path, syscall.GENERIC_READ, syscall.FILE_SHARE_READ|syscall.FILE_SHARE_WRITE,
			nil, syscall.OPEN_EXISTING, syscall.FILE_ATTRIBUTE_NORMAL, 0)
		if err != nil {
			t.Fatal(err)
		}
		defer syscall.CloseHandle(handle)
		_, err = m.Bridge(ctx, i, "recover-installer")
		return err
	}
	if err := holdOverlay(bridgeMarkerName); err == nil || errs.DetailsOf(err)[errs.InstallerOverlayBackupDir] != "" || starts != 0 {
		t.Fatalf("first move failure: starts=%d err=%v", starts, err)
	}
	ref := m.installerXBackupRefPath(i)
	id, err := os.ReadFile(ref)
	if err != nil {
		t.Fatal(err)
	}
	wantBackup := filepath.Join(dir, installerXBackupDir, string(id))
	if _, err := os.Lstat(wantBackup); !os.IsNotExist(err) {
		t.Fatalf("empty backup after first move failure: %v", err)
	}
	if err := holdOverlay("vendor.img.qcow2"); errs.DetailsOf(err)[errs.InstallerOverlayBackupDir] != wantBackup || starts != 0 {
		t.Fatalf("partial move failure: starts=%d err=%v", starts, err)
	}
	check(wantBackup, "system.img.qcow2")
	check(dir, "vendor.img.qcow2")
	_, err = m.Bridge(ctx, i, "recover-installer")
	backup := errs.DetailsOf(err)[errs.InstallerOverlayBackupDir]
	if !installerXNeedsRecovery(err) || backup != wantBackup || starts != 1 {
		t.Fatalf("offline recovery: starts=%d backup=%q err=%v", starts, backup, err)
	}
	for _, name := range overlays {
		check(backup, name)
	}
	check(dir, "userdata-qemu.img")
	_, err = m.Bridge(ctx, i, "recover-installer")
	if !installerXNeedsRecovery(err) || starts != 2 || errs.DetailsOf(err)[errs.InstallerOverlayBackupDir] != backup {
		t.Fatalf("retry after archive: starts=%d err=%v", starts, err)
	}
	if _, err := m.Delete(ctx, i); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(backup); !os.IsNotExist(err) {
		t.Fatalf("delete left instance backup behind: %v", err)
	}
}

func TestInstallerXParksWritableMarkerUntilCompletion(t *testing.T) {
	m, i := opsTestInstance(t)
	active := bridgeMarker(m.Root, i)
	const bootID = "e12bdc26-6dd3-4cb5-a597-0e40adce7814"
	for _, online := range []bool{true, false} {
		if err := os.WriteFile(active, []byte("bridge"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := m.beginInstallerX(i, bootID); err != nil {
			t.Fatal(err)
		}
		if regularFile(active) || !regularFile(m.installerXParkedPath(i)) || !m.installerXPending(i) {
			t.Fatal("a direct launch can still see the writable-system marker")
		}
		if got, err := os.ReadFile(m.installerXPendingPath(i)); err != nil || string(got) != bootID {
			t.Fatalf("pending boot=%q err=%v", got, err)
		}
		if err := m.finishInstallerX(i, online); err != nil {
			t.Fatal(err)
		}
		if regularFile(active) != online || m.installerXPending(i) {
			t.Fatalf("unexpected marker layout after completion (online=%t)", online)
		}
	}
}

func TestInstallerXRecoveryParksMarkerAfterInterruptedSetup(t *testing.T) {
	m, i := opsTestInstance(t)
	if err := writeBridgeMarker(m.Root, i); err != nil {
		t.Fatal(err)
	}
	const bootID = "e12bdc26-6dd3-4cb5-a597-0e40adce7814"
	if err := os.WriteFile(m.installerXPendingPath(i), []byte(bootID), 0o600); err != nil {
		t.Fatal(err)
	}
	saved := guestBootRead
	t.Cleanup(func() { guestBootRead = saved })
	guestBootRead = func(int, bool) (bool, string, bool) { return true, bootID, false }
	// This fixture has no adb executable, so guest recovery fails after the host preparation.
	_, err := m.recoverGuestInstaller(context.Background(), i, &BridgeResult{Index: i}, true)
	if !installerXNeedsRecovery(err) || regularFile(bridgeMarker(m.Root, i)) || !regularFile(m.installerXParkedPath(i)) {
		t.Fatalf("recovery after interruption: err=%v, active=%t", err, regularFile(bridgeMarker(m.Root, i)))
	}
}

func TestInstallerXOfflineBootFailurePointsToRecoveryRetry(t *testing.T) {
	m, i := opsTestInstance(t)
	if err := os.Remove(bridgeMarker(m.Root, i)); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	saved := bridgeStart
	t.Cleanup(func() { bridgeStart = saved })
	bridgeStart = func(_ *Manager, _ context.Context, _ int, opt StartOptions) (*StartResult, error) {
		if !opt.NoBridge || !opt.installerXStockRecovery {
			t.Fatalf("unexpected stock recovery options: %+v", opt)
		}
		return nil, errs.New(errs.Timeout, "boot timed out").WithAdvice("try ordinary start")
	}
	_, err := m.Bridge(context.Background(), i, "recover-installer")
	if !installerXNeedsRecovery(err) || errs.CodeOf(err) != errs.Timeout ||
		!strings.Contains(errs.As(err).Advice, "recover-installer") || !m.installerXPending(i) {
		t.Fatalf("stock boot failure: err=%v pending=%t", err, m.installerXPending(i))
	}
}
