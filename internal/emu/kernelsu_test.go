//go:build windows

package emu

import (
	"archive/zip"
	"context"
	"encoding/binary"
	"errors"

	"modavd/internal/root"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"modavd/internal/avd"
	"modavd/internal/errs"
	"modavd/internal/host"
	"modavd/internal/kernelsu"
)

type ksuTestHooks struct {
	readyErr   error
	running    bool
	calls      []string
	installed  []string
	removed    []string
	statusMods []KernelSUModule
	statusErr  error
	installErr error
	retainMeta bool
	patchErr   error
}

func (h *ksuTestHooks) install(t *testing.T) {
	t.Helper()
	oFind, oStart, oStop, oReady, oPatch := ksuFindQemu, ksuStart, ksuStop, ksuFilesReady, ksuPatchRamdisk
	oInst, oStat, oPurge, oModInst, oModRem, oCheck := ksuGuestInstall, ksuGuestStatus, ksuGuestPurge, ksuGuestModInst, ksuGuestModRem, ksuGuestDataCheck
	t.Cleanup(func() {
		ksuFindQemu, ksuStart, ksuStop, ksuFilesReady, ksuPatchRamdisk = oFind, oStart, oStop, oReady, oPatch
		ksuGuestInstall, ksuGuestStatus, ksuGuestPurge, ksuGuestModInst, ksuGuestModRem, ksuGuestDataCheck = oInst, oStat, oPurge, oModInst, oModRem, oCheck
	})

	ksuFilesReady = func(dir, wantKernel string) error {
		h.calls = append(h.calls, "ready")
		return h.readyErr
	}
	ksuPatchRamdisk = func(stock, ksuinit, ko, out string) error {
		h.calls = append(h.calls, "patch")
		if h.patchErr != nil {
			return h.patchErr
		}
		return os.WriteFile(out, []byte("patched-ramdisk"), 0o644)
	}
	ksuFindQemu = func(*Manager, int) (host.Process, bool, error) {
		if h.running {
			return host.Process{PID: 4242, Name: "qemu-system-x86_64-headless.exe"}, true, nil
		}
		return host.Process{}, false, nil
	}
	ksuStart = func(_ *Manager, _ context.Context, _ int, _ StartOptions) (*StartResult, error) {
		h.calls = append(h.calls, "start")
		return &StartResult{}, nil
	}
	ksuStop = func(_ *Manager, _ context.Context, _ int) ([]string, error) {
		h.calls = append(h.calls, "stop")
		return nil, nil
	}
	ksuGuestDataCheck = func(_ *Manager, _ context.Context, _ int) error {
		h.calls = append(h.calls, "check-ownership")
		return nil
	}
	ksuGuestInstall = func(_ *Manager, _ context.Context, _ int, _ string) error {
		h.calls = append(h.calls, "guest-install")
		return h.installErr
	}
	ksuGuestStatus = func(_ *Manager, _ context.Context, _ int) (string, []KernelSUModule, error) {
		h.calls = append(h.calls, "guest-status")
		if h.statusErr != nil {
			return "", nil, h.statusErr
		}
		return "32680", h.statusMods, nil
	}
	ksuGuestPurge = func(_ *Manager, _ context.Context, _ int, metaOnly bool) (bool, error) {
		if metaOnly {
			h.calls = append(h.calls, "guest-purge-meta-only")
		} else {
			h.calls = append(h.calls, "guest-purge")
		}
		return h.retainMeta, nil
	}
	ksuGuestModInst = func(_ *Manager, _ context.Context, _ int, localZip string) error {
		h.calls = append(h.calls, "mod-install:"+filepath.Base(localZip))
		h.installed = append(h.installed, filepath.Base(localZip))
		return nil
	}
	ksuGuestModRem = func(_ *Manager, _ context.Context, _ int, id string) error {
		h.calls = append(h.calls, "mod-remove:"+id)
		h.removed = append(h.removed, id)
		return nil
	}
}

