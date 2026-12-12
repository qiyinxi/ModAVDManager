package emu

// Bundled guest package installer InstallerX-Revived (ModAVD/ModAVD#294).
//
// When the package carries components/installerx-revived.apk and an x86_64 instance boots with the writable system
// overlay (the execution bridge's boot marker), installerx.sh installs the APK into /system/priv-app/InstallerXRevived
// with its 4-permission privapp allowlist XML and removes the stock PackageInstaller so Android's
// "There must be exactly one installer" boot check picks com.rosan.installer.x.revived as the sole system installer.
//
// New instances piggyback this onto the execution bridge's install pass right before its cold boot (zero extra boots);
// existing bridged instances pick it up (and future APK updates) together with updateBridge. After boot,
// setupGuestInstaller idempotently grants POST_NOTIFICATIONS while leaving launcher icon visibility to the user.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"modavd/internal/adb"
	"modavd/internal/apk"
	"modavd/internal/avd"
	"modavd/internal/errs"
	"modavd/internal/guest"
	"modavd/internal/host"
	"modavd/internal/jsonord"
	"modavd/internal/root"
)

const (
	installerXPackage = root.InstallerPackage
	// installerXPinnedSHA256 matches the InstallerX-Revived 26.09 release in ModAVD's component checksums.
	// Review installerXPermissionsXML against every replacement release before updating this hash.
	installerXPinnedSHA256 = "fe7ac4737885a0426042222e27ed0a637e481e72c742ebe09142fd51448ae85b"

	installerXGuestDir      = "/data/local/tmp/modavd-installerx"
	installerXPendingName   = "modavd-installerx-pending"
	installerXParkedMarker  = "modavd-installerx-writable-system"
	installerXBackupDir     = "modavd-installerx-backups"
	installerXBackupRef     = "pending"
	installerXApkTarget     = "/system/priv-app/InstallerXRevived/InstallerXRevived.apk"
	installerXXmlTarget     = "/system/etc/permissions/privapp-permissions-com.rosan.installer.x.revived.xml"
	installerXPushTimeout   = 2 * time.Minute
	installerXScriptTimeout = 2 * time.Minute
)

var installerXOverlayFiles = [...]string{bridgeMarkerName, "system.img.qcow2", "vendor.img.qcow2"}

// installerXPermissionsXML is the exact API 34 privileged-permission allowlist verified on Android 14 with
// ro.control_privapp_permissions=enforce (READ_INSTALLED_SESSION_PATHS and MANAGE_APP_OPS_MODES are signature|installer
// permissions granted automatically once this package is the sole system installer).
const installerXPermissionsXML = `<?xml version="1.0" encoding="utf-8"?>
<permissions>
    <privapp-permissions package="com.rosan.installer.x.revived">
        <permission name="android.permission.INSTALL_PACKAGES" />
        <permission name="android.permission.DELETE_PACKAGES" />
        <permission name="android.permission.MANAGE_USERS" />
        <permission name="android.permission.UPDATE_APP_OPS_STATS" />
    </privapp-permissions>
</permissions>
`

// installerXProbeScript reads the installed APK hash, XML hash and whether any stock PackageInstaller APK is still
// present (matching dir_has_apk in installerx.sh so an empty leftover directory does not falsely count as an installer).
const installerXProbeScript = `s1=$(sha256sum ` + installerXApkTarget + ` 2>/dev/null); echo "apk=${s1%% *}"; ` +
	`s2=$(sha256sum ` + installerXXmlTarget + ` 2>/dev/null); echo "xml=${s2%% *}"; ` +
	`n=0; for f in /system/priv-app/GooglePackageInstaller/*.apk /system/priv-app/PackageInstaller/*.apk; do [ -f "$f" ] && n=1; done; echo "native=$n"`

// errInstallerXUnsafe means the installer layout could not be verified after deployment.
var errInstallerXUnsafe = errors.New("installerx unsafe installer state")

const installerXUnsafeReason = "installer_unsafe"

const keepStockInstallerAction = "keep-stock-installer"

// Hooks for tests (without a running emulator).
var (
	installerXInstallHook    = (*Manager).installGuestInstaller
	installerXOutdatedHook   = (*Manager).installerXOutdated
	installerXFallbackSHA256 = installerXPinnedSHA256
)

