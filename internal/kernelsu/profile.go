package kernelsu

import (
	"archive/zip"
	"bufio"
	"crypto/sha256"
	"fmt"
	"io"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// ComponentVersion is the KernelSU release version pinned by the built-in component profile.
const (
	ComponentVersion  = "3.3.1"
	KernelVersionCode = "32680"
	KernelUAPIVersion = "5"
	// The official KernelSU LKM attached to the ModAVDKernelSU release below (its CI built it twice, byte-identical).
	OfficialLKMSize        = 259360
	OfficialLKMSHA256      = "c7d4b83f60cb7b0b873ab3b56624de45777620af9a1c66fe64fdbb18be7090f4"
	OfficialLKMDownloadURL = "https://github.com/ModAVD/ModAVDKernelSU/releases/download/v1.0.0/a14-api34-6.1_kernelsu-v3.3.1_kernelsu.ko"
)

// File describes one file in a KernelSU profile.
// When SHA256 is non-empty, both Size and SHA256 are pinned (exact match required).
// An LKM without a published SHA-256 requires an explicitly trusted digest at import.
type File struct {
	Name        string   // canonical name inside the profile directory
	Aliases     []string // upstream release filenames accepted during directory/file import
	Size        int64    // pinned byte size when SHA256 != ""
	SHA256      string   // pinned lowercase SHA-256 hex, or "" for kernel-matched LKM
	IsLKM       bool     // true for kernelsu.ko
	IsManager   bool     // optional manager app, never a boot dependency
	DownloadURL string   // official download URL; upstream files may be mirrored unchanged by ModAVD
}

// Profile is the KernelSU component manifest for one host/guest target.
type Profile struct {
	Version       string
	KernelSHA256  string // SHA-256 of the stock bzImage
	KernelRelease string // expected kernel-ranchu release string on the stock system image
	KernelVersion string // expected vermagic prefix (e.g. "6.1.23")
	KMI           string // Android GKI module family for the next engine
	Files         []File
}

// WindowsX64API34Profile is the KernelSU v3.3.1 profile for ModAVD's Windows Android 14 x86_64 r14 image.
var WindowsX64API34Profile = Profile{
	Version:       ComponentVersion,
	KernelRelease: "6.1.23-android14-4-00257-g7e35917775b8-ab9964412",
	KernelSHA256:  "b1e5cd842220175a4c07be9a2bcf5beb7b336794b00cf9b7b53abf35557b24df",
	KernelVersion: "6.1.23",
	Files: []File{
		{
			Name: "kernelsu.ko",
			Aliases: []string{
				"kernelsu.ko",
				"a14-api34-6.1_kernelsu-v3.3.1_kernelsu.ko",
			},
			IsLKM: true, Size: OfficialLKMSize, SHA256: OfficialLKMSHA256, DownloadURL: OfficialLKMDownloadURL,
		},
		{
			Name:        "ksuinit",
			Aliases:     []string{"ksuinit", "ksuinit-x86_64"},
			Size:        658968,
			SHA256:      "07df433255389dcf015dcec023aabee3d61df82055fa7eb4f66240f5d2c4a9c5",
			DownloadURL: "https://github.com/ModAVD/ModAVDKernelSU/releases/download/upstream-v3.3.1/ksuinit-x86_64",
		},
		{
			Name:        "ksud",
			Aliases:     []string{"ksud", "ksud-x86_64-linux-android"},
			Size:        5804528,
			SHA256:      "5324a1e8f2f3c74dc69624c4cd973fb9bc1d5da3614a2f2e694583f73bd13cbd",
			DownloadURL: "https://github.com/ModAVD/ModAVDKernelSU/releases/download/upstream-v3.3.1/ksud-x86_64-linux-android",
		},
		{
			Name:        "KernelSU.apk",
			Aliases:     []string{"KernelSU.apk", "KernelSU_v3.3.1_32680-release.apk"},
			Size:        13637206,
			SHA256:      "b4a059ace71de2fa65cc7f12b1c58d55fc23ab25e057ee4230ce779742abe450",
			DownloadURL: "https://github.com/ModAVD/ModAVDKernelSU/releases/download/upstream-v3.3.1/KernelSU_v3.3.1_32680-release.apk",
		},
		{
			Name:        "meta-overlayfs.zip",
			Aliases:     []string{"meta-overlayfs.zip", "meta-overlayfs-13100-1.3.1.zip"},
			Size:        451415,
			SHA256:      "279d85a6a35724dfcf8aa1137a9630c7e989e154b94543517c539ee70f9b8811",
			DownloadURL: "https://github.com/KernelSU-Modules-Repo/meta-overlayfs/releases/download/v1.3.1/meta-overlayfs-13100-1.3.1.zip",
		},
	},
}

// NextDir locates the bundled profile under the next engine's emulator directory.
func (p Profile) NextDir(engineDir string) string {
	return filepath.Join(engineDir, "kernelsu", p.Version, p.KMI)
}

// ibtCrashLKM is the kernelsu.ko of ModAVDKernelSU v1.0.0 for Android 17. It calls kernel functions the kernel itself
// never calls indirectly through pointers. A guest whose processor has Indirect Branch Tracking (IBT) refuses that: its
// kernel panics as soon as the module loads, on every boot (ModAVD/ModAVD#1045).
const ibtCrashLKM = "5b2d2d3fe24ae8e197029721ed75fc74bea59db92e1e8e0555ae785b48cbb9e0"

// CrashesWithIBT reports whether this profile's kernelsu.ko panics a guest with IBT. It goes by the pinned digest:
// pinning a later module is all it takes to have KernelSU loaded there again.
func (p Profile) CrashesWithIBT() bool {
	return slices.ContainsFunc(p.Files, func(f File) bool { return f.IsLKM && f.SHA256 == ibtCrashLKM })
}

// ReadVerified returns exactly the bytes checked against the bundled manifest.
func (p Profile) ReadVerified(dir, name string) ([]byte, error) {
	for _, file := range p.Files {
		if file.Name != name {
			continue
		}
		data, err := readBounded(filepath.Join(dir, name), file.Size)
		if err != nil {
			return nil, err
		}
		if int64(len(data)) == file.Size && fmt.Sprintf("%x", sha256.Sum256(data)) == file.SHA256 {
			return data, nil
		}
		break
	}
	return nil, fmt.Errorf("KernelSU 文件校验失败：%s", name)
}

// NextProfile selects an official x86_64 LKM by Android KMI. Patch level and
// build suffix vary between releases of the same GKI. Never guess a nearby KMI.
func NextProfile(release string) (Profile, error) {
	m := nextRelease.FindStringSubmatch(release)
	if m == nil || m[2]+"-"+m[1] != WindowsX64API37Profile.KMI {
		return Profile{}, fmt.Errorf("当前系统的内核版本 %s 暂无适配的 KernelSU 模块", release)
	}
	p := WindowsX64API37Profile
	p.KernelRelease = release
	p.Files = slices.Clone(p.Files)
	return p, nil
}

// NextManagerVersionCode is the versionCode of the API 37 manager.apk,
// not the Android 14 module's KernelVersionCode.
const NextManagerVersionCode = 32767

// nextURL preserves the upstream v3.3.2 filenames and digest pins in the organization mirror.
// Classic uses its separate v3.3.1 mirror; its pins remain distinct.
const nextURL = "https://github.com/ModAVD/ModAVDKernelSU/releases/download/upstream-v3.3.2/"

var WindowsX64API37Profile = Profile{Version: "3.3.2", KMI: "android16-6.12", Files: []File{
	{Name: "ksuinit", Size: 664344, SHA256: "4a5256b5207893dbc88be26fca0f53a41e7c19f029a636b791a049b65e24c764", DownloadURL: nextURL + "ksuinit-x86_64"},
	{Name: "kernelsu.ko", IsLKM: true, Size: 412752, SHA256: "5b2d2d3fe24ae8e197029721ed75fc74bea59db92e1e8e0555ae785b48cbb9e0", DownloadURL: "https://github.com/ModAVD/ModAVDKernelSU/releases/download/v1.0.0/a17-api37-6.12_kernelsu-v3.3.2_kernelsu.ko"},
	{Name: "ksud", Size: 6260232, SHA256: "efe250dcf0bd2db4b49dcc376bfed343f1a0116d047a8ec621ee782f5a5651c1", DownloadURL: nextURL + "ksud-x86_64-linux-android"},
	{Name: "manager.apk", IsManager: true, Size: 14877611, SHA256: "6ec8cf9be90b88328e9298702b43be42c1d12f8843c34dddf8de6bee38115790", DownloadURL: nextURL + "KernelSU_v3.3.2_32767-release.apk"},
}}

var nextRelease = regexp.MustCompile(`^([0-9]+\.[0-9]+)\.[0-9]+-(android[0-9]+)(-|$)`)

// CurrentProfile returns the KernelSU profile for this build target.
func CurrentProfile() Profile {
	return WindowsX64API34Profile
}

// KernelSU 3.3.1 validates module identifiers with this grammar.
var ModuleID = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9._-]+$`)

// ModuleArchiveMeta is the metadata read from a KernelSU module zip's module.prop before flashing.
type ModuleArchiveMeta struct {
	Path        string `json:"path"`
	ID          string `json:"id"`
	Name        string `json:"name"`
	Version     string `json:"version"`
	Author      string `json:"author"`
	Description string `json:"description"`
	Metamodule  bool   `json:"metamodule"`
	IsZygisk    bool   `json:"is_zygisk"`
}

// InspectModuleZip validates that zipPath is a readable KernelSU module archive containing module.prop
// with a non-empty module id.
func InspectModuleZip(zipPath string) (ModuleArchiveMeta, error) {
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		return ModuleArchiveMeta{}, fmt.Errorf("打不开模块压缩包: %w", err)
	}
	defer zr.Close()

	var propFile *zip.File
	for _, f := range zr.File {
		clean := strings.TrimPrefix(strings.ReplaceAll(f.Name, "\\", "/"), "./")
		if clean == "module.prop" {
			propFile = f
			break
		}
	}
	if propFile == nil {
		return ModuleArchiveMeta{}, fmt.Errorf("压缩包根目录缺少 module.prop，不是有效的 KernelSU 模块")
	}
	rc, err := propFile.Open()
	if err != nil {
		return ModuleArchiveMeta{}, fmt.Errorf("读不了 module.prop: %w", err)
	}
	defer rc.Close()

	props := parseModuleProps(io.LimitReader(rc, 64<<10))
	id := strings.TrimSpace(props["id"])
	if !ModuleID.MatchString(id) {
		return ModuleArchiveMeta{}, fmt.Errorf("module.prop 缺少有效的 id 字段")
	}
	meta := ModuleArchiveMeta{
		Path:        zipPath,
		ID:          id,
		Name:        strings.TrimSpace(props["name"]),
		Version:     strings.TrimSpace(props["version"]),
		Author:      strings.TrimSpace(props["author"]),
		Description: strings.TrimSpace(props["description"]),
		Metamodule:  strings.TrimSpace(props["metamodule"]) == "1",
	}
	lowID := strings.ToLower(id)
	lowName := strings.ToLower(meta.Name)
	meta.IsZygisk = lowID == "rezygisk" || lowID == "zygisksu" || strings.Contains(lowName, "rezygisk") || strings.Contains(lowName, "zygisk next")
	return meta, nil
}

// ModuleInstallOrder returns a sort priority so metamodules install before Zygisk providers,
// which install before Zygisk-dependent modules such as LSPosed/Vector.
func (m ModuleArchiveMeta) InstallPriority() int {
	if m.Metamodule {
		return 0
	}
	if m.IsZygisk {
		return 1
	}
	return 2
}

func parseModuleProps(r io.Reader) map[string]string {
	out := map[string]string{}
	sc := bufio.NewScanner(r)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		out[strings.TrimSpace(k)] = strings.TrimSpace(v)
	}
	return out
}
