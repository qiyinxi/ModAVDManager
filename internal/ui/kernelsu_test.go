//go:build windows

package ui

import (
	"context"
	"net/http"
	"slices"
	"strconv"
	"sync"
	"testing"

	"modavd/internal/components"
	"modavd/internal/emu"
	"modavd/internal/errs"
	"modavd/internal/kernelsu"
	"modavd/internal/logx"
	"modavd/internal/root"
	"modavd/internal/testutil"
)

var ksuFake struct {
	mu       sync.Mutex
	calls    []string
	checkErr error
	modErr   error
}

func resetKSUFake(t *testing.T) {
	t.Helper()
	reset := func() {
		ksuFake.mu.Lock()
		ksuFake.calls, ksuFake.checkErr, ksuFake.modErr = nil, nil, nil
		ksuFake.mu.Unlock()
	}
	reset()
	t.Cleanup(reset)
}

func ksuCalls() []string {
	ksuFake.mu.Lock()
	defer ksuFake.mu.Unlock()
	return slices.Clone(ksuFake.calls)
}

func (b fakeBackend) KernelSUCheck(i int, action string) error {
	ksuFake.mu.Lock()
	defer ksuFake.mu.Unlock()
	ksuFake.calls = append(ksuFake.calls, "check "+action+" "+strconv.Itoa(i))
	return ksuFake.checkErr
}

func (b fakeBackend) KernelSU(ctx context.Context, i int, action string, purge bool) (*emu.KernelSUResult, error) {
	ksuFake.mu.Lock()
	ksuFake.calls = append(ksuFake.calls, "run "+action+" "+strconv.Itoa(i))
	ksuFake.mu.Unlock()
	state := map[string]string{"install": "installed", "uninstall": "absent"}[action]
	return &emu.KernelSUResult{
		Index:          i,
		Action:         action,
		State:          state,
		Installed:      state == "installed",
		Version:        "32680",
		RamdiskPatched: state == "installed",
		Modules:        []emu.KernelSUModule{},
		Restarted:      true,
		Warnings:       []string{},
	}, nil
}

func (b fakeBackend) KernelSUModules(ctx context.Context, i int) ([]emu.KernelSUModule, error) {
	ksuFake.mu.Lock()
	defer ksuFake.mu.Unlock()
	ksuFake.calls = append(ksuFake.calls, "modules "+strconv.Itoa(i))
	if ksuFake.modErr != nil {
		return nil, ksuFake.modErr
	}
	return []emu.KernelSUModule{
		{ID: "meta-overlayfs", Name: "Meta OverlayFS", Version: "1.3.1", Enabled: true},
		{ID: "rezygisk", Name: "ReZygisk", Version: "v1.0.0", Enabled: true},
	}, nil
}

func (b fakeBackend) KernelSUInstallModules(ctx context.Context, i int, zipPaths []string, restart bool) (*emu.KernelSUModuleInstallResult, error) {
	ksuFake.mu.Lock()
	ksuFake.calls = append(ksuFake.calls, "mod-install "+strconv.Itoa(i)+" "+strconv.Itoa(len(zipPaths)))
	ksuFake.mu.Unlock()
	return &emu.KernelSUModuleInstallResult{
		Index:     i,
		Installed: []kernelsu.ModuleArchiveMeta{{ID: "rezygisk", Name: "ReZygisk", Version: "v1.0.0"}},
		Modules:   []emu.KernelSUModule{{ID: "rezygisk", Name: "ReZygisk", Version: "v1.0.0", Enabled: true}},
		Restarted: restart,
		Warnings:  []string{},
	}, nil
}

func (b fakeBackend) KernelSURemoveModule(ctx context.Context, i int, id string, restart bool) (*emu.KernelSUModuleRemoveResult, error) {
	ksuFake.mu.Lock()
	ksuFake.calls = append(ksuFake.calls, "mod-remove "+strconv.Itoa(i)+" "+id)
	ksuFake.mu.Unlock()
	return &emu.KernelSUModuleRemoveResult{
		Index:     i,
		ID:        id,
		Modules:   []emu.KernelSUModule{},
		Restarted: restart,
		Warnings:  []string{},
	}, nil
}

func (f *fakeDiag) FetchKernelSU(ctx context.Context, progress func(DiagProgress)) (*components.KernelSUImportResult, error) {
	return f.ImportKernelSU(ctx, nil, progress)
}

func (f *fakeDiag) ImportKernelSU(ctx context.Context, files []components.ImportFile, progress func(DiagProgress)) (*components.KernelSUImportResult, error) {
	ksuFake.mu.Lock()
	ksuFake.calls = append(ksuFake.calls, "import-ksu "+strconv.Itoa(len(files)))
	ksuFake.mu.Unlock()
	return &components.KernelSUImportResult{
		Root: fakeRoot.Root,
		Used: []string{"kernelsu.ko"},
		Kept: []string{},
		Status: components.KernelSUStatus{
			Ready:   true,
			Source:  components.PlayStoreFromImport,
			Version: kernelsu.ComponentVersion,
			Files:   []components.KernelSUFile{},
		},
	}, nil
}