type installerXPayloadInfo struct {
	APKPath string
	APKSHA  string
	XMLSHA  string
}

type installerXManifestFile struct {
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

func installerXXMLSHA() string {
	sum := sha256.Sum256([]byte(installerXPermissionsXML))
	return hex.EncodeToString(sum[:])
}

func (m *Manager) warnInstallerX(format string, args ...any) {
	if m.Log != nil {
		m.Log.Warnf(format, args...)
	}
}

// verifyInstallerXManifest requires a trusted hash before replacing the guest's stock PackageInstaller:
//   - when modavd-manifest.json exists and lists components/installerx-revived.apk, both size and SHA-256 must match;
//   - when modavd-manifest.json or that entry is absent, the APK must match the pinned release SHA-256
//     (installerXFallbackSHA256); otherwise deployment is skipped before touching the guest.
func (m *Manager) verifyInstallerXManifest(apkSize int64, apkSHA string) error {
	rel := "components/" + root.InstallerAPKName
	data, err := root.ReadFileShared(m.Root.ManifestPath())
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			if strings.EqualFold(apkSHA, installerXFallbackSHA256) {
				return nil
			}
			return fmt.Errorf("缺少 %s，且 %s 的 SHA-256（%s）与内置固定哈希（%s）不符", root.ManifestFile, rel, apkSHA, installerXFallbackSHA256)
		}
		return fmt.Errorf("读不出 %s: %v", root.ManifestFile, err)
	}
	var mf struct {
		Files map[string]installerXManifestFile `json:"files"`
	}
	if err := json.Unmarshal(bytes.TrimPrefix(data, []byte("\xEF\xBB\xBF")), &mf); err != nil {
		return fmt.Errorf("解析不了 %s: %v", root.ManifestFile, err)
	}
	want, ok := mf.Files[rel]
	if !ok {
		if strings.EqualFold(apkSHA, installerXFallbackSHA256) {
			return nil
		}
		return fmt.Errorf("%s 缺少 %s 条目，且 SHA-256（%s）与内置固定哈希（%s）不符", root.ManifestFile, rel, apkSHA, installerXFallbackSHA256)
	}
	wantSHA := strings.ToLower(strings.TrimSpace(want.SHA256))
	if !isSHA256Hex(wantSHA) || want.Size <= 0 {
		return fmt.Errorf("%s 里 %s 的校验条目无效", root.ManifestFile, rel)
	}
	if apkSize != want.Size || !strings.EqualFold(apkSHA, wantSHA) {
		return fmt.Errorf("%s 与 %s 不符（大小 %d/%d，SHA-256 %s/%s）", rel, root.ManifestFile, apkSize, want.Size, apkSHA, wantSHA)
	}
	return nil
}

func (m *Manager) installerXPayload() (installerXPayloadInfo, bool) {
	apkPath := m.Root.InstallerAPK()
	b, err := os.ReadFile(apkPath)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			m.warnInstallerX("应用安装器跳过: 读不出 %s: %v", apkPath, err)
		}
		return installerXPayloadInfo{}, false
	}
	if len(b) == 0 {
		m.warnInstallerX("应用安装器跳过: %s 为空", apkPath)
		return installerXPayloadInfo{}, false
	}
	apkSum := sha256.Sum256(b)
	apkSHA := hex.EncodeToString(apkSum[:])
	if err := m.verifyInstallerXManifest(int64(len(b)), apkSHA); err != nil {
		m.warnInstallerX("应用安装器跳过: %v", err)
		return installerXPayloadInfo{}, false
	}
	mf, err := apk.ReadManifest(apkPath)
	if err != nil {
		m.warnInstallerX("应用安装器跳过: %s 不是有效的 APK: %v", apkPath, err)
		return installerXPayloadInfo{}, false
	}
	if mf.Package != installerXPackage || mf.VersionCode <= 0 {
		m.warnInstallerX("应用安装器跳过: %s 的包名或版本号不对（%q，%d）", apkPath, mf.Package, mf.VersionCode)
		return installerXPayloadInfo{}, false
	}
	if apkSHA != installerXFallbackSHA256 {
		m.warnInstallerX("应用安装器跳过: 该 APK 尚未与特权权限白名单一起验证（SHA-256 %s）", apkSHA)
		return installerXPayloadInfo{}, false
	}
	return installerXPayloadInfo{
		APKPath: apkPath,
		APKSHA:  apkSHA,
		XMLSHA:  installerXXMLSHA(),
	}, true
}

