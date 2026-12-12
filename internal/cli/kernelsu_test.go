//go:build windows

package cli

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"modavd/internal/components"
	"modavd/internal/emu"
	"modavd/internal/kernelsu"
	"modavd/internal/root"
)

func (f *fakeManager) KernelSU(ctx context.Context, i int, action string, purge bool) (*emu.KernelSUResult, error) {
	rec := "ksu " + itoa(i) + " " + action
	if purge {
		rec += " --purge"
	}
	f.record(rec)
	state := map[string]string{"install": "installed", "uninstall": "absent", "status": "installed"}[action]
	return &emu.KernelSUResult{
		Index:          i,
		Action:         action,
		State:          state,
		Installed:      state == "installed",
		Version:        "32680",
		RamdiskPatched: state == "installed",
		Modules:        []emu.KernelSUModule{{ID: "meta-overlayfs", Name: "Meta OverlayFS", Version: "1.3.1", Enabled: true}},
		Warnings:       []string{},
	}, nil
}

func (f *fakeManager) KernelSUModules(ctx context.Context, i int) ([]emu.KernelSUModule, error) {
	f.record("ksu " + itoa(i) + " modules")
	return []emu.KernelSUModule{
		{ID: "meta-overlayfs", Name: "Meta OverlayFS", Version: "1.3.1", Enabled: true},
		{ID: "rezygisk", Name: "ReZygisk", Version: "v1.0.0", Enabled: true},
	}, nil
}

func (f *fakeManager) KernelSUInstallModules(ctx context.Context, i int, zipPaths []string, restart bool) (*emu.KernelSUModuleInstallResult, error) {
	rec := "ksu " + itoa(i) + " module install " + strings.Join(zipPaths, ",")
	if !restart {
		rec += " --no-reboot"
	}
	f.record(rec)
	return &emu.KernelSUModuleInstallResult{
		Index:     i,
		Installed: []kernelsu.ModuleArchiveMeta{{ID: "rezygisk", Name: "ReZygisk", Version: "v1.0.0"}},
		Modules:   []emu.KernelSUModule{{ID: "rezygisk", Name: "ReZygisk", Version: "v1.0.0", Enabled: true}},
		Restarted: restart,
		Warnings:  []string{},
	}, nil
}

func (f *fakeManager) KernelSURemoveModule(ctx context.Context, i int, id string, restart bool) (*emu.KernelSUModuleRemoveResult, error) {
	rec := "ksu " + itoa(i) + " module remove " + id
	if !restart {
		rec += " --no-reboot"
	}
	f.record(rec)
	return &emu.KernelSUModuleRemoveResult{
		Index:     i,
		ID:        id,
		Modules:   []emu.KernelSUModule{},
		Restarted: restart,
		Warnings:  []string{},
	}, nil
}

func TestComponentsStatusAndImportKernelSU(t *testing.T) {
	r := componentsRoot(t)
	h := newHarness()
	h.useRoot(r)

	res := h.run(t, nil, "--json", "components", "status")
	data := envelope(t, res.stdout)["data"].(map[string]any)
	ks, ok := data["kernelsu"].(map[string]any)
	if res.code != 0 || !ok || ks["ready"] != false {
		t.Fatalf("exit %d, kernelsu %v", res.code, data["kernelsu"])
	}
	res = h.run(t, nil, "components")
	if !strings.Contains(res.stdout, "✗ KernelSU 未安装（可选") || !strings.Contains(res.stdout, "components fetch --kernelsu") {
		t.Fatalf("human status missing KernelSU line: %s", res.stdout)
	}

	// Hook importKernelSU
	old := importKernelSU
	t.Cleanup(func() { importKernelSU = old })
	var gotFiles []components.ImportFile
	importKernelSU = func(_ context.Context, rr *root.Root, files []components.ImportFile, _ components.Options) (*components.KernelSUImportResult, error) {
		gotFiles = files
		return &components.KernelSUImportResult{
			Root:   rr.Dir,
			Used:   []string{"kernelsu.ko"},
			Kept:   []string{},
			Status: components.KernelSUStatus{Dir: filepath.Join(rr.SDK(), root.KernelSUDir), Ready: true, Version: "3.3.1"},
		}, nil
	}
	tmpKo := filepath.Join(t.TempDir(), "kernelsu.ko")
	if err := os.WriteFile(tmpKo, []byte("ko"), 0o644); err != nil {
		t.Fatal(err)
	}
	res = h.run(t, nil, "components", "import-ksu", tmpKo)
	if res.code != 0 || len(gotFiles) != 1 || !strings.Contains(res.stdout, "已导入 KernelSU 组件") {
		t.Fatalf("import-ksu failed: exit %d, stdout=%q stderr=%q", res.code, res.stdout, res.stderr)
	}
}

func TestKernelSUCommands(t *testing.T) {
	h := newHarness()

	for _, args := range [][]string{
		{"ksu", "2", "install", "--json"},
		{"ksu", "2", "uninstall", "--purge", "--yes", "--json"},
		{"ksu", "2", "status"},
		{"ksu", "2", "modules"},
		{"ksu", "2", "module", "install", "a.zip", "b.zip", "--no-reboot"},
		{"ksu", "2", "module", "remove", "rezygisk"},
	} {
		res := h.run(t, nil, args...)
		if res.code != 0 {
			t.Fatalf("args %v failed: exit %d stderr=%q stdout=%q", args, res.code, res.stderr, res.stdout)
		}
	}

	// A successful install says the known shutdown and performance issues (ModAVD/ModAVD#309, #311), each on its own
	// line; --json keeps its shape and warnings.
	res := h.run(t, nil, "ksu", "2", "install")
	if !strings.Contains(res.stdout, "实例 2 已启用 KernelSU") || !strings.Contains(res.stdout, "已知问题") ||
		!strings.Contains(res.stdout, "issues/309") || strings.Contains(res.stdout, "警告") {
		t.Fatalf("install output: %q", res.stdout)
	}
	if !strings.Contains(res.stdout, "\n已知问题：启用 KernelSU 后系统调用会变慢，这台实例的性能会比不启用时低一些，见 https://github.com/ModAVD/ModAVD/issues/311\n") ||
		strings.Index(res.stdout, "issues/311") < strings.Index(res.stdout, "issues/309") {
		t.Fatalf("install output lacks the performance issue line: %q", res.stdout)
	}
	if r := h.run(t, nil, "help", "ksu"); !strings.Contains(r.stdout, "ModAVD/ModAVD#309") ||
		!strings.Contains(r.stdout, "系统调用会变慢") || !strings.Contains(r.stdout, "ModAVD/ModAVD#311") {
		t.Fatalf("ksu help lacks the known issues: %q", r.stdout)
	}
	if res := h.run(t, nil, "ksu", "2", "status"); strings.Contains(res.stdout, "已知问题") {
		t.Fatalf("status should not repeat the known issue: %q", res.stdout)
	}
	res = h.run(t, nil, "ksu", "2", "install", "--json")
	data := envelope(t, res.stdout)["data"].(map[string]any)
	if w, ok := data["warnings"].([]any); !ok || len(w) != 0 || strings.Contains(res.stdout, "已知问题") {
		t.Fatalf("install --json: %s", res.stdout)
	}

	// Bad usage checks
	if res := h.run(t, nil, "ksu", "2", "install", "--purge"); res.code != 2 {
		t.Fatalf("expected usage error for install --purge, got %d", res.code)
	}
	if res := h.run(t, nil, "ksu", "2", "module", "install"); res.code != 2 {
		t.Fatalf("expected usage error for module install without zips, got %d", res.code)
	}
}
