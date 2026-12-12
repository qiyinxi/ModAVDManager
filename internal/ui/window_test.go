//go:build windows

package ui

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"modavd/internal/host"
	"modavd/internal/logx"
	"modavd/internal/root"
	"modavd/internal/testutil"
)

// The manager window must not bring the user's browser in: no Windows-account sign-in, no sync, no extensions, and
// no Edge on the user's own profile once the window closes (startup boost).
func TestEdgeArgsKeepUserBrowserOut(t *testing.T) {
	const url = "http://127.0.0.1:1234/?t=abc"
	profile := filepath.Join(testutil.TempDir(t), "p")
	args := edgeArgs(url, profile)
	for _, want := range []string{"--app=" + url, "--user-data-dir=" + profile, "--disable-sync", "--disable-extensions",
		"--no-first-run", "--disable-component-update"} {
		if !slices.Contains(args, want) {
			t.Errorf("edgeArgs lacks %q: %q", want, args)
		}
	}
	// Edge reads one --disable-features (the last): a second one would drop the features of the first
	var features []string
	for _, a := range args {
		if v, ok := strings.CutPrefix(a, "--disable-features="); ok {
			features = append(features, v)
		}
	}
	if len(features) != 1 {
		t.Fatalf("%d --disable-features switches: %q", len(features), args)
	}
	for _, want := range []string{"msImplicitSignin", "msEdgeStartupBoost"} {
		if !slices.Contains(strings.Split(features[0], ","), want) {
			t.Errorf("--disable-features=%s lacks %s", features[0], want)
		}
	}
}

func TestEdgeProfileDirByRoot(t *testing.T) {
	t.Setenv("LOCALAPPDATA", testutil.TempDir(t))
	rootDir := testutil.TempDir(t)
	dir := edgeProfileDir(rootDir)
	if filepath.Dir(dir) != AppDataDir() {
		t.Errorf("edgeProfileDir %q is not under %q", dir, AppDataDir())
	}
	if name := filepath.Base(dir); !strings.HasPrefix(name, "ui-edge2-") || len(name) != len("ui-edge2-")+16 {
		t.Errorf("unexpected Edge profile name %q", name)
	}
	alias := strings.ToUpper(rootDir) + `\unused\..`
	if got := edgeProfileDir(alias); got != dir {
		t.Errorf("same root has two profiles: %q and %q", dir, got)
	}
	if got := edgeProfileDir(testutil.TempDir(t)); got == dir {
		t.Errorf("different roots share profile %q", dir)
	}
}

// TestEdgeNoImplicitSignIn runs headless Edge on new profiles of its own: without msImplicitSignin disabled it signs
// in with the Windows account, with edgeArgs it must not. Opt-in (MODAVD_EDGE_PROBE=1), since it needs Edge and a
// Windows account Edge can sign in with, and the first run does sign that account into its temporary profile (sync
// stays off). It guards the feature name, which Edge does not document.
func TestEdgeNoImplicitSignIn(t *testing.T) {
	if os.Getenv("MODAVD_EDGE_PROBE") != "1" {
		t.Skip("MODAVD_EDGE_PROBE=1 runs Edge")
	}
	exe := FindEdge()
	if exe == "" {
		t.Skip("no Edge")
	}
	took, signed := edgeSignsIn(t, exe, func(args []string) []string {
		for i, a := range args {
			if a == "--disable-features="+edgeDisabledFeatures {
				args[i] = "--disable-features=msEdgeStartupBoost"
			}
		}
		return args
	}, time.Minute)
	if !signed {
		t.Skip("Edge does not sign in even without the switch (no Windows account to sign in with?)")
	}
	t.Logf("without the switch Edge signed in after %v", took.Round(time.Millisecond))
	if _, signed := edgeSignsIn(t, exe, func(args []string) []string { return args }, max(2*took, 20*time.Second)); signed {
		t.Fatal("Edge signed the manager profile in despite edgeArgs")
	}
}