type installerXProbe struct {
	APKSHA string
	XMLSHA string
	Native bool
}

func parseInstallerXProbe(out string) (installerXProbe, bool) {
	var p installerXProbe
	seenAPK, seenXML, seenNative := false, false, false
	for _, line := range outputLines(out) {
		line = strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(line, "apk="):
			seenAPK = true
			p.APKSHA = strings.ToLower(strings.TrimPrefix(line, "apk="))
		case strings.HasPrefix(line, "xml="):
			seenXML = true
			p.XMLSHA = strings.ToLower(strings.TrimPrefix(line, "xml="))
		case line == "native=1":
			seenNative, p.Native = true, true
		case line == "native=0":
			seenNative, p.Native = true, false
		}
	}
	return p, seenAPK && seenXML && seenNative
}

func installerXNeedsInstall(want installerXPayloadInfo, got installerXProbe) bool {
	return got.APKSHA != want.APKSHA || got.XMLSHA != want.XMLSHA || got.Native
}

func (m *Manager) keepsStockInstaller(i int) bool {
	meta := m.Root.InstanceMeta(i)
	if meta == nil {
		return false
	}
	stock, _ := meta.Get(avd.StockInstallerKey).BoolVal()
	return stock
}

// installerXOutdated: the booted guest runs on a writable bridged system, components/installerx-revived.apk is present,
// and the guest is missing it, has an older copy, or still has a stock PackageInstaller in /system/priv-app.
func (m *Manager) installerXOutdated(ctx context.Context, i int) bool {
	if m.keepsStockInstaller(i) || !regularFile(bridgeMarker(m.Root, i)) {
		return false
	}
	want, ok := m.installerXPayload()
	if !ok {
		return false
	}
	if bridgeGuest(m, ctx, i) != bridgeProp {
		return false
	}
	res := m.shell(ctx, i, installerXProbeScript, bridgeGuestHashTimeout)
	if res.Code != 0 {
		return false
	}
	got, parsed := parseInstallerXProbe(res.Out)
	return parsed && installerXNeedsInstall(want, got)
}

func parseInstallerXResult(out string) string {
	for _, line := range outputLines(out) {
		line = strings.TrimSpace(line)
		if after, ok := strings.CutPrefix(line, "RESULT "); ok {
			return strings.TrimSpace(after)
		}
	}
	return ""
}

func (m *Manager) installerXPendingPath(i int) string {
	return filepath.Join(avd.Dir(m.Root, i), installerXPendingName)
}

func (m *Manager) installerXParkedPath(i int) string {
	return filepath.Join(avd.Dir(m.Root, i), installerXParkedMarker)
}

func (m *Manager) parkInstallerXMarker(i int) error {
	active, parked := bridgeMarker(m.Root, i), m.installerXParkedPath(i)
	if _, err := os.Lstat(active); err != nil {
		if errors.Is(err, fs.ErrNotExist) && regularFile(parked) {
			return nil
		}
		return err
	}
	return host.MoveFileReplaceThrough(active, parked)
}

func (m *Manager) installerXPending(i int) bool {
	for _, path := range []string{m.installerXPendingPath(i), m.installerXParkedPath(i)} {
		if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
			return true
		}
	}
	return false
}

func (m *Manager) installerXStockRecoveryReady(i int) bool {
	for _, name := range installerXOverlayFiles {
		if _, err := os.Lstat(filepath.Join(avd.Dir(m.Root, i), name)); !errors.Is(err, fs.ErrNotExist) {
			return false
		}
	}
	return true
}

func (m *Manager) installerXBackupRefPath(i int) string {
	return filepath.Join(avd.Dir(m.Root, i), installerXBackupDir, installerXBackupRef)
}

