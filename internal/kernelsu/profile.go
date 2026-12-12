package kernelsu

import (
	"archive/zip"
	"bufio"
	"fmt"
	"io"
	"regexp"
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
	OfficialLKMDownloadURL = "https://github.com/ModAVD/ModAVDKernelSU/releases/download/v0.49.0/a14-api34-6.1_kernelsu-v3.3.1_kernelsu.ko"
)

// File describes one file stored in <sdk>\kernelsu.
// When SHA256 is non-empty, both Size and SHA256 are pinned (exact match required).
// An LKM without a published SHA-256 requires an explicitly trusted digest at import.
type File struct {
	Name        string   // canonical name inside <sdk>\kernelsu
	Aliases     []string // upstream release filenames accepted during directory/file import
	Size        int64    // pinned byte size when SHA256 != ""
	SHA256      string   // pinned lowercase SHA-256 hex, or "" for kernel-matched LKM
	IsLKM       bool     // true for kernelsu.ko
	DownloadURL string   // official upstream download URL when available
}

// Profile is the KernelSU component manifest for one host/guest target.
type Profile struct {
	Version       string
	KernelSHA256  string // SHA-256 of the stock bzImage
	KernelRelease string // expected kernel-ranchu release string on the stock system image
	KernelVersion string // expected vermagic prefix (e.g. "6.1.23")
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
			DownloadURL: "https://github.com/tiann/KernelSU/releases/download/v3.3.1/ksuinit-x86_64",
		},
		{
			Name:        "ksud",
			Aliases:     []string{"ksud", "ksud-x86_64-linux-android"},
			Size:        5804528,
			SHA256:      "5324a1e8f2f3c74dc69624c4cd973fb9bc1d5da3614a2f2e694583f73bd13cbd",
			DownloadURL: "https://github.com/tiann/KernelSU/releases/download/v3.3.1/ksud-x86_64-linux-android",
		},
		{
			Name:        "KernelSU.apk",
			Aliases:     []string{"KernelSU.apk", "KernelSU_v3.3.1_32680-release.apk"},
			Size:        13637206,
			SHA256:      "b4a059ace71de2fa65cc7f12b1c58d55fc23ab25e057ee4230ce779742abe450",
			DownloadURL: "https://github.com/tiann/KernelSU/releases/download/v3.3.1/KernelSU_v3.3.1_32680-release.apk",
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