// edgeSignsIn starts headless Edge on a new profile with edit(edgeArgs) and waits up to limit for the profile to be
// signed in, reporting how long that took.
func edgeSignsIn(t *testing.T, exe string, edit func([]string) []string, limit time.Duration) (time.Duration, bool) {
	t.Helper()
	dir, err := os.MkdirTemp("", "modavd-edge-")
	if err != nil {
		t.Fatal(err)
	}
	defer removeProfile(t, dir)
	cmd := exec.Command(exe, append(edit(edgeArgs("about:blank", dir)), "--headless")...)
	start := time.Now()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		cmd.Process.Kill()
		cmd.Wait()
	}()
	for time.Since(start) < limit {
		if profileSignedIn(dir) {
			return time.Since(start), true
		}
		time.Sleep(250 * time.Millisecond)
	}
	return limit, false
}

// profileSignedIn: Edge recorded an implicit sign-in (Local State) or an account (Preferences). Edge replaces both
// files whole, so a read never sees half a file.
func profileSignedIn(dir string) bool {
	var ls struct {
		Profiles struct {
			Implicit json.RawMessage `json:"edge_implicitly_signed_in"`
		} `json:"profiles"`
	}
	var pref struct {
		AccountInfo []json.RawMessage `json:"account_info"`
	}
	if b, err := os.ReadFile(filepath.Join(dir, "Local State")); err == nil && json.Unmarshal(b, &ls) == nil {
		if s := string(ls.Profiles.Implicit); s != "" && s != "null" {
			return true
		}
	}
	if b, err := os.ReadFile(filepath.Join(dir, "Default", "Preferences")); err == nil && json.Unmarshal(b, &pref) == nil {
		return len(pref.AccountInfo) > 0
	}
	return false
}

// removeProfile removes a test profile once the Edge child processes have let go of it.
func removeProfile(t *testing.T, dir string) {
	var err error
	for range 40 {
		if err = os.RemoveAll(dir); err == nil {
			return
		}
		time.Sleep(250 * time.Millisecond)
	}
	t.Logf("test profile %s left behind: %v", dir, err)
}

var oldProfileFiles = []string{"Local State", `Default\Preferences`, `Default\History`, `Default\Login Data`,
	`Default\Extensions\iikmkjmpaadaobahmlepeloendndfphd\5.5.1_0\manifest.json`}

// fakeOldProfile makes dir (appData\ui-edge or a copy) with the files of an Edge profile.
func fakeOldProfile(t *testing.T, dir string) {
	t.Helper()
	for _, f := range oldProfileFiles {
		p := filepath.Join(dir, f)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(f), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// logLines keeps every message of a logger, whatever its level.
type logLines struct {
	mu   sync.Mutex
	msgs []string
}

func (l *logLines) logger() *logx.Logger {
	return logx.New(func(_ logx.Level, msg string) {
		l.mu.Lock()
		l.msgs = append(l.msgs, msg)
		l.mu.Unlock()
	})
}

func (l *logLines) text() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return strings.Join(l.msgs, "\n")
}

func exists(p string) bool {
	_, err := os.Lstat(p)
	return err == nil
}

// requireOldProfile: dir is still there, every file intact.
func requireOldProfile(t *testing.T, dir string) {
	t.Helper()
	for _, f := range oldProfileFiles {
		if b, err := os.ReadFile(filepath.Join(dir, f)); err != nil || string(b) != f {
			t.Errorf("%s: %q, %v", f, b, err)
		}
	}
}

// holdOpen opens path as Edge holds its files, until the returned func: the profile's lockfile is shared for reading
// only and deleted on close (Chromium's process singleton), the databases are shared for reading and writing.
func holdOpen(t *testing.T, path string, lockfile bool) func() {
	t.Helper()
	p, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		t.Fatal(err)
	}
	share, flags, create := uint32(syscall.FILE_SHARE_READ|syscall.FILE_SHARE_WRITE), uint32(0), uint32(syscall.OPEN_EXISTING)
	if lockfile {
		const fileFlagDeleteOnClose = 0x04000000
		share, flags, create = syscall.FILE_SHARE_READ, fileFlagDeleteOnClose, syscall.CREATE_ALWAYS
	}
	h, err := syscall.CreateFile(p, syscall.GENERIC_READ|syscall.GENERIC_WRITE, share, nil, create,
		syscall.FILE_ATTRIBUTE_NORMAL|flags, 0)
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}
	var once atomic.Bool
	release := func() {
		if once.CompareAndSwap(false, true) {
			syscall.CloseHandle(h)
		}
	}
	t.Cleanup(release)
	return release
}

