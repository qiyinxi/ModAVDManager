package root

import (
	"path/filepath"
	"testing"
)

func TestImageProfilesKeepExistingDefaultAndExposeAPI37(t *testing.T) {
	profiles := ImageProfiles()
	if len(profiles) == 0 {
		t.Skip("unsupported host")
	}
	defaultProfile := DefaultImageProfile()
	if profiles[0] != defaultProfile {
		t.Fatalf("default profile %+v differs from first profile %+v", defaultProfile, profiles[0])
	}
	if defaultProfile.Engine != EngineClassic {
		t.Fatalf("default engine = %q", defaultProfile.Engine)
	}
	if CurrentPlatform().MirrorOS == "macos" {
		if len(profiles) != 1 {
			t.Fatalf("macOS profiles = %+v", profiles)
		}
		return
	}
	api37, ok := ImageProfileByID(ImageClassicAPI37)
	if !ok {
		t.Fatal("API 37 profile is not available on x86_64 host")
	}
	if api37.TargetAPI != "android-37" || api37.MinMemoryMB != 4096 || api37.MinEmulatorVersion != "37.2.11" ||
		api37.SystemImageRevision != "8" || api37.ArchiveURL != "sys-img/google_apis/x86_64-37.0_r08.zip" ||
		api37.ArchiveSize != 2143899425 || api37.ArchiveSHA1 != "a266cfbcf4d6c769b166c0af4d68eff0e4f4a5e3" || api37.GuestPageSizeKB != 4 {
		t.Fatalf("API 37 profile %+v", api37)
	}
	if got, ok := ImageProfileForSystemDir(api37.SystemImageDir + string(filepath.Separator)); !ok || got.ID != api37.ID {
		t.Fatalf("lookup by system dir got %+v, %v", got, ok)
	}
}
