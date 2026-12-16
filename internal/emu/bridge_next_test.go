package emu

import (
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"

	"modavd/internal/avd"
	"modavd/internal/engine"
	"modavd/internal/errs"
	"modavd/internal/host"
	"modavd/internal/instsettings"
	"modavd/internal/root"
)

func nextBridgeTestSettings(t *testing.T, guest string, env map[string]string) *instsettings.Settings {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(instsettings.Path(dir), []byte("[guest]\n"+guest), 0600); err != nil {
		t.Fatal(err)
	}
	settings, warnings := instsettings.Load(dir, func(key string) string { return env[key] })
	if len(warnings) != 0 {
		t.Fatal(warnings)
	}
	return &settings
}

func TestStartBridgeUsesInstanceSnapshot(t *testing.T) {
	r, err := root.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	m := &Manager{Root: r}
	if err := os.MkdirAll(avd.Dir(r, 3), 0o755); err != nil {
		t.Fatal(err)
	}
	write := func(path, text string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(avd.IniPath(r, 3), "avd.ini.encoding=UTF-8\n")
	write(avd.ConfigPath(r, 3), "image.sysdir.1=system-images/android-37.0/google_apis_playstore/x86_64/\n")
	const next = `{"instances":{"3":{"engine":"next","bridge":true}}}`
	const classicOff = `{"instances":{"3":{"bridge":false}}}`
	for _, tc := range []struct {
		name, before, after string
		want                bool
	}{
		{"Next then unreadable", next, "{", false},
		{"Next then classic", next, "{}", false},
		{"unknown engine", `{"instances":{"3":{"engine":"future"}}}`, "{}", false},
		{"unreadable at discovery", "{", "{}", false},
		{"classic opt-out", classicOff, "{}", false},
		{"classic default", "{}", classicOff, !root.CurrentPlatform().Linux()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			write(r.MetadataPath(), tc.before)
			inst, err := m.instance(3)
			if err != nil {
				t.Fatal(err)
			}
			write(r.MetadataPath(), tc.after)
			wanted := startBridgeWanted(inst, StartOptions{})
			if wanted != tc.want {
				t.Fatalf("bridge for %q = %v, want %v", inst.Engine, wanted, tc.want)
			}
			if startBridgeWanted(inst, StartOptions{NoBridge: true}) || startBridgeWanted(inst, StartOptions{watchQemu: &host.Process{}}) {
				t.Fatal("NoBridge or boot watch requested the bridge")
			}
			if tc.before != next {
				return
			}
			if !inst.NextPlay() {
				t.Fatal("expected a Next Play instance")
			}
			// A list that exceeds the boot budget must not reject an ordinary Next start.
			var names []string
			for i := 0; i < 10; i++ {
				names = append(names, fmt.Sprintf("org.p%d", i)+strings.Repeat("x", 100))
			}
			s := nextBridgeTestSettings(t, "", map[string]string{instsettings.NDKDirectChainEnv: strings.Join(names, ",")})
			s.NextKernelSU = "on"
			if _, err := nextBridgeBootArgs(s); errs.CodeOf(err) != errs.InvalidArgument {
				t.Fatalf("expected an over-budget list, got %v", err)
			}
			base := []string{"-ramdisk", "rd.img"}
			p := launchPlan{engine: inst.Engine, args: slices.Clone(base)}
			if err := p.addNextBridgeBootArgs(inst, wanted, s); err != nil || !slices.Equal(p.args, base) {
				t.Fatalf("disabled bridge changed launch: %q, %v", p.args, err)
			}
		})
	}
}

func TestNextBridgeLaunchArgs(t *testing.T) {
	longName := "org." + strings.Repeat("x", 100)
	s := nextBridgeTestSettings(t, "bridge_games = [\"com.first\", \"com.first\", \"com.second\"]\n"+
		"ndk_fast_sigsegv = [\"com.ignored\"]\nndk_direct_chain = [\"org.chain\"]\n",
		map[string]string{instsettings.NDKFastSigsegvEnv: longName})
	play := &avd.Instance{Engine: engine.Next, Name: "mas_3", Config: avd.NewIni()}
	play.Config.Set("image.sysdir.1", "system-images/android-37.0/google_apis_playstore/x86_64/")
	base, err := launchArgsFor(engine.Next, play, 20030, 6144, launchOptions{gpuMode: "host", nextRamdisk: "rd.img"})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"-append-userspace-opt", "androidboot.modavd.bridge.games=com.first,com.second",
		"-append-userspace-opt", "androidboot.modavd.bridge.nosigsegv=" + longName,
		"-append-userspace-opt", "androidboot.modavd.bridge.chain=org.chain",
	}
	for _, tail := range [][]string{nil, {"-qemu", "-device", "balloon"}} {
		p := launchPlan{engine: engine.Next, args: append(slices.Clone(base), tail...)}
		err := p.addNextBridgeBootArgs(play, true, s)
		expected := append(append(slices.Clone(base), want...), tail...)
		if err != nil || !slices.Equal(p.args, expected) {
			t.Fatalf("args = %q, want %q, %v", p.args, expected, err)
		}
	}
}