// Only appData\ui-edge and appData\ui-edge2 go: not the profile of this root, not the state files, not a folder with
// a similar name.
func TestRemoveOldEdgeProfilesOnlyThoseFolders(t *testing.T) {
	appData, rootDir := testutil.TempDir(t), testutil.TempDir(t)
	old, shared := filepath.Join(appData, oldEdgeProfile), filepath.Join(appData, oldSharedEdgeProfile)
	fakeOldProfile(t, old)
	fakeOldProfile(t, shared)
	setAge(t, shared, orphanEdgeProfileAge+24*time.Hour) // the shared one goes only when unused for 30 days
	own := filepath.Base(edgeProfileDirIn(appData, rootDir))
	keep := []string{own + `\Default\Preferences`, own + `\Local State`, "ui-46fbca8bcf6316d5.json",
		"ui-46fbca8bcf6316d5.lock", "update-settings.json", `ui-edge-backup\Local State`, `ui-edge.old\Local State`,
		`ui-edge2.old\Local State`, `ui-edge2-backup\Local State`, `ui-edge22\Local State`}
	for _, f := range keep {
		p := filepath.Join(appData, f)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(f), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	var logs logLines
	removeOldEdgeProfiles(appData, rootDir, logs.logger())
	for _, dir := range []string{old, shared} {
		if exists(dir) || exists(dir+".deleting") {
			t.Errorf("%s left: %v, being deleted: %v", dir, exists(dir), exists(dir+".deleting"))
		}
	}
	for _, f := range keep {
		if b, err := os.ReadFile(filepath.Join(appData, f)); err != nil || string(b) != f {
			t.Errorf("%s touched: %q, %v", f, b, err)
		}
	}
	m := logs.text()
	if !strings.Contains(m, "删掉了旧版管理器的 Edge 配置 "+old+"（") {
		t.Errorf("no ui-edge line in log: %s", m)
	}
	if !strings.Contains(m, "删掉了旧版管理器共用的 Edge 配置 "+shared) {
		t.Errorf("no ui-edge2 line in log: %s", m)
	}
	// nothing there any more: a no-op, nothing logged
	before := len(logs.msgs)
	removeOldEdgeProfiles(appData, rootDir, logs.logger())
	if n := len(logs.msgs); n != before {
		t.Errorf("second run logged %q", logs.msgs[before:])
	}
}

// edgeProfileDirIn is edgeProfileDir with appData in place of AppDataDir.
func edgeProfileDirIn(appData, rootDir string) string {
	return filepath.Join(appData, filepath.Base(edgeProfileDir(rootDir)))
}

var oldProfileNames = []string{oldEdgeProfile, oldSharedEdgeProfile}

// While an Edge runs on an old profile (an older manager's window), it stays whole; the next start deletes it.
func TestRemoveOldEdgeProfileInUse(t *testing.T) {
	for _, name := range oldProfileNames {
		for _, c := range []struct {
			name, file string
			lockfile   bool
		}{
			{"lockfile", "lockfile", true},
			{"open database", `Default\History`, false}, // no lockfile check: the rename refuses
		} {
			t.Run(name+" "+c.name, func(t *testing.T) {
				appData := testutil.TempDir(t)
				old := filepath.Join(appData, name)
				fakeOldProfile(t, old)
				release := holdOpen(t, filepath.Join(old, c.file), c.lockfile)
				// unused for 30 days as far as the change times tell, so only the lockfile or open file keeps it
				setAge(t, old, orphanEdgeProfileAge+24*time.Hour)
				var logs logLines
				removeOldEdgeProfiles(appData, testutil.TempDir(t), logs.logger())
				requireOldProfile(t, old)
				if exists(old + ".deleting") {
					t.Error("renamed while in use")
				}
				if m := logs.text(); !strings.Contains(m, "下次打开时再删") {
					t.Errorf("log: %s", m)
				}
				release()
				setAge(t, old, orphanEdgeProfileAge+24*time.Hour) // the lockfile going changed the folder
				removeOldEdgeProfiles(appData, testutil.TempDir(t), logs.logger())
				if exists(old) || exists(old+".deleting") {
					t.Errorf("after Edge exited: old %v, being deleted %v", exists(old), exists(old+".deleting"))
				}
			})
		}
	}
}

// A deletion cut short (power cut, a file the virus scanner held) is finished on the next start.
func TestRemoveOldEdgeProfileLeftover(t *testing.T) {
	for _, name := range oldProfileNames {
		t.Run(name, func(t *testing.T) {
			appData := testutil.TempDir(t)
			trash := filepath.Join(appData, name+".deleting")
			fakeOldProfile(t, trash)
			release := holdOpen(t, filepath.Join(trash, `Default\History`), false)
			var logs logLines
			removeOldEdgeProfiles(appData, testutil.TempDir(t), logs.logger())
			if !exists(trash) {
				t.Fatal("a file held open, yet the folder is gone")
			}
			if m := logs.text(); !strings.Contains(m, "下次打开时再删") {
				t.Errorf("log: %s", m)
			}
			release()
			removeOldEdgeProfiles(appData, testutil.TempDir(t), logs.logger())
			if exists(trash) {
				t.Error("leftover not deleted on the next start")
			}
		})
	}
}

// The shared ui-edge2 that Edge used in the last 30 days stays (an older manager of a root not yet updated may still
// open it); once unused for longer it goes, unless an Edge holds its lockfile. ui-edge goes whatever its age.
func TestRemoveSharedEdgeProfileAge(t *testing.T) {
	month := orphanEdgeProfileAge + 24*time.Hour
	for _, c := range []struct {
		name  string
		age   time.Duration
		fresh string // file changed just now, the rest month ago; "" for none
		keep  bool
	}{
		{"just used", 0, "", true},
		{"used 29 days ago", orphanEdgeProfileAge - 24*time.Hour, "", true},
		{"Local State rewritten just now", month, "Local State", true},
		{"unused for 31 days", month, "", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			appData := testutil.TempDir(t)
			old, shared := filepath.Join(appData, oldEdgeProfile), filepath.Join(appData, oldSharedEdgeProfile)
			fakeOldProfile(t, old) // just used, still deleted
			fakeOldProfile(t, shared)
			trash := shared + ".deleting" // a deletion cut short is finished either way
			fakeOldProfile(t, trash)
			setAge(t, shared, c.age)
			if c.fresh != "" {
				now := time.Now()
				if err := os.Chtimes(filepath.Join(shared, c.fresh), now, now); err != nil {
					t.Fatal(err)
				}
			}
			var logs logLines
			removeOldEdgeProfiles(appData, testutil.TempDir(t), logs.logger())
			if exists(old) {
				t.Error("ui-edge left")
			}
			if exists(trash) {
				t.Error("ui-edge2.deleting left")
			}
			m := logs.text()
			if c.keep {
				requireOldProfile(t, shared)
				if want := "旧版共用的 Edge 配置 " + shared + " 30 天内还用过"; !strings.Contains(m, want) {
					t.Errorf("log lacks %q:\n%s", want, m)
				}
				return
			}
			if exists(shared) {
				t.Error("ui-edge2 unused for 31 days left")
			}
			if want := "删掉了旧版管理器共用的 Edge 配置 " + shared; !strings.Contains(m, want) {
				t.Errorf("log lacks %q:\n%s", want, m)
			}
		})
	}
	// unused for 31 days but an Edge holds the lockfile: skipped, deleted once it lets go
	appData := testutil.TempDir(t)
	shared := filepath.Join(appData, oldSharedEdgeProfile)
	fakeOldProfile(t, shared)
	release := holdOpen(t, filepath.Join(shared, "lockfile"), true)
	setAge(t, shared, month)
	var logs logLines
	removeOldEdgeProfiles(appData, testutil.TempDir(t), logs.logger())
	requireOldProfile(t, shared)
	if m := logs.text(); !strings.Contains(m, "旧版管理器的 Edge 配置 "+shared+" 还在用") {
		t.Errorf("log: %s", m)
	}
	release()
	setAge(t, shared, month)
	removeOldEdgeProfiles(appData, testutil.TempDir(t), logs.logger())
	if exists(shared) || exists(shared+".deleting") {
		t.Errorf("after Edge exited: %v, being deleted %v", exists(shared), exists(shared+".deleting"))
	}
}