// TestRealDiagBackendKernelSUFromPage: the page's import tells components it comes from the page (a refused
// kernelsu.ko then gets advice a page user can follow); the page's download does not need to.
func TestRealDiagBackendKernelSUFromPage(t *testing.T) {
	old := diagImportKSU
	t.Cleanup(func() { diagImportKSU = old })
	var got []components.Options
	diagImportKSU = func(_ context.Context, r *root.Root, _ []components.ImportFile, o components.Options) (*components.KernelSUImportResult, error) {
		got = append(got, o)
		return &components.KernelSUImportResult{Root: r.Dir}, nil
	}
	r, err := root.New(testutil.TempDir(t))
	if err != nil {
		t.Fatal(err)
	}
	b := newRealDiagBackend(r, logx.Nop())
	if _, err := b.ImportKernelSU(context.Background(), []components.ImportFile{{Path: `C:\u\1-kernelsu.ko`, Name: "kernelsu.ko"}}, nil); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || !got[0].KernelSUFromPage || got[0].KernelSULKMSHA256 != "" || got[0].Log == nil {
		t.Fatalf("options %+v", got)
	}
}

func TestKernelSUUIEndpoints(t *testing.T) {
	resetKSUFake(t)
	tmp := testutil.TempDir(t)
	t.Setenv("TMP", tmp)
	t.Setenv("TEMP", tmp)
	h := diagHarness(t, &fakeDiag{}, nil)
	h.f.put(3, emu.StatusOnline)
	expect(t, h.do("GET", "/api/instances", nil), http.StatusOK, nil)

	// 1. Import KernelSU component files
	body, ct := importBody(t, [2]string{"kernelsu.ko", "ko-bytes"}, [2]string{"ksuinit", "init-bytes"})
	var j jobView
	expect(t, h.do("POST", "/api/components/import-ksu", body, withHeader("Content-Type", ct)), http.StatusAccepted, &j)
	if j.Kind != kindKernelSUImport || j.Index != rootJobIndex {
		t.Fatalf("unexpected import job: %+v", j)
	}
	if done := h.waitJob(j.ID, stateIs(stateDone)); done.State != stateDone {
		t.Fatalf("import job failed: %+v", done)
	}

	// 2. Enable / remove KernelSU on instance 3
	for _, action := range []string{"install", "uninstall"} {
		expect(t, h.do("POST", "/api/instances/3/ksu-"+action, `{}`), http.StatusAccepted, &j)
		if j.Kind != "ksu-"+action || j.Index != 3 {
			t.Fatalf("unexpected ksu job: %+v", j)
		}
		if done := h.waitJob(j.ID, stateIs(stateDone)); done.State != stateDone {
			t.Fatalf("ksu-%s failed: %+v", action, done)
		}
	}

	// 3. List modules on online instance 3
	var listRes struct {
		Index   int                  `json:"index"`
		Modules []emu.KernelSUModule `json:"modules"`
	}
	expect(t, h.do("GET", "/api/instances/3/ksu-modules", nil), http.StatusOK, &listRes)
	if listRes.Index != 3 || len(listRes.Modules) != 2 {
		t.Fatalf("unexpected modules: %+v", listRes)
	}

	// 4. Batch install module zips
	mbody, mct := importBody(t, [2]string{"ReZygisk.zip", "rez"}, [2]string{"Vector.zip", "vec"})
	expect(t, h.do("POST", "/api/instances/3/ksu-modules/install", mbody, withHeader("Content-Type", mct)), http.StatusAccepted, &j)
	if j.Kind != kindKernelSUModuleInstall || j.Index != 3 {
		t.Fatalf("unexpected mod install job: %+v", j)
	}
	if done := h.waitJob(j.ID, stateIs(stateDone)); done.State != stateDone {
		t.Fatalf("mod install failed: %+v", done)
	}

	// 5. Remove module
	expect(t, h.do("POST", "/api/instances/3/ksu-modules/remove", `{"id":"rezygisk"}`), http.StatusAccepted, &j)
	if j.Kind != kindKernelSUModuleRemove || j.Index != 3 {
		t.Fatalf("unexpected mod remove job: %+v", j)
	}
	if done := h.waitJob(j.ID, stateIs(stateDone)); done.State != stateDone {
		t.Fatalf("mod remove failed: %+v", done)
	}

	// 6. Check failure returns 422 before starting job
	ksuFake.mu.Lock()
	ksuFake.checkErr = errs.WithDetail(errs.New(errs.NotReady, "missing"), errs.Reason, emu.KernelSUReasonFiles)
	ksuFake.mu.Unlock()
	e := expectError(t, h.do("POST", "/api/instances/3/ksu-install", `{}`), http.StatusUnprocessableEntity, errs.NotReady)
	if e.Details[errs.Reason] != emu.KernelSUReasonFiles {
		t.Fatalf("expected reason %s, got %+v", emu.KernelSUReasonFiles, e.Details)
	}
	if len(ksuCalls()) == 0 {
		t.Fatal("expected recorded calls")
	}
}