// rememberInstallerXBackup commits the selected directory name before any overlay is moved.
func rememberInstallerXBackup(ref, id string) error {
	f, err := os.CreateTemp(filepath.Dir(ref), ".pending-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, writeErr := f.WriteString(id)
	if err := errors.Join(writeErr, f.Sync(), f.Close()); err != nil {
		return err
	}
	return host.MoveFileReplaceThrough(f.Name(), ref)
}

// archiveInstallerXOverlays runs with the bridge lock held. The pending marker stays in place across
// every move and through the stock boot, so an interruption can be retried without booting a partial archive.
func (m *Manager) archiveInstallerXOverlays(ctx context.Context, i int) (string, error) {
	for _, kind := range []string{bridgeTaskLock, "start", "stop", "create"} {
		lock, ok, err := m.tryOperationLock(i, kind)
		if err != nil {
			return "", err
		}
		if !ok {
			return "", errs.WithDetails(errs.Newf(errs.Busy, "实例 %d 有操作正在进行，请等结束后重试", i),
				map[string]string{errs.Reason: "locked", errs.Lock: kind})
		}
		defer lock.Unlock()
	}
	if err := ctxErr(ctx); err != nil {
		return "", err
	}
	if _, running, err := bridgeFindQemu(m, i); err != nil {
		return "", err
	} else if running {
		return "", installerXRecoveryError(i, "true", errInstallerXUnsafe).WithAdvice(installerXOfflineAfterStop(i))
	}
	dir := avd.Dir(m.Root, i)
	ref := m.installerXBackupRefPath(i)
	backupRoot := filepath.Dir(ref)
	backupRootInfo, err := os.Lstat(backupRoot)
	if !errors.Is(err, fs.ErrNotExist) && (err != nil || !backupRootInfo.IsDir()) {
		return "", errs.Wrap(errs.NotReady, err, "应用安装器的覆盖层备份目录不可用")
	}
	var backup string
	if saved, err := os.ReadFile(ref); err == nil {
		id := string(saved)
		if len(id) < 8 || len(id) > 32 || strings.Trim(id, "abcdefghijklmnopqrstuvwxyz0123456789") != "" {
			return "", errs.New(errs.NotReady, "应用安装器的覆盖层备份记录无效")
		}
		backup = filepath.Join(backupRoot, id)
	} else if !errors.Is(err, fs.ErrNotExist) {
		return "", errs.Wrap(errs.NotReady, err, "无法读取应用安装器的覆盖层备份记录")
	}
	var files []string
	for _, name := range installerXOverlayFiles {
		info, err := os.Lstat(filepath.Join(dir, name))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil || !info.Mode().IsRegular() {
			return backup, errs.Wrap(errs.NotReady, err, fmt.Sprintf("无法备份系统覆盖层文件 %s", name))
		}
		files = append(files, name)
	}
	if len(files) == 0 {
		if backup == "" {
			return "", nil
		}
		info, err := os.Lstat(backup)
		if errors.Is(err, fs.ErrNotExist) {
			return "", nil
		}
		if err != nil || !info.IsDir() {
			return "", errs.Wrap(errs.NotReady, err, "应用安装器的覆盖层备份目录不可用")
		}
		return backup, nil
	}
	if backup == "" {
		if backupRootInfo == nil {
			if err := os.Mkdir(backupRoot, 0o700); err != nil {
				return "", errs.Wrap(errs.Internal, err, "无法创建应用安装器的覆盖层备份目录")
			}
		}
		id := newRound()
		if err := rememberInstallerXBackup(ref, id); err != nil {
			return "", errs.Wrap(errs.Internal, err, "无法记录应用安装器的覆盖层备份目录")
		}
		backup = filepath.Join(backupRoot, id)
	}
	info, err := os.Lstat(backup)
	if errors.Is(err, fs.ErrNotExist) {
		if err := os.Mkdir(backup, 0o700); err != nil {
			return "", errs.Wrap(errs.Internal, err, "无法创建应用安装器的覆盖层备份目录")
		}
	} else if err != nil || !info.IsDir() {
		return "", errs.Wrap(errs.NotReady, err, "应用安装器的覆盖层备份目录不可用")
	}
	for _, name := range files {
		dst := filepath.Join(backup, name)
		if _, err := os.Lstat(dst); !errors.Is(err, fs.ErrNotExist) {
			return backup, errs.Wrap(errs.NotReady, err, fmt.Sprintf("覆盖层备份目标不可用 %s", dst))
		}
		if err := host.MoveFileReplaceThrough(filepath.Join(dir, name), dst); err != nil {
			if os.Remove(backup) == nil { // Remove only when no overlay has been moved yet.
				backup = ""
			}
			return backup, errs.Wrap(errs.Internal, err, fmt.Sprintf("无法备份系统覆盖层文件 %s", name))
		}
	}
	return backup, nil
}

func installerXOfflineAfterStop(i int) string {
	return fmt.Sprintf("用 modavd stop %d 关机，再运行 modavd bridge %d recover-installer 备份旧覆盖层并从原版系统恢复", i, i)
}

// beginInstallerX records the boot that can repair the mounted overlay and hides the writable-system marker from
// direct emulator launches before any guest files change. An empty boot ID is only used for offline recovery.
func (m *Manager) beginInstallerX(i int, bootID string) error {
	if m.installerXPending(i) {
		return errInstallerXUnsafe
	}
	if err := os.Remove(m.installerXBackupRefPath(i)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	p := m.installerXPendingPath(i)
	f, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if errors.Is(err, fs.ErrExist) {
		return errInstallerXUnsafe
	}
	if err != nil {
		return err
	}
	_, writeErr := f.WriteString(bootID)
	err = errors.Join(writeErr, f.Sync(), f.Close())
	if err == nil && bootID != "" {
		err = m.parkInstallerXMarker(i)
	}
	if err != nil {
		if removeErr := os.Remove(p); removeErr != nil {
			return errors.Join(errInstallerXUnsafe, err, removeErr)
		}
		return err
	}
	return nil
}

func (m *Manager) finishInstallerX(i int, restoreWritable bool) error {
	parked := m.installerXParkedPath(i)
	var err error
	if restoreWritable {
		if _, err = os.Lstat(parked); err == nil {
			err = host.MoveFileReplaceThrough(parked, bridgeMarker(m.Root, i))
			if err != nil {
				return errors.Join(errInstallerXUnsafe, err)
			}
		}
	} else {
		err = os.Remove(parked)
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return errors.Join(errInstallerXUnsafe, err)
	}
	if err := os.Remove(m.installerXPendingPath(i)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return errors.Join(errInstallerXUnsafe, err)
	}
	// The stock boot was verified and the guard is clear. A stale reference is also removed by beginInstallerX.
	if !restoreWritable {
		os.Remove(m.installerXBackupRefPath(i))
	}
	return nil
}

func installerXNeedsRecovery(err error) bool {
	return errs.DetailsOf(err)[errs.Reason] == installerXUnsafeReason
}

func installerXRecoveryError(i int, running string, cause error) *errs.Error {
	err := errs.Wrap(errs.NotReady, cause, fmt.Sprintf("实例 %d 的应用安装器状态待恢复，已阻止冷启动", i))
	switch running {
	case "true":
		err.WithAdvice(fmt.Sprintf("保持实例运行，执行 modavd bridge %d recover-installer 恢复应用安装器", i))
	case "false":
		err.WithAdvice(fmt.Sprintf("实例已关机，运行 modavd bridge %d recover-installer 备份旧覆盖层并从原版系统恢复", i))
	default:
		err.WithAdvice(fmt.Sprintf("执行 modavd bridge %d recover-installer，命令会根据实例的开机状态选择恢复方式", i))
	}
	return errs.WithDetails(err, map[string]string{errs.Reason: installerXUnsafeReason, errs.QemuRunning: running})
}

func (m *Manager) installerXPendingError(i int) error {
	if !m.installerXPending(i) {
		return nil
	}
	running := "unknown"
	if _, active, err := m.findQemu(i); err == nil {
		if active {
			running = "true"
		} else {
			running = "false"
		}
	}
	return installerXRecoveryError(i, running, errInstallerXUnsafe)
}

func installerXResultDetail(res adb.Result) string {
	return orText(tail(joinNonEmptyLines(res.Out, " | "), 400), fmt.Sprintf("退出码 %d", res.Code))
}

// installGuestInstaller pushes InstallerX-Revived and its privapp allowlist XML into the instance's writable system
// overlay and removes the stock PackageInstaller. Returns changed=true when files were written and a cold boot is
// needed to load them. Does nothing (changed=false, nil) when components/installerx-revived.apk is not present.
func (m *Manager) installGuestInstaller(ctx context.Context, i int) (_ bool, retErr error) {
	if m.installerXPending(i) {
		return false, errInstallerXUnsafe
	}
	if m.keepsStockInstaller(i) {
		return false, nil
	}
	want, ok := m.installerXPayload()
	if !ok {
		return false, nil
	}
	serial := m.Root.Ports().Serial(i)
	if res := m.shell(ctx, i, "su 0 rm -rf "+installerXGuestDir+" && mkdir -p "+installerXGuestDir, 0); res.Code != 0 {
		return false, fmt.Errorf("建不了 %s: %s", installerXGuestDir, orText(tail(res.Out, 200), fmt.Sprintf("退出码 %d", res.Code)))
	}
	defer func() {
		// A disconnected shell can still be using the staged files. Recovery uses a separate script path.
		if !errors.Is(retErr, errInstallerXUnsafe) {
			m.shell(ctx, i, "su 0 rm -rf "+installerXGuestDir, 0)
		}
	}()

	tmpDir, err := os.MkdirTemp("", "modavd-installerx-*")
	if err != nil {
		return false, err
	}
	defer os.RemoveAll(tmpDir)
	operation := filepath.Base(tmpDir)

	scriptPath, err := guest.LocalFile(filepath.Join(tmpDir, "script"), guest.InstallerX)
	if err != nil {
		return false, err
	}
	xmlPath := filepath.Join(tmpDir, "privapp-permissions.xml")
	if err := os.WriteFile(xmlPath, []byte(installerXPermissionsXML), 0o644); err != nil {
		return false, err
	}
	wantPath := filepath.Join(tmpDir, "want.txt")
	if err := os.WriteFile(wantPath, []byte(want.APKSHA+" "+want.XMLSHA+" "+operation+"\n"), 0o644); err != nil {
		return false, err
	}

	pushes := []struct{ local, remote string }{
		{scriptPath, installerXGuestDir + "/installerx.sh"},
		{wantPath, installerXGuestDir + "/want.txt"},
		{xmlPath, installerXGuestDir + "/privapp-permissions.xml"},
		{want.APKPath, installerXGuestDir + "/InstallerXRevived.apk"},
	}
	for _, p := range pushes {
		res := m.ADB.Run(ctx, adb.RunOptions{Serial: serial, Timeout: installerXPushTimeout, Reregister: true},
			"push", p.local, p.remote)
		if res.Code != 0 {
			return false, fmt.Errorf("推送 %s 失败: %s", filepath.Base(p.remote), orText(tail(res.Out, 200), fmt.Sprintf("退出码 %d", res.Code)))
		}
	}

	_, bootID, _ := m.guestBoot(ctx, i, true)
	if !isUUID(bootID) {
		return false, errors.New("读不到客体开机编号，无法安全部署应用安装器")
	}
	if err := m.beginInstallerX(i, bootID); err != nil {
		return false, err
	}
	script := "sh " + installerXGuestDir + "/installerx.sh"
	res := m.su(ctx, i, script+" install "+installerXGuestDir+" "+bootID+" "+operation, installerXScriptTimeout)
	return m.finishInstallerXAttempt(i, res, func() adb.Result {
		return m.su(ctx, i, script+" check "+installerXGuestDir+" "+bootID+" "+want.APKSHA+" "+want.XMLSHA, bridgeGuestHashTimeout)
	})
}

func (m *Manager) finishInstallerXAttempt(i int, res adb.Result, check func() adb.Result) (bool, error) {
	got := parseInstallerXResult(res.Out)
	installed := res.Code == 0 && got == "installed"
	safe := res.Code == 0 && (got == "installed" || got == "unchanged") ||
		res.Code == 1 && (got == "failed" || got == "bad-file") || res.Code == 3 && got == "not-writable"
	if !safe && got != "unsafe" && got != "busy" {
		probe := check()
		checked := parseInstallerXResult(probe.Out)
		installed = probe.Code == 0 && checked == "installed"
		safe = installed || probe.Code == 0 && checked == "safe"
	}
	if !safe {
		return false, fmt.Errorf("%w: %s", errInstallerXUnsafe, installerXResultDetail(res))
	}
	if err := m.finishInstallerX(i, true); err != nil {
		return false, err
	}
	switch {
	case installed:
		return true, nil
	case res.Code == 0 && got == "unchanged":
		return false, nil
	default:
		return false, fmt.Errorf("%s（%s）", orText(got, "failed"), installerXResultDetail(res))
	}
}

// recoverGuestInstaller runs under the bridge lock. A pending offline guest boots stock after its overlays are saved.
func (m *Manager) recoverGuestInstaller(ctx context.Context, i int, res *BridgeResult, running bool) (*BridgeResult, error) {
	keepStock := res.Action == keepStockInstallerAction
	if keepStock && running {
		return nil, errs.New(errs.NotReady, "保留原版应用安装器需要先正常关机并备份旧系统覆盖层")
	}
	pending := m.installerXPending(i)
	if !running && pending && !keepStock {
		var err error
		res.OverlayBackupDir, err = m.archiveInstallerXOverlays(ctx, i)
		if err == nil {
			_, err = m.recoverInstallerFromStock(ctx, i, res)
		}
		if err != nil {
			if res.OverlayBackupDir != "" {
				err = errs.WithDetail(err, errs.InstallerOverlayBackupDir, res.OverlayBackupDir)
			}
			return nil, err
		}
		return res, nil
	}
	if !running && (!m.installerXStockRecoveryReady(i) || m.lockHeld(i, "create")) {
		if keepStock {
			return nil, errs.New(errs.NotReady, "保留原版应用安装器需要先正常关机并备份旧系统覆盖层")
		}
		err := installerXRecoveryError(i, "false", errInstallerXUnsafe)
		if !pending {
			err.WithAdvice(installerXManualRecovery(i))
		}
		return nil, err
	}
	if !running {
		if !pending {
			if err := m.beginInstallerX(i, ""); err != nil {
				return nil, err
			}
		}
		return m.recoverInstallerFromStock(ctx, i, res)
	}
	if !pending && !regularFile(bridgeMarker(m.Root, i)) {
		res.ExitCode = 0
		res.Message = "没有待恢复的应用安装器部署"
		return res, nil
	}

	_, bootID, _ := m.guestBoot(ctx, i, true)
	if !isUUID(bootID) {
		if !pending {
			return nil, installerXRecoveryError(i, "true", errInstallerXUnsafe).
				WithAdvice(fmt.Sprintf("读不到客体开机编号。如果客体仍无响应，请先关机。%s", installerXManualRecovery(i)))
		}
		return nil, installerXRecoveryError(i, "true", errInstallerXUnsafe).
			WithAdvice(fmt.Sprintf("读不到客体开机编号。如果 adb 恢复连接，可重试原地恢复。如果客体仍无响应，%s", installerXOfflineAfterStop(i)))
	}
	if pending {
		saved, err := os.ReadFile(m.installerXPendingPath(i))
		if err != nil || string(saved) != bootID {
			return nil, installerXRecoveryError(i, "true", errInstallerXUnsafe).
				WithAdvice(fmt.Sprintf("当前客体与部署时的开机不同。%s", installerXOfflineAfterStop(i)))
		}
		// The process may have stopped after recording this boot, before it hid the writable-system marker.
		if err := m.parkInstallerXMarker(i); err != nil {
			return nil, installerXRecoveryError(i, "true", err)
		}
	} else if err := m.beginInstallerX(i, bootID); err != nil {
		return nil, err
	}
	if err := m.runInstallerXRecovery(ctx, i, "recover", bootID); err != nil {
		return nil, installerXRecoveryError(i, "true", err)
	}
	if err := m.finishInstallerX(i, true); err != nil {
		return nil, installerXRecoveryError(i, "true", err)
	}
	m.shell(ctx, i, "su 0 rm -rf "+installerXGuestDir, 0)
	res.ExitCode = 0
	res.Message = "应用安装器状态已验证，可以正常关机和开机"
	res.Installed = bridgeGuest(m, ctx, i) == bridgeProp
	return res, nil
}

func installerXManualRecovery(i int) string {
	return fmt.Sprintf("实例关机后，按文档备份系统覆盖层，再运行 modavd bridge %d recover-installer", i)
}

func (m *Manager) recoverInstallerFromStock(ctx context.Context, i int, res *BridgeResult) (*BridgeResult, error) {
	sr, err := bridgeStart(m, ctx, i, StartOptions{NoBridge: true, installerXStockRecovery: true})
	if err != nil {
		e := errs.As(err)
		return nil, errs.WithDetail(errs.Wrap(e.Code, err, e.Message).
			WithAdvice(fmt.Sprintf("若实例仍在运行，先正常关机，再执行 modavd bridge %d %s", i, res.Action)),
			errs.Reason, installerXUnsafeReason)
	}
	if sr == nil || !sr.Launched {
		return nil, installerXRecoveryError(i, "true", errInstallerXUnsafe)
	}
	res.Warnings = append(res.Warnings, sr.Warnings...)
	recoveryErr := errInstallerXUnsafe
	_, bootID, _ := m.guestBoot(ctx, i, true)
	if isUUID(bootID) {
		recoveryErr = m.runInstallerXRecovery(ctx, i, "recover-stock", bootID)
	}
	if recoveryErr == nil {
		m.shell(ctx, i, "su 0 rm -rf "+installerXGuestDir, 0)
	}
	stopCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), createStopTimeout)
	defer cancel()
	if err := m.bridgeStop(stopCtx, i, res); err != nil {
		return nil, err
	}
	if recoveryErr != nil {
		return nil, installerXRecoveryError(i, "false", recoveryErr)
	}
	if res.Action == keepStockInstallerAction {
		if err := m.Root.EditInstanceMeta(i, func(meta *jsonord.Obj) error {
			meta.Set(avd.StockInstallerKey, jsonord.NewBool(true))
			return nil
		}); err != nil {
			return nil, installerXRecoveryError(i, "false", err).
				WithAdvice(fmt.Sprintf("重新执行 modavd bridge %d keep-stock-installer 保存应用安装器选项", i))
		}
	}
	if err := m.finishInstallerX(i, false); err != nil {
		return nil, installerXRecoveryError(i, "false", err)
	}
	res.ExitCode = 0
	res.Stopped = true
	res.Message = "已验证原版应用安装器，下次开机可重新部署执行桥和应用安装器"
	if m.keepsStockInstaller(i) {
		res.Message = "已验证并保留原版应用安装器，下次开机仍可重新部署执行桥"
	}
	if res.OverlayBackupDir != "" {
		res.Message = fmt.Sprintf("%s。确认原版安装器和 Google Play 商店等功能正常后，可以删除备份目录", res.Message)
	}
	return res, nil
}