// rootProfile makes appData\ui-edge2-<key of rootDir> like an Edge profile, with the root file when marked, last
// changed age ago.
func rootProfile(t *testing.T, appData, rootDir string, marked bool, age time.Duration) string {
	t.Helper()
	dir := edgeProfileDirIn(appData, rootDir)
	fakeOldProfile(t, dir)
	if marked {
		if err := markEdgeProfile(dir, rootDir); err != nil {
			t.Fatal(err)
		}
	}
	setAge(t, dir, age)
	return dir
}

// webviewProfile is rootProfile for the WebView2 data directory (ui-wv2-<key>).
func webviewProfile(t *testing.T, appData, rootDir string, marked bool, age time.Duration) string {
	t.Helper()
	dir := filepath.Join(appData, rootWebviewProfilePrefix+host.ManagerRootKey(rootDir))
	fakeOldProfile(t, dir)
	if marked {
		if err := markEdgeProfile(dir, rootDir); err != nil {
			t.Fatal(err)
		}
	}
	setAge(t, dir, age)
	return dir
}

// setAge sets the change time of dir, its Local State and root file to age ago.
func setAge(t *testing.T, dir string, age time.Duration) {
	t.Helper()
	when := time.Now().Add(-age)
	for _, p := range []string{filepath.Join(dir, "Local State"), filepath.Join(dir, edgeProfileRootFile), dir} {
		if err := os.Chtimes(p, when, when); err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
	}
}