func makeTestModuleZip(t *testing.T, dir, filename, prop string) string {
	t.Helper()
	p := filepath.Join(dir, filename)
	f, err := os.Create(p)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	w, err := zw.Create("module.prop")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte(prop)); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestKernelSUInstallUninstallAndLaunchArgs(t *testing.T) {
	m, i := setupKernelSUTestInstance(t)
	ctx := context.Background()
	h := &ksuTestHooks{
		statusMods: []KernelSUModule{{ID: "meta-overlayfs", Name: "Meta OverlayFS", Version: "1.3.1", Enabled: true}},
	}
	h.install(t)

	// No -ramdisk before install.
	if got := kernelSUTestLaunchArgs(t, m, i); len(got) != 0 {
		t.Fatalf("expected no launch args before install, got %v", got)
	}

	// Install on offline instance: patches ramdisk, boots 1, guest-install, cold reboots 2, verifies, stops.
	res, err := m.KernelSU(ctx, i, "install", false)
	if err != nil || !res.Installed || !res.RamdiskPatched || !res.Restarted || !res.Stopped {
		t.Fatalf("install failed: %+v %v", res, err)
	}
	wantCalls := []string{"ready", "ready", "ready", "patch", "start", "check-ownership", "stop", "start", "guest-install", "stop", "start", "guest-status", "stop"}
	if !slices.Equal(h.calls, wantCalls) {
		t.Fatalf("install calls = %v, want %v", h.calls, wantCalls)
	}

	// Launch args now pass -ramdisk pointing to avd\mas_<i>.avd\modavd-ramdisk.img.
	gotArgs := kernelSUTestLaunchArgs(t, m, i)
	wantRamdisk := filepath.Join(avd.Dir(m.Root, i), kernelSURamdiskName)
	if !slices.Equal(gotArgs, []string{"-ramdisk", wantRamdisk}) {
		t.Fatalf("launch args = %v, want [-ramdisk %s]", gotArgs, wantRamdisk)
	}

	// InstanceInfo reflects KernelSU: true.
	in, err := m.instance(i)
	if err != nil {
		t.Fatal(err)
	}
	if !m.instanceInfo(ctx, in, nil, nil).KernelSU {
		t.Fatal("InstanceInfo.KernelSU should be true after install")
	}

	// Uninstall removes ramdisk and clears metadata.
	h.calls = nil
	res, err = m.KernelSU(ctx, i, "uninstall", false)
	if err != nil || res.Installed || res.RamdiskPatched {
		t.Fatalf("uninstall failed: %+v %v", res, err)
	}
	if len(kernelSUTestLaunchArgs(t, m, i)) != 0 {
		t.Fatal("expected no -ramdisk after uninstall")
	}
	if m.instanceInfo(ctx, in, nil, nil).KernelSU {
		t.Fatal("InstanceInfo.KernelSU should be false after uninstall")
	}
}

func TestKernelSUModuleBatchOrderAndRemove(t *testing.T) {
	m, i := setupKernelSUTestInstance(t)
	ctx := context.Background()
	h := &ksuTestHooks{
		running: true,
		statusMods: []KernelSUModule{
			{ID: "rezygisk", Name: "ReZygisk", Version: "v1.0.0", Enabled: true},
			{ID: "zygisk_vector", Name: "Vector", Version: "v2.2", Enabled: true},
		},
	}
	h.install(t)

	// Mark KernelSU enabled on instance.
	if _, err := m.KernelSU(ctx, i, "install", false); err != nil {
		t.Fatal(err)
	}

	zdir := t.TempDir()
	vecZip := makeTestModuleZip(t, zdir, "Vector-v2.2.zip", "id=zygisk_vector\nname=Vector\nversion=v2.2\n")
	rezZip := makeTestModuleZip(t, zdir, "ReZygisk-v1.0.0.zip", "id=rezygisk\nname=ReZygisk\nversion=v1.0.0\n")

	// Pass Vector BEFORE ReZygisk: installer must sort ReZygisk first!
	res, err := m.KernelSUInstallModules(ctx, i, []string{vecZip, rezZip}, true)
	if err != nil {
		t.Fatalf("KernelSUInstallModules: %v", err)
	}
	if !res.Restarted || res.Stopped {
		t.Fatalf("unexpected flags: %+v", res)
	}
	if !slices.Equal(h.installed, []string{"ReZygisk-v1.0.0.zip", "Vector-v2.2.zip"}) {
		t.Fatalf("install order = %v, want ReZygisk before Vector", h.installed)
	}

	// Remove invalid module ID is rejected.
	if _, err := m.KernelSURemoveModule(ctx, i, "../bad id", true); errs.CodeOf(err) != errs.InvalidArgument {
		t.Fatalf("expected InvalidArgument, got %v", err)
	}
	rem, err := m.KernelSURemoveModule(ctx, i, "zygisk_vector", true)
	if err != nil || rem.ID != "zygisk_vector" || !slices.Equal(h.removed, []string{"zygisk_vector"}) {
		t.Fatalf("remove failed: %+v %v", rem, err)
	}
}

