//go:build windows

package cli

import (
	"strings"
	"testing"

	"modavd/internal/avd"
	"modavd/internal/emu"
)

// TestSoundSet: set --sound always|window|off (and the old on) reaches the manager as Sound alone and comes back in
// JSON as the mode string, and for people (ModAVD/ModAVD#226, #373); info shows the mode.
func TestSoundSet(t *testing.T) {
	for value, mode := range map[string]avd.SoundMode{"always": avd.SoundAlways, "on": avd.SoundAlways, "ON": avd.SoundAlways,
		"window": avd.SoundWindow, "Window": avd.SoundWindow, "off": avd.SoundOff} {
		h := newHarness()
		h.fake.update = func(i int, req emu.UpdateRequest) (*emu.UpdateResult, error) {
			if i != 3 || req.Sound == nil || *req.Sound != mode || req.MemoryMB != nil || req.CPU != nil || req.Diagnostics != nil {
				t.Fatalf("request = %d/%+v", i, req)
			}
			in := sampleInstance(i)
			in.Config.Sound = mode
			return &emu.UpdateResult{Instance: in, Applied: map[string]any{"sound": string(mode)}}, nil
		}
		result := h.run(t, nil, "set", "3", "--sound", value, "--json")
		if result.code != 0 {
			t.Fatalf("%s: CLI = %d/%s", value, result.code, result.stdout)
		}
		data := envelope(t, result.stdout)["data"].(map[string]any)
		cfg := data["instance"].(map[string]any)["config"].(map[string]any)
		applied := data["applied"].(map[string]any)
		if cfg["sound"] != string(mode) || applied["sound"] != string(mode) {
			t.Fatalf("%s: JSON = %s", value, result.stdout)
		}
		want := map[avd.SoundMode]string{avd.SoundAlways: "声音 一直开启", avd.SoundWindow: "声音 只在带窗口时开启",
			avd.SoundOff: "声音 不开启"}[mode]
		human := h.run(t, nil, "set", "3", "--sound", value)
		if human.code != 0 || !strings.Contains(human.stdout, want) || strings.Count(human.stdout, "声音") != 1 {
			t.Fatalf("%s: human = %+v", value, human)
		}
	}
	for _, value := range []string{"true", "1", "maybe", ""} {
		h := newHarness()
		if result := h.run(t, nil, "set", "3", "--sound", value, "--json"); result.code != 2 || len(h.fake.callList()) != 0 {
			t.Fatalf("%q = %+v / %q", value, result, h.fake.callList())
		}
	}
	h := newHarness()
	in := sampleInstance(3)
	in.Config.Sound = avd.SoundWindow
	h.fake.info = func(int) (*emu.InstanceInfo, error) { return &in, nil }
	if result := h.run(t, nil, "info", "3"); !strings.Contains(result.stdout, "声音：只在带窗口时开启") {
		t.Fatalf("info: %s", result.stdout)
	}
	// the applied values of an older manager (sound alone) still read as the switch they were
	if parts := appliedParts(map[string]any{"sound": true}); len(parts) != 1 || parts[0] != "声音 开" {
		t.Fatalf("old applied: %q", parts)
	}
}