// A profile goes only when its root file names a root that is gone and Edge has not used it for 30 days; everything
// else stays whole.
func TestRemoveOrphanEdgeProfiles(t *testing.T) {
	appData, own := testutil.TempDir(t), testutil.TempDir(t)
	gone := func() string { return filepath.Join(testutil.TempDir(t), "gone") }
	month := orphanEdgeProfileAge + 24*time.Hour

	orphanRoot := gone()
	orphan := rootProfile(t, appData, orphanRoot, true, month)
	recentRoot := gone()
	recent := rootProfile(t, appData, recentRoot, true, orphanEdgeProfileAge-24*time.Hour)
	there := rootProfile(t, appData, testutil.TempDir(t), true, month)
	unmarked := rootProfile(t, appData, gone(), false, month)
	ownDir := rootProfile(t, appData, own, true, month)
	if err := os.RemoveAll(own); err != nil { // even with its root gone, this manager's own profile stays
		t.Fatal(err)
	}
	// the root file names another root than the folder name says
	mismatch := rootProfile(t, appData, gone(), false, 0)
	if err := os.WriteFile(filepath.Join(mismatch, edgeProfileRootFile), []byte(gone()), 0o644); err != nil {
		t.Fatal(err)
	}
	setAge(t, mismatch, month)
	// a relative root says nothing about whether the root is there
	relative := rootProfile(t, appData, gone(), false, 0)
	if err := os.WriteFile(filepath.Join(relative, edgeProfileRootFile), []byte(`gone\root`), 0o644); err != nil {
		t.Fatal(err)
	}
	setAge(t, relative, month)
	// in use: Edge holds the lockfile
	inUseRoot := gone()
	inUse := rootProfile(t, appData, inUseRoot, true, month)
	release := holdOpen(t, filepath.Join(inUse, "lockfile"), true)
	setAge(t, inUse, month)
	// not named exactly ui-edge2-<16 lower-case hex>, though with the root file of a gone root
	var oddNames []string
	for _, name := range []string{"ui-edge2-" + strings.Repeat("A", 16), "ui-edge2-" + strings.Repeat("a", 15),
		"ui-edge2-" + strings.Repeat("a", 17), "ui-edge3-" + strings.Repeat("a", 16), "x-ui-edge2-" + strings.Repeat("a", 16)} {
		dir := filepath.Join(appData, name)
		fakeOldProfile(t, dir)
		if err := os.WriteFile(filepath.Join(dir, edgeProfileRootFile), []byte(gone()), 0o644); err != nil {
			t.Fatal(err)
		}
		setAge(t, dir, month)
		oddNames = append(oddNames, dir)
	}
	// a deletion cut short
	trash := filepath.Join(appData, rootEdgeProfilePrefix+strings.Repeat("0", 16)+".deleting")
	fakeOldProfile(t, trash)
	// the WebView2 data directory has its own prefix and is cleaned up the same way
	orphanWebviewRoot := gone()
	orphanWebview := webviewProfile(t, appData, orphanWebviewRoot, true, month)
	ownWebview := webviewProfile(t, appData, own, true, month)
	trashWebview := filepath.Join(appData, rootWebviewProfilePrefix+strings.Repeat("1", 16)+".deleting")
	fakeOldProfile(t, trashWebview)

	var logs logLines
	removeOldEdgeProfiles(appData, own, logs.logger())
	if exists(orphan) || exists(orphan+".deleting") {
		t.Errorf("orphan profile left: %v, being deleted: %v", exists(orphan), exists(orphan+".deleting"))
	}
	if exists(orphanWebview) || exists(orphanWebview+".deleting") {
		t.Errorf("orphan webview profile left: %v, being deleted: %v", exists(orphanWebview), exists(orphanWebview+".deleting"))
	}
	if exists(trash) {
		t.Error("leftover .deleting not deleted")
	}
	if exists(trashWebview) {
		t.Error("leftover webview .deleting not deleted")
	}
	requireOldProfile(t, ownWebview)
	for _, dir := range append([]string{recent, there, unmarked, ownDir, mismatch, relative, inUse}, oddNames...) {
		requireOldProfile(t, dir)
		if exists(dir + ".deleting") {
			t.Errorf("%s renamed", dir)
		}
	}
	m := logs.text()
	for _, want := range []string{
		"删掉了已不在的根目录 " + orphanRoot + " 的 Edge 配置 " + orphan,
		"删掉了已不在的根目录 " + orphanWebviewRoot + " 的 Edge 配置 " + orphanWebview,
		"根目录 " + recentRoot + " 已不在，它的 Edge 配置 " + recent + " 30 天内还用过",
		"Edge 配置 " + unmarked + " 里没有可用的根目录记录",
		"Edge 配置 " + relative + " 里没有可用的根目录记录",
		"Edge 配置 " + mismatch + " 记的根目录",
		"已不在的根目录的 Edge 配置 " + inUse + " 还在用，下次打开时再删",
	} {
		if !strings.Contains(m, want) {
			t.Errorf("log lacks %q:\n%s", want, m)
		}
	}
	for _, dir := range append([]string{there, ownDir, ownWebview}, oddNames...) {
		if strings.Contains(m, dir) {
			t.Errorf("log mentions %s:\n%s", dir, m)
		}
	}
	// once Edge let go (deleting the lockfile changes the folder: back-date it again), the next start deletes it
	release()
	setAge(t, inUse, month)
	removeOldEdgeProfiles(appData, own, logs.logger())
	if exists(inUse) || exists(inUse+".deleting") {
		t.Errorf("after Edge exited: %v, being deleted %v", exists(inUse), exists(inUse+".deleting"))
	}
	requireOldProfile(t, recent)
}