func (m *Manager) runInstallerXRecovery(ctx context.Context, i int, action, bootID string) error {
	remote, ok := m.pushGuestScript(ctx, i, guest.InstallerX)
	if !ok {
		return errInstallerXUnsafe
	}
	reply := m.su(ctx, i, "sh "+remote+" "+action+" "+installerXGuestDir+" "+bootID, installerXScriptTimeout)
	if reply.Code != 0 || parseInstallerXResult(reply.Out) != "safe" {
		m.Log.Warnf("实例 %d 恢复应用安装器失败: %s", i, installerXResultDetail(reply))
		return errInstallerXUnsafe
	}
	for _, line := range outputLines(reply.Out) {
		if strings.TrimSpace(line) == "PROTECTION cleanup-unverified" {
			m.Log.Warnf("实例 %d 无法确认 InstallerX 的防停用覆盖已移除", i)
			break
		}
	}
	return nil
}

// setupGuestInstaller runs installerx.sh postboot on bridged instances: on every boot it applies a fabricated Settings
// overlay so the system "Disable" button cannot disable the sole system installer (preventing a cold-boot crash), and
// once per instance it grants POST_NOTIFICATIONS while leaving launcher icon visibility to the user. Best effort: never
// fails boot.
func (m *Manager) setupGuestInstaller(ctx context.Context, i int) {
	if !regularFile(bridgeMarker(m.Root, i)) {
		return
	}
	remote, ok := m.pushGuestScript(ctx, i, guest.InstallerX)
	if !ok {
		return
	}
	res := m.su(ctx, i, "sh "+remote+" postboot", 0)
	for _, line := range outputLines(res.Out) {
		if strings.TrimSpace(line) == "PROTECTION failed" {
			m.Log.Warnf("实例 %d 未能保护应用安装器免于被停用: %s", i, installerXResultDetail(res))
			break
		}
	}
	if res.Code != 0 {
		m.Log.Debugf("实例 %d 应用安装器开机收尾未完成: %s", i, orText(tail(res.Out, 200), fmt.Sprintf("退出码 %d", res.Code)))
		return
	}
	if parseInstallerXResult(res.Out) == "ok" {
		m.Log.Debugf("实例 %d 应用安装器: %s 通知权限已就位", i, installerXPackage)
	}
}
