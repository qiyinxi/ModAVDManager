package root

import (
	"strings"
)

// EngineKind identifies the emulator process family that owns an image profile.
// The next-generation engine is described here before its launch process is wired in.
type EngineKind string

const (
	EngineClassic EngineKind = "classic"
	EngineNextGen EngineKind = "next-gen"
)

const (
	ImageClassicAPI34 = "classic-api34"
	ImageClassicAPI35 = "classic-api35"
	ImageClassicAPI37 = "classic-api37"
)

// ImageProfile is the guest image and engine contract used when an AVD is created.
// SystemImageDir uses the host's path separator. MinMemoryMB and MinEmulatorVersion
// are compatibility gates for the API 37 bring-up and are intentionally explicit.
type ImageProfile struct {
	ID                  string
	Engine              EngineKind
	TargetAPI           string
	GuestABI            string
	GuestArch           string
	SystemImageDir      string
	SystemImageName     string
	SystemImageRevision string
	ArchiveURL          string
	ArchiveSize         int64
	ArchiveSHA1         string
	GuestPageSizeKB     int
	MinMemoryMB         int
	MinEmulatorVersion  string
}

// ImageProfiles returns the profiles supported by the current host. The first
// profile is the existing default and remains unchanged for old callers.
func ImageProfiles() []ImageProfile {
	p := CurrentPlatform()
	if !p.Supported() {
		return nil
	}
	profiles := []ImageProfile{{
		ID:              ImageClassicAPI34,
		Engine:          EngineClassic,
		TargetAPI:       "android-34",
		GuestABI:        p.GuestABI,
		GuestArch:       p.GuestArch,
		SystemImageDir:  p.SystemImageDir,
		SystemImageName: p.SystemImageName,
	}}
	if p.MirrorOS == "macos" {
		profiles[0].ID = ImageClassicAPI35
		profiles[0].TargetAPI = "android-35"
		return profiles
	}
	profiles = append(profiles, ImageProfile{
		ID:                  ImageClassicAPI37,
		Engine:              EngineClassic,
		TargetAPI:           "android-37",
		GuestABI:            "x86_64",
		GuestArch:           "x86_64",
		SystemImageDir:      imageDir("system-images/android-37.0/google_apis/x86_64"),
		SystemImageName:     "系统镜像 Android 17 Google APIs x86_64（实验）",
		SystemImageRevision: "8",
		ArchiveURL:          "sys-img/google_apis/x86_64-37.0_r08.zip",
		ArchiveSize:         2143899425,
		ArchiveSHA1:         "a266cfbcf4d6c769b166c0af4d68eff0e4f4a5e3",
		GuestPageSizeKB:     4,
		MinMemoryMB:         4096,
		MinEmulatorVersion:  "37.2.11",
	})
	return profiles
}

// DefaultImageProfile is the profile used when a caller does not select one.
func DefaultImageProfile() ImageProfile {
	profiles := ImageProfiles()
	if len(profiles) == 0 {
		return ImageProfile{}
	}
	return profiles[0]
}

// ImageProfileByID resolves an explicit profile. An empty ID means the host default.
func ImageProfileByID(id string) (ImageProfile, bool) {
	if id == "" {
		p := DefaultImageProfile()
		return p, p.ID != ""
	}
	for _, p := range ImageProfiles() {
		if p.ID == id {
			return p, true
		}
	}
	return ImageProfile{}, false
}

// ImageProfileForSystemDir identifies a profile from image.sysdir.1. Unknown
// directories return false so old or externally created AVDs remain readable.
func ImageProfileForSystemDir(dir string) (ImageProfile, bool) {
	want := normalizeImageDir(dir)
	for _, p := range ImageProfiles() {
		if normalizeImageDir(p.SystemImageDir) == want {
			return p, true
		}
	}
	return ImageProfile{}, false
}

func imageDir(s string) string {
	if CurrentPlatform().Windows() {
		return strings.ReplaceAll(s, "/", `\`)
	}
	return s
}

func normalizeImageDir(s string) string {
	s = strings.TrimSpace(strings.TrimRight(strings.ReplaceAll(s, `\`, "/"), "/"))
	return strings.ToLower(s)
}