// A junction named like a root profile is left alone, and so is what it points to.
func TestRemoveOrphanEdgeProfileNotPlainFolder(t *testing.T) {
	appData, rootDir := testutil.TempDir(t), filepath.Join(testutil.TempDir(t), "gone")
	target := filepath.Join(testutil.TempDir(t), "elsewhere")
	fakeOldProfile(t, target)
	if err := markEdgeProfile(target, rootDir); err != nil {
		t.Fatal(err)
	}
	setAge(t, target, orphanEdgeProfileAge+24*time.Hour)
	link := edgeProfileDirIn(appData, rootDir)
	if out, err := exec.Command("cmd", "/c", "mklink", "/J", link, target).CombinedOutput(); err != nil {
		t.Skipf("mklink /J: %v %s", err, out)
	}
	defer os.Remove(link)
	removeOldEdgeProfiles(appData, testutil.TempDir(t), logx.Nop())
	requireOldProfile(t, target)
	if !exists(link) {
		t.Error("junction removed")
	}
}

// The root file holds the absolute root and is written only when missing or different.
func TestMarkEdgeProfile(t *testing.T) {
	profile, rootDir := filepath.Join(testutil.TempDir(t), "p"), testutil.TempDir(t)
	if err := markEdgeProfile(profile, rootDir); err != nil {
		t.Fatal(err)
	}
	got, err := readEdgeProfileRoot(profile)
	if err != nil || got != rootDir {
		t.Fatalf("root file: %q, %v; want %q", got, err, rootDir)
	}
	p := filepath.Join(profile, edgeProfileRootFile)
	when := time.Now().Add(-time.Hour).Truncate(time.Second)
	if err := os.Chtimes(p, when, when); err != nil {
		t.Fatal(err)
	}
	if err := markEdgeProfile(profile, rootDir); err != nil {
		t.Fatal(err)
	}
	if st, err := os.Stat(p); err != nil || !st.ModTime().Equal(when) {
		t.Errorf("rewritten although unchanged: %v, %v", st.ModTime(), err)
	}
	other := testutil.TempDir(t)
	if err := markEdgeProfile(profile, other); err != nil {
		t.Fatal(err)
	}
	if got, _ := readEdgeProfileRoot(profile); got != other {
		t.Errorf("root file %q, want %q", got, other)
	}
}

