package ksu

import (
	"context"
	"encoding/binary"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"modavd/internal/adb"
	"modavd/internal/avd"
	"modavd/internal/engine"
	"modavd/internal/errs"
	"modavd/internal/instsettings"
	"modavd/internal/logx"
	"modavd/internal/root"
)

func stockPlayInstance(t *testing.T) *avd.Instance {
	t.Helper()
	in := &avd.Instance{Dir: t.TempDir(), Engine: engine.Next, Config: avd.NewIni()}
	in.Config.Set("image.sysdir.1", "system-images/android-37.0/google_apis_playstore/x86_64/")
	return in
}

func TestStockDigitalisSelection(t *testing.T) {
	for _, tc := range []struct {
		name, config    string
		want, automatic bool
	}{
		{"default", "", true, true},
		{"auto", "next_kernelsu = 'auto'\nnext_translator = 'auto'", true, true},
		{"kernel on", "next_kernelsu = 'on'", true, true},
		{"pin", "next_translator = 'digitalis'", true, false},
		{"pin with auto", "next_translator = 'digitalis'\nnext_kernelsu = 'auto'", true, false},
		{"off", "next_kernelsu = 'off'", false, false},
		{"pin with off", "next_translator = 'digitalis'\nnext_kernelsu = 'off'", false, false},
		{"google", "next_kernelsu = 'on'\nnext_translator = 'google'", false, false},
		{"bad kernel", "next_kernelsu = 'maybe'", false, false},
		{"bad translator", "next_translator = 'gogle'", false, false},
		{"broken file", "next_kernelsu = 'on'\n[broken", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := stockPlayInstance(t)
			if tc.config != "" {
				if err := os.WriteFile(instsettings.Path(in.Dir), []byte("[guest]\n"+tc.config+"\n"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			s, _ := instsettings.Load(in.Dir, nil)
			want := StockModules{Digitalis: tc.want, autoDigitalis: tc.automatic}
			if got := SelectStockModules(in, s); got != want || got.Any() != tc.want || got.DigitalisDigest() != "" {
				t.Fatalf("modules = %+v, want %+v without a verified digest", got, want)
			}
		})
	}
	in := stockPlayInstance(t)
	in.Config.Set("modavd.deviceProfile", "xiaomi-14")
	s := instsettings.Defaults()
	if got := SelectStockModules(in, s); !got.Digitalis || got.Profile {
		t.Fatalf("automatic translation also enabled a profile: %+v", got)
	}
	in.NextBridge = "restore-stock"
	if SelectStockModules(in, s).Any() {
		t.Fatal("execution bridge conflict")
	}
	in.NextBridge = ""
	in.Config.Set("abi.type", "arm64-v8a")
	if SelectStockModules(in, s).Any() {
		t.Fatal("wrong ABI")
	}
	in.Config.Set("abi.type", "x86_64")
	for _, image := range []string{"android-36/google_apis_playstore/x86_64/", "android-37.0/google_apis/x86_64/"} {
		in.Config.Set("image.sysdir.1", image)
		if SelectStockModules(in, s).Any() {
			t.Fatal(image)
		}
	}
	if !strings.Contains(string(instsettings.Template(engine.Next)), "next_translator") ||
		strings.Contains(string(instsettings.Template(engine.Classic)), "next_translator") {
		t.Fatal("wrong translator template")
	}
}

func TestStockDigitalisReleaseTrust(t *testing.T) {
	r := &root.Root{Dir: t.TempDir()}
	check := func(want string) {
		t.Helper()
		if got := digitalisRelease(r, PlayDigitalisDir(r.EngineEmulatorDir()), linuxDigitalis125, true); got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
	}
	check("1.2.5")
	if got := digitalisRelease(r, PlayDigitalisDir(r.EngineEmulatorDir()), linuxDigitalis125, false); got != "custom" {
		t.Fatal("the Windows loader accepted a standalone Linux release")
	}
	for _, test := range []struct{ manifest, want string }{
		{`{}`, "1.2.5"},
		{`{"components":{}}`, "1.2.5"},
		{`{"components":`, "custom"},
		{`{"components":true}`, "custom"},
		{`{"components":{"digitalis":{}}}`, "custom"},
		{`{"components":{"digitalis":{"version":"1.2.6","files":{"sdk/emulator/engine-next/digitalis/SHA256SUMS":{"size":1,"sha256":"` + strings.Repeat("0", 64) + `"}}}}}`, "custom"},
	} {
		if err := os.WriteFile(r.ManifestPath(), []byte(test.manifest), 0600); err != nil {
			t.Fatal(err)
		}
		check(test.want)
	}
}

func TestLinuxPackageGuestFiles(t *testing.T) {
	r, local, d := playTestComponent(t)
	if r.NextGuestDir() != r.EngineEmulatorDir() {
		t.Fatal("standalone install ignored SDK")
	}
	managed := filepath.Join(r.Dir, root.LinuxGuestDir)
	bundled := PlayDigitalisDir(managed)
	if err := os.CopyFS(bundled, os.DirFS(local)); err != nil {
		t.Fatal(err)
	}
	if r.NextGuestDir() != managed {
		t.Fatal("package did not select managed components")
	}
	m := SelectStockModules(stockPlayInstance(t), instsettings.Defaults())
	if got := digitalisRelease(r, bundled, linuxDigitalis125, true); got != "custom" {
		t.Fatal("accepted an undeclared package component")
	}
	writeTranslatorManifest(t, r, d.Digest)
	if _, err := m.CheckDigitalis(r); err == nil {
		t.Fatal("accepted a manifest entry for the SDK path")
	}
	data, err := os.ReadFile(r.ManifestPath())
	if err != nil {
		t.Fatal(err)
	}
	manifest := strings.ReplaceAll(string(data), "sdk/emulator/engine-next/", root.LinuxGuestDir+"/")
	if err := os.WriteFile(r.ManifestPath(), []byte(manifest), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(local, digitalisLibrary), []byte("local"), 0600); err != nil {
		t.Fatal(err)
	}
	if got, err := m.CheckDigitalis(r); err != nil || got != d.Digest {
		t.Fatalf("auto did not use packaged Digitalis: %s, %v", got, err)
	}
	m.autoDigitalis = false
	if _, err := m.CheckDigitalis(r); err == nil {
		t.Fatal("ignored the explicit SDK override")
	}
	if err := os.RemoveAll(local); err != nil {
		t.Fatal(err)
	}
	if _, err := m.CheckDigitalis(r); err != nil {
		t.Fatal("explicit setting without SDK override", err)
	}
	m.autoDigitalis = true
	if err := os.Remove(filepath.Join(bundled, digitalisLibrary)); err != nil {
		t.Fatal(err)
	}
	if _, err := m.CheckDigitalis(r); err == nil {
		t.Fatal("incomplete bundle")
	}
}

func TestStockDigitalisPreflight(t *testing.T) {
	in := stockPlayInstance(t)
	r, dir, d := playTestComponent(t)
	s := Service{Root: r}
	auto := instsettings.Defaults()
	checkGoogle := func() {
		t.Helper()
		m, ramdisk, err := s.PlanStockModules(in, auto)
		if err != nil || m.Any() || m.DigitalisDigest() != "" || ramdisk != "" {
			t.Fatalf("wanted stock launch, got %+v ramdisk=%q err=%v", m, ramdisk, err)
		}
	}
	m := SelectStockModules(in, auto)
	if _, err := m.CheckDigitalis(r); err == nil {
		t.Fatal("selected an untrusted local build")
	}
	if err := os.WriteFile(instsettings.Path(in.Dir), []byte("[guest]\nnext_translator='digitalis'\n"), 0600); err != nil {
		t.Fatal(err)
	}
	pin, _ := instsettings.Load(in.Dir, nil)
	custom := SelectStockModules(in, pin)
	if got, err := custom.CheckDigitalis(r); err != nil || got != d.Digest {
		t.Fatal(got, err)
	}
	writeTranslatorManifest(t, r, strings.Repeat("1", 64))
	if _, err := m.CheckDigitalis(r); err == nil {
		t.Fatal("accepted a package with another digest")
	}
	writeTranslatorManifest(t, r, d.Digest)
	if _, err := m.CheckDigitalis(r); err != nil || m.DigitalisDigest() != d.Digest {
		t.Fatal(m, err)
	}
	checkGoogle() // Verified Digitalis, but no KernelSU.
	if err := os.WriteFile(filepath.Join(dir, digitalisLibrary), []byte("broken"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := m.CheckDigitalis(r); err == nil || m.DigitalisDigest() != "" {
		t.Fatal("kept a stale digest after a failed check")
	}
	checkGoogle()
	if _, _, err := s.PlanStockModules(in, pin); errs.CodeOf(err) != errs.NotReady {
		t.Fatalf("explicit choice: %v", err)
	}
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	checkGoogle()
	in.Config.Set("modavd.deviceProfile", "xiaomi-14")
	if err := os.WriteFile(instsettings.Path(in.Dir), []byte("[guest]\nnext_kernelsu='on'\n"), 0600); err != nil {
		t.Fatal(err)
	}
	on, _ := instsettings.Load(in.Dir, nil)
	if _, _, err := s.PlanStockModules(in, on); err == nil {
		t.Fatal("hid the profile's KernelSU error")
	}
}

// writeStockKernel puts an image kernel in place that says which KernelSU module it needs.
func writeStockKernel(t *testing.T, r *root.Root) {
	t.Helper()
	kernel := filepath.Join(r.RuntimeSDK(), root.NextSystemImageTarget(), "kernel-ranchu")
	if err := os.MkdirAll(filepath.Dir(kernel), 0700); err != nil {
		t.Fatal(err)
	}
	header := make([]byte, 0x300)
	copy(header[0x202:], "HdrS")
	binary.LittleEndian.PutUint16(header[0x20e:], 0x40)
	copy(header[0x240:], "6.12.1-android16-test")
	if err := os.WriteFile(kernel, header, 0600); err != nil {
		t.Fatal(err)
	}
}

func TestStockDigitalisGuestFallback(t *testing.T) {
	in := stockPlayInstance(t)
	r, _, d := playTestComponent(t)
	writeTranslatorManifest(t, r, d.Digest)
	writeStockKernel(t, r)
	m := SelectStockModules(in, instsettings.Defaults())
	if _, err := m.CheckDigitalis(r); err != nil {
		t.Fatal(err)
	}
	module := "versionCode=1\n" + d.Digest + "  payload/SHA256SUMS\n"
	for _, tc := range []struct {
		name, probe               string
		active, restarted, pinned bool
		reason, code              string
	}{
		{"verified", module, true, false, false, "", ""},
		{"pending", NextPendingMarker + "\n" + module, false, false, false, digitalisRestartReason, ""},
		{"still pending", NextPendingMarker + "\n" + module, false, true, false, StockFallbackReason, ""},
		{"unverified", module, false, true, false, StockFallbackReason, ""},
		{"disabled", module + "disabled\n", false, false, false, StockFallbackReason, ""},
		{"explicit failure", module, false, true, true, "", errs.LaunchFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setup := m
			setup.Restarted = tc.restarted
			setup.autoDigitalis = !tc.pinned
			service := Service{Root: r, LinkerIO: func(context.Context, *avd.Instance) *LinkerIO {
				return &LinkerIO{GuestIO: GuestIO{Shell: func(cmd string, _ time.Duration) adb.Result {
					switch cmd {
					case stockModuleProbe(digitalisSuffix):
						return adb.Result{Out: "installed\n" + tc.probe}
					case digitalisCheck:
						if tc.active {
							return adb.Result{Out: d.library + "  lib\n" + d.runner + "  bin"}
						}
						return adb.Result{Code: 1}
					}
					t.Fatal(cmd)
					return adb.Result{}
				}}}
			}}
			reason, err := service.PrepareStockModules(t.Context(), in, setup)
			if reason != tc.reason || (err == nil) != (tc.code == "") || err != nil && errs.CodeOf(err) != tc.code {
				t.Fatalf("reason %q err=%v", reason, err)
			}
		})
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if reason, err := (Service{Root: r}).PrepareStockModules(ctx, in, m); reason != "" || errs.CodeOf(err) != errs.Canceled {
		t.Fatal(reason, err)
	}
}

func TestStockKernelSUWithIBT(t *testing.T) {
	r, _, d := playTestComponent(t)
	writeTranslatorManifest(t, r, d.Digest)
	writeStockKernel(t, r)
	profile, dir, err := (Service{Root: r}).NextKernelSU()
	if err != nil {
		t.Fatal(err)
	}
	if !profile.CrashesWithIBT() {
		t.Skip("the pinned KernelSU module runs with IBT")
	}
	old := guestIBT
	t.Cleanup(func() { guestIBT = old })
	for _, tc := range []struct {
		name, config string
		ibt          bool
		kvm          error
		load         bool   // KernelSU is still wanted: without its files here, that is NextRamdisk's error
		warn         string // what the warning must contain, "" for none about IBT
	}{
		{"auto", "", true, nil, false, "本次不加载 KernelSU"},
		{"auto written out", "next_kernelsu = 'auto'", true, nil, false, "本次不加载 KernelSU"},
		{"pinned translator", "next_translator = 'digitalis'", true, nil, false, "本次不加载 KernelSU"},
		{"on", "next_kernelsu = 'on'", true, nil, true, "按 next_kernelsu = \"on\" 加载"},
		{"off", "next_kernelsu = 'off'", true, nil, false, ""},
		{"no IBT", "", false, nil, true, ""},
		{"KVM does not answer", "", false, os.ErrPermission, true, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			guestIBT = func() (bool, error) { return tc.ibt, tc.kvm }
			in := stockPlayInstance(t)
			if err := os.WriteFile(instsettings.Path(in.Dir), []byte("[guest]\n"+tc.config+"\n"), 0600); err != nil {
				t.Fatal(err)
			}
			settings, _ := instsettings.Load(in.Dir, nil)
			var said []string
			s := Service{Root: r, Log: logx.New(func(level logx.Level, msg string) {
				if level == logx.Warn {
					said = append(said, msg)
				}
			})}
			m, ramdisk, err := s.PlanStockModules(in, settings)
			if ramdisk != "" || !tc.load && (m.Any() || err != nil) {
				t.Fatalf("modules %+v ramdisk %q error %v", m, ramdisk, err)
			}
			warned := strings.Join(said, "\n")
			// Loading was tried: the missing files are reported, as an error or as the automatic fallback.
			if tried := err != nil || strings.Contains(warned, "KernelSU 启动文件"); tried != tc.load {
				t.Errorf("tried to load = %v, want %v (%v, %q)", tried, tc.load, err, warned)
			}
			if tc.warn == "" && strings.Contains(warned, "IBT") || !strings.Contains(warned, tc.warn) {
				t.Errorf("warnings %q, want %q", warned, tc.warn)
			}
		})
	}
	if _, err := os.Stat(dir); err == nil {
		t.Fatal("the test component carries KernelSU files")
	}
}