func TestNextBridgeSkipped(t *testing.T) {
	for _, tc := range []struct {
		name   string
		kind   engine.Kind
		tag    string
		wanted bool
		ksu    string
		args   []string
	}{
		{"disabled", engine.Next, "google_apis_playstore", false, "on", []string{"-ramdisk", "rd.img"}},
		{"stock", engine.Next, "google_apis_playstore", true, "off", []string{"-ramdisk", "rd.img"}},
		{"no ramdisk", engine.Next, "google_apis_playstore", true, "on", []string{"-no-window"}},
		{"QEMU-only ramdisk", engine.Next, "google_apis_playstore", true, "on", []string{"-qemu", "-ramdisk", "rd.img"}},
		{"legacy", engine.Next, "google_apis", true, "on", []string{"-ramdisk", "rd.img"}},
		{"classic", engine.Classic, "google_apis_playstore", true, "on", []string{"-ramdisk", "rd.img"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inst := &avd.Instance{Engine: tc.kind, Config: avd.NewIni()}
			inst.Config.Set("image.sysdir.1", "system-images/android-37.0/"+tc.tag+"/x86_64/")
			s := instsettings.Defaults()
			s.NextKernelSU = tc.ksu
			p := launchPlan{engine: tc.kind, args: slices.Clone(tc.args)}
			if err := p.addNextBridgeBootArgs(inst, tc.wanted, &s); err != nil || !slices.Equal(p.args, tc.args) {
				t.Fatalf("args = %q, want unchanged %q, %v", p.args, tc.args, err)
			}
		})
	}
}

func TestNextBridgeEmptyAndAuto(t *testing.T) {
	defaults := instsettings.Defaults()
	explicit := nextBridgeTestSettings(t, "bridge_games = []\nndk_fast_sigsegv = \"auto\"\nndk_direct_chain = [\"org.ignored\"]\n",
		map[string]string{instsettings.NDKDirectChainEnv: "0"})
	for _, s := range []*instsettings.Settings{&defaults, explicit} {
		got, err := nextBridgeBootArgs(s)
		want := []string{
			"-append-userspace-opt", "androidboot.modavd.bridge.games=0",
			"-append-userspace-opt", "androidboot.modavd.bridge.nosigsegv=0",
			"-append-userspace-opt", "androidboot.modavd.bridge.chain=0",
		}
		if err != nil || !slices.Equal(got, want) {
			t.Fatalf("empty or auto: %q, want %q, %v", got, want, err)
		}
	}
}

func TestNextBridgeInvalidTOMLListFallsBack(t *testing.T) {
	dir := t.TempDir()
	text := "[guest]\nbridge_games = [\"com.ok\"]\nndk_direct_chain = [\"not a package\"]\n"
	if err := os.WriteFile(instsettings.Path(dir), []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	s, warnings := instsettings.Load(dir, func(string) string { return "" })
	if len(warnings) != 1 || s.Source(instsettings.KeyNDKDirectChain) != instsettings.Auto {
		t.Fatalf("invalid TOML list did not warn and fall back: %v", warnings)
	}
	args, err := nextBridgeBootArgs(&s)
	if err != nil || len(args) != 6 || args[1] != nextBridgeBootPrefix+"games=com.ok" || args[5] != nextBridgeBootPrefix+"chain=0" {
		t.Fatalf("fallback: %q, %v", args, err)
	}
}

func TestNextBridgeBootListLimits(t *testing.T) {
	var names []string
	for i := 0; i < 9; i++ {
		names = append(names, fmt.Sprintf("a%02d.", i)+strings.Repeat("x", 108))
	}
	names[8] += "abcdefgh"
	csv := strings.Join(names, ",")
	if len(csv) != nextBridgeListBytes {
		t.Fatalf("test list has %d bytes", len(csv))
	}
	s := nextBridgeTestSettings(t, "", map[string]string{instsettings.NDKDirectChainEnv: csv})
	args, err := nextBridgeBootArgs(s)
	if err != nil || len(args) != 6 || args[5] != "androidboot.modavd.bridge.chain="+csv {
		t.Fatalf("limit: %q, %v", args, err)
	}
	// Corrupt the resolved list in memory, not the TOML input. Reject it as a unit without leaking its value.
	for _, bad := range []string{s.NDKDirectChain[8] + "x", "org.a,org.b", "org.a\nkey=1", "org.bad\"", "org.a b", "org.坏", "org.a=0"} {
		s.NDKDirectChain[8] = bad
		got, err := nextBridgeBootArgs(s)
		if got != nil || errs.CodeOf(err) != errs.InvalidArgument || strings.Contains(err.Error(), bad) || !strings.Contains(err.Error(), instsettings.KeyNDKDirectChain) {
			t.Fatalf("invalid list: %q, %v", got, err)
		}
	}
}
