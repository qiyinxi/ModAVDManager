package emu

import (
	"context"
	"os"
	"slices"
	"strings"
	"testing"

	"modavd/internal/avd"
	"modavd/internal/errs"
	"modavd/internal/instsettings"
	"modavd/internal/logx"
)

// The launch goes by the instance's modavd.toml (ModAVD/ModAVD#491): the default puts
// ANDROID_EMU_WHPX_KERNEL_IRQCHIP=2 into the emulator's environment, whpx_kernel_irqchip = "off" puts
// ANDROID_EMU_WHPX_KERNEL_IRQCHIP=0 into the emulator's environment and sync_io = false leaves out the two disk
// arguments; the variable set in modavd's own environment is inherited as it is and wins. Test root only.
func TestInstanceSettingsLaunchPlan(t *testing.T) {
	r, _ := portPlanRoot(t)
	m := New(r, logx.Nop())
	m.hostLanguage = func() (string, error) { return "en-US", nil }
	m.hostTimeZone = func() (string, error) { return "Asia/Shanghai", nil }
	t.Setenv(envSyncIO, "")
	t.Setenv(instsettings.IRQChipEnv, "")
	six := 6
	if _, err := m.Create(context.Background(), CreateRequest{filesOnly: true, Index: &six}); err != nil {
		t.Fatal(err)
	}
	inst, err := m.instance(6)
	if err != nil {
		t.Fatal(err)
	}
	plan := func() (*launchPlan, []string) {
		t.Helper()
		s, _ := instsettings.Load(inst.Dir, os.Getenv)
		p, err := m.launchPlanFor(context.Background(), inst, s, 3072, false)
		if errs.CodeOf(err) == errs.Busy {
			t.Skipf("ports of instance 6 in use on this machine: %v", err)
		}
		if err != nil {
			t.Fatal(err)
		}
		return p, m.emulatorEnv(6, r.ShaderCacheDir(), p.env...)
	}
	// the template: everything at its default
	p, env := plan()
	if !slices.Contains(p.args, "virtio-blk-pci.ioeventfd=off") {
		t.Errorf("default: no disk arguments: %v", p.args)
	}
	// auto: the local APIC goes to the hypervisor on Windows 10 too (ModAVD/ModAVD#487)
	if v, ok := lastEnv(env, instsettings.IRQChipEnv); !ok || v != "2" {
		t.Errorf("default: %q %v", v, ok)
	}

	writeTestFile(t, instsettings.Path(inst.Dir), "[emulator]\nwhpx_kernel_irqchip = \"off\"\nsync_io = false\n")
	p, env = plan()
	if slices.Contains(p.args, "virtio-blk-pci.ioeventfd=off") || strings.Contains(strings.Join(p.args, " "), "-acpitable") {
		t.Errorf("sync_io = false: %v", p.args)
	}
	if v, ok := lastEnv(env, instsettings.IRQChipEnv); !ok || v != "0" {
		t.Errorf("whpx_kernel_irqchip = off: %q %v", v, ok)
	}

	// the variable in modavd's environment: inherited, the file's value not added
	t.Setenv(instsettings.IRQChipEnv, "2")
	t.Setenv(envSyncIO, "on")
	p, env = plan()
	if slices.Contains(p.env, instsettings.IRQChipEnv+"=0") {
		t.Errorf("file value added over the variable: %v", p.env)
	}
	if v, ok := lastEnv(env, instsettings.IRQChipEnv); !ok || v != "2" {
		t.Errorf("inherited: %q %v", v, ok)
	}
	if !slices.Contains(p.args, "virtio-blk-pci.ioeventfd=off") {
		t.Errorf("%s=on over sync_io = false: %v", envSyncIO, p.args)
	}
}

// The instance's modavd.toml (ModAVD/ModAVD#491) goes with the instance: create writes the template, a clone gets
// the source's file as it is, a delete takes it along. All on a test root (opsTestManager), never the real one.
func TestInstanceSettingsFileFollowsInstance(t *testing.T) {
	m, _, src := cloneTestSetup(t)
	b, err := os.ReadFile(instsettings.Path(src.Dir))
	if err != nil || string(b) != string(instsettings.Template()) {
		t.Fatalf("create's template: %q, %v", b, err)
	}
	edited := "[guest]\ndownload_disk = false\n"
	writeTestFile(t, instsettings.Path(src.Dir), edited)
	files, _, err := m.clonePlan(context.Background(), src.Dir)
	if err != nil {
		t.Fatal(err)
	}
	planned := false
	for _, f := range files {
		planned = planned || strings.EqualFold(f.rel, instsettings.FileName)
	}
	if !planned {
		t.Fatalf("%s not in the clone plan: %+v", instsettings.FileName, files)
	}
	// the clone takes the first index whose ports are free on this computer, not always 1
	res, err := m.Clone(context.Background(), 0, CloneRequest{Title: "副本"})
	if err != nil {
		t.Fatal(err)
	}
	dst := res.Instance.Index
	if b, err := os.ReadFile(instsettings.Path(avd.Dir(m.Root, dst))); err != nil || string(b) != edited {
		t.Fatalf("clone's file: %q, %v", b, err)
	}
	if _, err := m.Delete(context.Background(), dst); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(instsettings.Path(avd.Dir(m.Root, dst))); !os.IsNotExist(err) {
		t.Fatalf("left after delete: %v", err)
	}
	if b, _ := os.ReadFile(instsettings.Path(src.Dir)); string(b) != edited {
		t.Fatalf("source changed: %q", b)
	}
}
