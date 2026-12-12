package components

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"modavd/internal/download"
	"modavd/internal/errs"
	"modavd/internal/kernelsu"
	"modavd/internal/root"
	"modavd/internal/testutil"
)

func makeSyntheticLKM(vermagic string) []byte {
	return testutil.KernelSUTestModule("kernelsu", vermagic, false)
}

func ksuTestHash(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func withKernelSUTestProfile(t *testing.T) (kernelsu.Profile, map[string][]byte) {
	t.Helper()
	filesData := map[string][]byte{
		"kernelsu.ko":        makeSyntheticLKM("6.1.23-android14-4-00257-g7e35917775b8-ab9964412 SMP preempt mod_unload modversions"),
		"ksuinit":            []byte("ksuinit-binary-payload-v331"),
		"ksud":               []byte("ksud-binary-payload-v331-longer"),
		"KernelSU.apk":       []byte("kernelsu-manager-apk-payload-v331-even-longer"),
		"meta-overlayfs.zip": []byte("meta-overlayfs-zip-payload-v131-unique-size-12345"),
	}
	prof := kernelsu.Profile{
		Version:       "3.3.1",
		KernelRelease: "6.1.23-android14-4-00257-g7e35917775b8-ab9964412",
		KernelVersion: "6.1.23",
		Files: []kernelsu.File{
			{Name: "kernelsu.ko", Aliases: []string{"kernelsu.ko", "a14-api34-6.1_kernelsu-v3.3.1_kernelsu.ko"}, IsLKM: true, Size: int64(len(filesData["kernelsu.ko"])), SHA256: ksuTestHash(string(filesData["kernelsu.ko"]))},
			{Name: "ksuinit", Aliases: []string{"ksuinit", "ksuinit-x86_64"}, Size: int64(len(filesData["ksuinit"])), SHA256: ksuTestHash(string(filesData["ksuinit"]))},
			{Name: "ksud", Aliases: []string{"ksud", "ksud-x86_64-linux-android"}, Size: int64(len(filesData["ksud"])), SHA256: ksuTestHash(string(filesData["ksud"]))},
			{Name: "KernelSU.apk", Aliases: []string{"KernelSU.apk", "KernelSU_v3.3.1_32680-release.apk"}, Size: int64(len(filesData["KernelSU.apk"])), SHA256: ksuTestHash(string(filesData["KernelSU.apk"]))},
			{Name: "meta-overlayfs.zip", Aliases: []string{"meta-overlayfs.zip", "meta-overlayfs-13100-1.3.1.zip"}, Size: int64(len(filesData["meta-overlayfs.zip"])), SHA256: ksuTestHash(string(filesData["meta-overlayfs.zip"]))},
		},
	}
	oldProf := kernelSUProfile
	t.Cleanup(func() { kernelSUProfile = oldProf })
	kernelSUProfile = func() kernelsu.Profile { return prof }
	return prof, filesData
}

func TestImportKernelSUAndState(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("KernelSU import is Windows-only")
	}
	_, data := withKernelSUTestProfile(t)
	dir := testutil.TempDir(t)
	if err := os.MkdirAll(filepath.Join(dir, "sdk", "emulator"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "sdk", "emulator", root.CurrentPlatform().Emulator), []byte("emu"), 0o644); err != nil {
		t.Fatal(err)
	}
	r, err := root.New(dir)
	if err != nil {
		t.Fatal(err)
	}

	if st := KernelSUState(r); st.Ready {
		t.Fatalf("expected not ready initially: %+v", st)
	}

	// Put upstream-named files in a source folder.
	srcDir := t.TempDir()
	names := map[string]string{
		"kernelsu.ko":        "a14-api34-6.1_kernelsu-v3.3.1_kernelsu.ko",
		"ksuinit":            "ksuinit-x86_64",
		"ksud":               "ksud-x86_64-linux-android",
		"KernelSU.apk":       "KernelSU_v3.3.1_32680-release.apk",
		"meta-overlayfs.zip": "meta-overlayfs-13100-1.3.1.zip",
	}
	for canon, alias := range names {
		if err := os.WriteFile(filepath.Join(srcDir, alias), data[canon], 0o644); err != nil {
			t.Fatal(err)
		}
	}

	importFiles, err := KernelSUImportFiles([]string{srcDir})
	if err != nil {
		t.Fatalf("KernelSUImportFiles: %v", err)
	}
	if len(importFiles) != 5 {
		t.Fatalf("expected 5 import files, got %d", len(importFiles))
	}

	res, err := ImportKernelSU(context.Background(), r, importFiles, Options{})
	if err != nil {
		t.Fatalf("ImportKernelSU: %v", err)
	}
	if res.Skipped || !res.Status.Ready || res.From != KernelSUFromImport || res.Status.Source != KernelSUFromImport ||
		res.Status.LKMVerification != KernelSUVerifiedOfficial || res.Status.LKMSHA256 != ksuTestHash(string(data["kernelsu.ko"])) ||
		res.Status.Version != "3.3.1" {
		t.Fatalf("unexpected import result: %+v", res)
	}
	if !strings.HasPrefix(res.Status.LKMVerMagic, "6.1.23-") {
		t.Fatalf("unexpected vermagic: %q", res.Status.LKMVerMagic)
	}

	// Re-importing the exact same files skips cleanly.
	res2, err := ImportKernelSU(context.Background(), r, importFiles, Options{})
	if err != nil {
		t.Fatalf("second ImportKernelSU: %v", err)
	}
	if !res2.Skipped {
		t.Fatalf("expected second import to skip, got %+v", res2)
	}

	// Older releases used import for both acquisition methods. Repairing another file
	// must preserve the unknown origin while keeping the LKM verified.
	propsPath := filepath.Join(res.Status.Dir, "source.properties")
	props, err := os.ReadFile(propsPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(propsPath, []byte(strings.Replace(string(props), kernelSULKMSourceKey, kernelSULegacySourceKey, 1)), 0o644); err != nil {
		t.Fatal(err)
	}
	if st := KernelSUState(r); !st.Ready || st.Source != "" || st.LKMVerification != KernelSUVerifiedOfficial {
		t.Fatalf("legacy import source was treated as known: %+v", st)
	}
	if err := os.Remove(filepath.Join(res.Status.Dir, "ksud")); err != nil {
		t.Fatal(err)
	}
	repaired, err := ImportKernelSU(context.Background(), r, []ImportFile{{Path: filepath.Join(srcDir, names["ksud"])}}, Options{})
	if err != nil || !repaired.Status.Ready || repaired.Status.Source != "" || repaired.Status.LKMVerification != KernelSUVerifiedOfficial {
		t.Fatalf("repair assigned a source to the retained legacy module: %+v, %v", repaired, err)
	}

	// Mismatched vermagic LKM (e.g. generic 6.1.166) is rejected before changing anything.
	badKo := filepath.Join(t.TempDir(), "lkm-x86_64-android14-6.1_kernelsu.ko")
	if err := os.WriteFile(badKo, makeSyntheticLKM("6.1.166-android14-11 SMP"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err = ImportKernelSU(context.Background(), r, []ImportFile{{Path: badKo}}, Options{})
	if errs.CodeOf(err) != errs.ComponentsRejected {
		t.Fatalf("expected ComponentsRejected for wrong vermagic, got %v", err)
	}

	custom := append(append([]byte(nil), data["kernelsu.ko"]...), 1)
	customPath := filepath.Join(t.TempDir(), "kernelsu.ko")
	if err := os.WriteFile(customPath, custom, 0o644); err != nil {
		t.Fatal(err)
	}
	customSHA := ksuTestHash(string(custom))
	res, err = ImportKernelSU(context.Background(), r, []ImportFile{{Path: customPath}}, Options{KernelSULKMSHA256: customSHA})
	if err != nil || !res.Status.Ready || res.Status.Source != KernelSUFromImport ||
		res.Status.LKMVerification != KernelSUVerifiedTrusted || res.Status.LKMSHA256 != customSHA {
		t.Fatalf("expected a trusted custom module: %+v, %v", res, err)
	}

	if err := os.WriteFile(filepath.Join(res.Status.Dir, "kernelsu.ko"), data["kernelsu.ko"], 0o644); err != nil {
		t.Fatal(err)
	}
	if st := KernelSUState(r); st.Ready || st.LKMVerification != "" || st.LKMSHA256 != "" {
		t.Fatalf("module with a mismatched recorded digest appeared verified: %+v", st)
	}
}

// TestKernelSULKMAdvice: a refused kernelsu.ko from the command line names --lkm-sha256; from the manager's page,
// which cannot pass it, it says whether the official module is out (the 下载 button, or not yet) and gives the whole
// command for a self-built one.
func TestKernelSULKMAdvice(t *testing.T) {
	profile, _ := withKernelSUTestProfile(t)
	ko := filepath.Join(t.TempDir(), "kernelsu.ko")
	if err := os.WriteFile(ko, makeSyntheticLKM(profile.KernelRelease+" SMP preempt mod_unload modversions custom"), 0o644); err != nil {
		t.Fatal(err)
	}
	unpublished := profile
	unpublished.Files = append([]kernelsu.File(nil), profile.Files...)
	unpublished.Files[0].Size, unpublished.Files[0].SHA256 = 0, ""
	published := profile
	published.Files = append([]kernelsu.File(nil), profile.Files...)
	for i := range published.Files {
		published.Files[i].DownloadURL = "https://github.com/example/project/releases/download/v1/" + published.Files[i].Name
	}
	for _, c := range []struct {
		name      string
		profile   kernelsu.Profile
		fromPage  bool
		want, not []string
	}{
		{"command line", unpublished, false, []string{"--lkm-sha256"}, []string{"点「下载…」"}},
		{"page, not published", unpublished, true, []string{"尚未发布", "modavd components import-ksu", "--lkm-sha256"}, []string{"点「下载…」"}},
		{"page, published", published, true, []string{"点「下载…」", "modavd components import-ksu"}, []string{"尚未发布"}},
	} {
		_, err := classifyKernelSUImport([]ImportFile{{Path: ko}}, c.profile, c.profile.KernelRelease, "", c.fromPage)
		if errs.CodeOf(err) != errs.ComponentsRejected {
			t.Fatalf("%s: want the module refused, got %v", c.name, err)
		}
		advice := errs.As(err).Advice
		for _, w := range c.want {
			if !strings.Contains(advice, w) {
				t.Errorf("%s: advice %q lacks %q", c.name, advice, w)
			}
		}
		for _, n := range c.not {
			if strings.Contains(advice, n) {
				t.Errorf("%s: advice %q should not say %q", c.name, advice, n)
			}
		}
	}
}

// TestOfficialKernelSUProfilePinned: the built-in profile pins the official kernelsu.ko (size and SHA-256), so the
// official module can be downloaded and the manager offers KernelSU.
func TestOfficialKernelSUProfilePinned(t *testing.T) {
	profile := kernelsu.CurrentProfile()
	if !kernelSUDownloadReady(profile) {
		t.Fatalf("the built-in KernelSU profile is not downloadable: %+v", profile.Files)
	}
	lkm := profile.Files[0]
	if !lkm.IsLKM || lkm.Size != kernelsu.OfficialLKMSize || lkm.SHA256 != kernelsu.OfficialLKMSHA256 ||
		lkm.DownloadURL != kernelsu.OfficialLKMDownloadURL {
		t.Fatalf("official LKM pin: %+v", lkm)
	}
}

// TestOfficialKernelSURefusesOtherLKM: with the pin, a kernelsu.ko that is not the official one (here one built for
// the right kernel) is refused as not matching the pin; the command line says --lkm-sha256 trusts a self-built one,
// the page points at its download button and the command, and --lkm-sha256 with the module's digest takes it.
func TestOfficialKernelSURefusesOtherLKM(t *testing.T) {
	profile := kernelsu.CurrentProfile()
	data := makeSyntheticLKM(profile.KernelRelease + " SMP preempt mod_unload modversions")
	ko := filepath.Join(t.TempDir(), "kernelsu.ko")
	if err := os.WriteFile(ko, data, 0o644); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name     string
		fromPage bool
		want     []string
	}{
		{"command line", false, []string{"--lkm-sha256"}},
		{"page", true, []string{"点「下载…」", "modavd components import-ksu", "--lkm-sha256"}},
	} {
		_, err := classifyKernelSUImport([]ImportFile{{Path: ko}}, profile, profile.KernelRelease, "", c.fromPage)
		if errs.CodeOf(err) != errs.ComponentsRejected {
			t.Fatalf("%s: want the module refused, got %v", c.name, err)
		}
		e := errs.As(err)
		if !strings.Contains(e.Message, "固定") {
			t.Errorf("%s: message %q should say it does not match the pin", c.name, e.Message)
		}
		if strings.Contains(e.Advice, "尚未发布") {
			t.Errorf("%s: advice %q still says the module is unreleased", c.name, e.Advice)
		}
		for _, w := range c.want {
			if !strings.Contains(e.Advice, w) {
				t.Errorf("%s: advice %q lacks %q", c.name, e.Advice, w)
			}
		}
	}
	sum := sha256.Sum256(data)
	if _, err := classifyKernelSUImport([]ImportFile{{Path: ko}}, profile, profile.KernelRelease, hex.EncodeToString(sum[:]), false); err != nil {
		t.Fatalf("--lkm-sha256 should trust the self-built module: %v", err)
	}
}

// TestFetchKernelSUOfficialChecksPin: with the built-in profile the root offers the download, fetch asks for the
// official kernelsu.ko at its pinned size, and a download that is not that file is refused (no network: a stub).
func TestFetchKernelSUOfficialChecksPin(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("KernelSU import is Windows-only")
	}
	dir := testutil.TempDir(t)
	bin := filepath.Join(dir, "sdk", "emulator", root.CurrentPlatform().Emulator)
	if err := os.MkdirAll(filepath.Dir(bin), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bin, []byte("emulator"), 0o644); err != nil {
		t.Fatal(err)
	}
	r, err := root.New(dir)
	if err != nil {
		t.Fatal(err)
	}
	st := KernelSUState(r)
	if !st.DownloadAvailable || st.Ready || st.Files[0].DownloadURL != kernelsu.OfficialLKMDownloadURL {
		t.Fatalf("state with the built-in profile: %+v", st)
	}
	old := kernelSUDownloadFile
	t.Cleanup(func() { kernelSUDownloadFile = old })
	var asked []download.FileOptions
	kernelSUDownloadFile = func(_ context.Context, _ *download.Client, opts download.FileOptions) error {
		asked = append(asked, opts)
		return os.WriteFile(opts.Path, make([]byte, opts.Size), 0o644) // the right size, not the official content
	}
	_, err = FetchKernelSU(context.Background(), r, Options{})
	if errs.CodeOf(err) != errs.ComponentsRejected || !strings.Contains(errs.As(err).Message, "kernelsu.ko") {
		t.Fatalf("a download that is not the official module: %v", err)
	}
	if len(asked) != 1 || asked[0].URL != kernelsu.OfficialLKMDownloadURL || asked[0].Size != kernelsu.OfficialLKMSize {
		t.Fatalf("downloads %+v", asked)
	}
	if KernelSUState(r).Ready {
		t.Fatal("a refused download should leave KernelSU not ready")
	}
}

func TestFetchKernelSURequiresMatchingDownloads(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("KernelSU import is Windows-only")
	}
	profile, data := withKernelSUTestProfile(t)
	dir := testutil.TempDir(t)
	bin := filepath.Join(dir, "sdk", "emulator", root.CurrentPlatform().Emulator)
	if err := os.MkdirAll(filepath.Dir(bin), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bin, []byte("emulator"), 0644); err != nil {
		t.Fatal(err)
	}
	r, err := root.New(dir)
	if err != nil {
		t.Fatal(err)
	}
	old := kernelSUDownloadFile
	t.Cleanup(func() { kernelSUDownloadFile = old })
	calls := 0
	tamper := true
	kernelSUDownloadFile = func(_ context.Context, _ *download.Client, opts download.FileOptions) error {
		calls++
		content := data[filepath.Base(opts.Path)]
		if tamper {
			content = append([]byte(nil), content...)
			content[0] ^= 1
		}
		return os.WriteFile(opts.Path, content, 0644)
	}
	ctx := context.Background()
	if _, err := FetchKernelSU(ctx, r, Options{}); errs.CodeOf(err) != errs.NotReady || calls != 0 {
		t.Fatalf("unpublished module: %v, downloads %d", err, calls)
	} else if e := errs.As(err); !strings.Contains(e.Message, "尚未发布") ||
		!strings.Contains(e.Advice, "components import-ksu") || !strings.Contains(e.Advice, "--lkm-sha256") {
		t.Fatalf("unpublished module: the error should say so and how to import a self-built one: %q / %q", e.Message, e.Advice)
	}
	for i := range profile.Files {
		profile.Files[i].DownloadURL = "https://github.com/example/project/releases/download/v1/" + profile.Files[i].Name
	}
	kernelSUProfile = func() kernelsu.Profile { return profile }
	if _, err := FetchKernelSU(ctx, r, Options{}); errs.CodeOf(err) != errs.ComponentsRejected || calls != 1 {
		t.Fatalf("bad digest: %v, downloads %d", err, calls)
	}
	tamper = false
	got, err := FetchKernelSU(ctx, r, Options{})
	if err != nil || !got.Status.Ready || !got.Status.DownloadAvailable || calls != 6 ||
		got.From != KernelSUFromDownload || got.Status.Source != KernelSUFromDownload ||
		got.Status.LKMVerification != KernelSUVerifiedOfficial {
		t.Fatalf("fetch: %+v, %v, downloads %d", got, err, calls)
	}
	got, err = FetchKernelSU(ctx, r, Options{})
	if err != nil || !got.Skipped || calls != 6 || got.From != KernelSUFromDownload || got.Status.Source != KernelSUFromDownload {
		t.Fatalf("second fetch: %+v, %v, downloads %d", got, err, calls)
	}

	propsPath := filepath.Join(got.Status.Dir, "source.properties")
	props, err := os.ReadFile(propsPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(propsPath, []byte(strings.Replace(string(props), kernelSULKMSourceKey, kernelSULegacySourceKey, 1)), 0o644); err != nil {
		t.Fatal(err)
	}
	if st := KernelSUState(r); !st.Ready || st.Source != KernelSUFromDownload || st.LKMVerification != KernelSUVerifiedOfficial {
		t.Fatalf("lost explicit download source from older Manager: %+v", st)
	}
}