// ui-edge that is not a plain folder (a junction someone made, a file) is left alone, and so is what it points to.
func TestRemoveOldEdgeProfileNotPlainFolder(t *testing.T) {
	appData, rootDir := testutil.TempDir(t), testutil.TempDir(t)
	target := filepath.Join(testutil.TempDir(t), "elsewhere")
	fakeOldProfile(t, target)
	old := filepath.Join(appData, oldEdgeProfile)
	if out, err := exec.Command("cmd", "/c", "mklink", "/J", old, target).CombinedOutput(); err != nil {
		t.Skipf("mklink /J: %v %s", err, out)
	}
	removeOldEdgeProfiles(appData, rootDir, logx.Nop())
	requireOldProfile(t, target)
	if !exists(old) {
		t.Error("junction removed")
	}
	if err := os.Remove(old); err != nil { // the junction only
		t.Fatal(err)
	}
	if err := os.WriteFile(old, []byte("file"), 0o644); err != nil {
		t.Fatal(err)
	}
	removeOldEdgeProfiles(appData, rootDir, logx.Nop())
	if b, err := os.ReadFile(old); err != nil || string(b) != "file" {
		t.Errorf("file ui-edge touched: %q, %v", b, err)
	}
	// nor a junction in place of the folder being deleted
	trash := old + ".deleting"
	if out, err := exec.Command("cmd", "/c", "mklink", "/J", trash, target).CombinedOutput(); err != nil {
		t.Fatalf("mklink /J: %v %s", err, out)
	}
	removeOldEdgeProfiles(appData, rootDir, logx.Nop())
	requireOldProfile(t, target)
	if !exists(trash) {
		t.Error("junction ui-edge.deleting removed")
	}
	os.Remove(trash)
}

// The deletion runs after the window opened and never holds the manager up: Run opens the window and exits as usual
// while it is still stuck.
func TestRunOpensWindowDespiteOldProfile(t *testing.T) {
	r, err := root.New(testutil.TempDir(t))
	if err != nil {
		t.Fatal(err)
	}
	f := newFake()
	var launched atomic.Bool
	removing := make(chan bool, 2) // whether the window was open when the deletion started
	stuck := make(chan struct{})
	defer close(stuck)
	done := make(chan error, 1)
	go func() {
		done <- Run(context.Background(), Options{Root: r, OpenWindow: true, IdleExit: 100 * time.Millisecond,
			token:      testToken,
			newBackend: func(l *logx.Logger) backend { return fakeBackend{f, l} },
			launch: func(string) (*Window, error) {
				time.Sleep(200 * time.Millisecond) // a deletion started before this would run meanwhile
				launched.Store(true)
				return &Window{Started: time.Now()}, nil
			},
			removeOld: func(*logx.Logger) {
				removing <- launched.Load()
				<-stuck
			},
		})
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("Run did not exit while the deletion was stuck")
	}
	if !launched.Load() {
		t.Error("no window opened")
	}
	select {
	case open := <-removing:
		if !open {
			t.Error("deletion started before the window opened")
		}
	case <-time.After(5 * time.Second):
		t.Error("old profile never deleted")
	}
	if len(removing) > 0 {
		t.Error("deletion started more than once")
	}
}