func TestParseKernelSUModuleList(t *testing.T) {
	raw := `warning: something
[
  {"id": "zygisk_vector", "name": "Vector", "version": "v2.2", "enabled": "true", "update": "false", "remove": "false"},
  {"id": "meta-overlayfs", "name": "Meta OverlayFS", "version": "1.3.1", "enabled": true, "metamodule": "1"}
]`
	mods, err := parseKernelSUModuleList(raw)
	if err != nil {
		t.Fatalf("parseKernelSUModuleList: %v", err)
	}
	if len(mods) != 2 || mods[0].ID != "meta-overlayfs" || !mods[0].Enabled || !mods[0].Metamodule || mods[1].ID != "zygisk_vector" || !mods[1].Enabled {
		t.Fatalf("unexpected modules: %+v", mods)
	}
	var _ = kernelsu.ComponentVersion
}

func setupKernelSUTestInstance(t *testing.T) (*Manager, int) {
	t.Helper()
	m, _ := opsTestManager(t)
	index := 0
	created, err := m.Create(context.Background(), CreateRequest{Index: &index, filesOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	kernel := make([]byte, 4096)
	copy(kernel[0x202:], "HdrS")
	binary.LittleEndian.PutUint16(kernel[0x20e:], 0x400)
	copy(kernel[0x600:], kernelsu.WindowsX64API34Profile.KernelRelease+"\x00")
	for path, data := range map[string][]byte{
		filepath.Join(m.Root.RuntimeSDK(), root.SystemImageDir, "kernel-ranchu"): kernel,
		filepath.Join(m.Root.RuntimeSDK(), root.SystemImageDir, "ramdisk.img"):   []byte("stock"),
		filepath.Join(m.kernelSUDir(), "ksuinit"):                                []byte("ksuinit"),
		filepath.Join(m.kernelSUDir(), "kernelsu.ko"):                            []byte("kernelsu.ko"),
	} {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"ksud", "KernelSU.apk", "meta-overlayfs.zip", "source.properties"} {
		if err := os.WriteFile(filepath.Join(m.kernelSUDir(), name), []byte(name), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return m, created.Index
}

func TestKernelSURestoresEarlierBootAndPreservesSourceOnFailure(t *testing.T) {
	m, i := setupKernelSUTestInstance(t)
	h := ksuTestHooks{running: true}
	h.install(t)
	path := kernelSURamdiskPath(m.Root, i)
	if err := os.WriteFile(path, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	var overrides []string
	ksuStart = func(_ *Manager, _ context.Context, _ int, options StartOptions) (*StartResult, error) {
		if (options.kernelSURamdisk != "") != options.NoBridge {
			t.Fatal("trial boots must defer bridge installation and its restart")
		}
		overrides = append(overrides, options.kernelSURamdisk)
		if len(overrides) == 2 {
			return nil, errs.New(errs.LaunchFailed, "second boot failed")
		}
		return &StartResult{}, nil
	}
	if _, err := m.KernelSU(context.Background(), i, "install", false); errs.CodeOf(err) != errs.LaunchFailed {
		t.Fatalf("install returned %v", err)
	}
	got, err := os.ReadFile(path)
	if err != nil || string(got) != "old" || len(overrides) != 3 || overrides[0] == "" || overrides[0] != overrides[1] || overrides[2] != "" {
		t.Fatalf("rollback: ramdisk %q, err %v, trial launches %v", got, err, overrides)
	}
}

func TestKernelSUPurgeRequiresOwnershipAndBootsStock(t *testing.T) {
	m, i := setupKernelSUTestInstance(t)
	var h ksuTestHooks
	h.install(t)
	ctx := context.Background()
	if _, err := m.KernelSU(ctx, i, "uninstall", true); errs.CodeOf(err) != errs.NotReady || len(h.calls) != 0 {
		t.Fatalf("unmanaged purge: %v, calls %v", err, h.calls)
	}
	if _, err := m.KernelSU(ctx, i, "install", false); err != nil {
		t.Fatal(err)
	}
	ramdisk := kernelSURamdiskPath(m.Root, i)
	ksuStart = func(m *Manager, _ context.Context, _ int, o StartOptions) (*StartResult, error) {
		if o.kernelSURamdisk != "" || len(kernelSUTestLaunchArgs(t, m, i)) != 0 {
			t.Fatalf("cleanup attempted to boot the patched ramdisk")
		}
		if _, err := os.Stat(ramdisk); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("ramdisk still present at purge boot: %v", err)
		}
		h.calls = append(h.calls, "stock-start")
		return &StartResult{}, nil
	}
	h.calls = nil
	h.retainMeta = true
	out, err := m.KernelSU(ctx, i, "uninstall", true)
	if err != nil || !out.Stopped || out.State != "partial" || kernelSUOwnsData(m.Root.InstanceMeta(i)) ||
		!kernelSUMetaPurgePending(m.Root.InstanceMeta(i)) || !slices.Equal(h.calls, []string{"stock-start", "guest-purge", "stop"}) {
		t.Fatalf("purge: %+v, %v, calls %v", out, err, h.calls)
	}
	if len(out.Warnings) != 1 || !strings.Contains(out.Warnings[0], "meta-overlayfs") {
		t.Fatalf("missing retention warning: %+v", out.Warnings)
	}
	if status, err := m.KernelSU(ctx, i, "status", false); err != nil || status.State != "partial" {
		t.Fatalf("pending purge status: %+v, %v", status, err)
	}

	h.calls = nil
	h.retainMeta = false
	out, err = m.KernelSU(ctx, i, "uninstall", true)
	if err != nil || !out.Stopped || out.State != "absent" || kernelSUHasGuestData(m.Root.InstanceMeta(i)) ||
		!slices.Equal(h.calls, []string{"stock-start", "guest-purge-meta-only", "stop"}) {
		t.Fatalf("purge retry: %+v, %v, calls %v", out, err, h.calls)
	}
}

func TestKernelSUKernelProbeNeedsLiveVersion(t *testing.T) {
	for _, text := range []string{"ksud 3.3.1 (uapi: 5)", "version: 0\nuapi_version: 0", "version: 32680\nuapi_version: 4"} {
		if _, ok := kernelSUProbeVersion(text); ok {
			t.Fatalf("accepted unavailable or incompatible kernel: %s", text)
		}
	}
	if version, ok := kernelSUProbeVersion("version: 32680\nuapi_version: 5\nlkm: true"); !ok || version != "32680" {
		t.Fatalf("live version not accepted: %q", version)
	}
}

func TestKernelSUPartialBatchReportsOnlySuccess(t *testing.T) {
	m, i := setupKernelSUTestInstance(t)
	h := ksuTestHooks{running: true}
	h.install(t)
	ctx := context.Background()
	if _, err := m.KernelSU(ctx, i, "install", false); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	first := makeTestModuleZip(t, dir, "first.zip", "id=first\n")
	second := makeTestModuleZip(t, dir, "second.zip", "id=second\n")
	ksuGuestModInst = func(_ *Manager, _ context.Context, _ int, path string) error {
		if path == second {
			return errs.New(errs.LaunchFailed, "second module failed")
		}
		return nil
	}
	res, err := m.KernelSUInstallModules(ctx, i, []string{first, second}, true)
	if errs.CodeOf(err) != errs.LaunchFailed || errs.DetailsOf(err)["kernelsu_written_modules"] != `["first"]` ||
		len(res.Installed) != 1 || res.Installed[0].ID != "first" || res.Restarted {
		t.Fatalf("partial batch: %+v, %v", res, err)
	}
}

func kernelSUTestLaunchArgs(t *testing.T, m *Manager, i int) []string {
	t.Helper()
	in, err := m.instance(i)
	if err != nil {
		t.Fatal(err)
	}
	return m.kernelSULaunchArgsFor(in)
}

func TestKernelSULaunchSkipsChangedRamdiskInputs(t *testing.T) {
	m, i := setupKernelSUTestInstance(t)
	var h ksuTestHooks
	h.install(t)
	if _, err := m.KernelSU(context.Background(), i, "install", false); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(m.kernelSUDir(), "ksuinit"), []byte("replacement"), 0644); err != nil {
		t.Fatal(err)
	}
	if args := kernelSUTestLaunchArgs(t, m, i); len(args) != 0 {
		t.Fatalf("expected stock ramdisk after an input changed, got %v", args)
	}
}

func TestKernelSUInstallDoesNotClaimExistingGuestData(t *testing.T) {
	m, i := setupKernelSUTestInstance(t)
	var h ksuTestHooks
	h.install(t)
	ksuGuestDataCheck = func(*Manager, context.Context, int) error { return errs.New(errs.NotReady, "existing unmanaged data") }
	if _, err := m.KernelSU(context.Background(), i, "install", false); errs.CodeOf(err) != errs.NotReady {
		t.Fatalf("existing data check: %v", err)
	}
	if kernelSUOwnsData(m.Root.InstanceMeta(i)) || slices.Contains(h.calls, "guest-install") {
		t.Fatalf("claimed existing guest data: %v", h.calls)
	}
}
