//go:build windows

package report

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"modavd/internal/appproxy"
	"modavd/internal/jsonord"
	"modavd/internal/root"
)

// TestCollectDropsProxyPackages: instances.<i>.appProxyPackages (the apps installed in the guest) is in neither
// the full report nor a scoped one; the other keys, appProxy included, stay.
func TestCollectDropsProxyPackages(t *testing.T) {
	for _, tc := range []struct {
		name string
		ids  []int
	}{{"full", nil}, {"scoped", []int{1}}} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t, "full", testTempDir(t), "")
			guardDials(t, f.adbPort)
			meta := filepath.Join(f.root, root.MetadataFile)
			b, err := os.ReadFile(meta)
			if err != nil {
				t.Fatal(err)
			}
			v, err := jsonord.Parse(b)
			if err != nil {
				t.Fatal(err)
			}
			const marker = "com.example.secret-app"
			setting := jsonord.NewObject()
			setting.Obj().Set("enabled", jsonord.NewBool(true))
			pkgs, err := jsonord.Parse([]byte(`[{"package":"` + marker + `","name":"Secret","uid":10123,"system":false}]`))
			if err != nil {
				t.Fatal(err)
			}
			inst := v.Obj().Get("instances").Obj().Get("1").Obj()
			inst.Set(appproxy.MetaKey, setting)
			inst.Set(appproxy.PackagesMetaKey, pkgs)
			if err := os.WriteFile(meta, v.MarshalPython(), 0o644); err != nil {
				t.Fatal(err)
			}
			res, err := collect(context.Background(), f.root, f.host, CollectOptions{
				Instances: tc.ids, OutDir: filepath.Join(f.base, "out"), StageDir: filepath.Join(f.base, "stage"), NoExplorer: true,
				now: func() time.Time { return f.now }, getenv: f.getenv, pid: 4321,
			})
			if err != nil {
				t.Fatal(err)
			}
			_, files := readZip(t, res.ZipPath)
			out, ok := files[root.MetadataFile]
			if !ok {
				t.Fatal("no mas-avd.json in the archive")
			}
			if s := string(out); strings.Contains(s, appproxy.PackagesMetaKey) || strings.Contains(s, marker) {
				t.Errorf("the archive's mas-avd.json has the app list:\n%s", s)
			}
			got, err := jsonord.Parse(out)
			if err != nil {
				t.Fatal(err)
			}
			if !got.Obj().Get("instances").Obj().Get("1").Obj().Has(appproxy.MetaKey) || !got.Obj().Get("instances").Obj().Get("1").Obj().Has("memoryMb") {
				t.Errorf("other keys of instance 1 are gone:\n%s", out)
			}
		})
	}
}

// A mas-avd.json that does not parse is not copied at all, whether or not it seems to have app lists; so is one
// with an app list where dropProxyPackages does not look. A parsed file is copied from the parsed tree, with the
// lists taken out under any spelling of the key.
func TestCopyMetadata(t *testing.T) {
	const marker = "com.example.secret-app"
	for _, tc := range []struct {
		name, text string
		withheld   bool
	}{
		{"broken with lists", `{"instances": {"1": {"appProxyPackages": [{"package":"` + marker + `"`, true},
		{"broken without lists", `{"instances": {"1": {"memoryMb": 4096`, true},
		{"empty", ``, true},
		{"not an object", `[1, 2]`, true},
		{"lists elsewhere", `{"instances": [{"appProxyPackages": [{"package":"` + marker + `"}]}]}`, true},
		{"lists at top level", `{"appProxyPackages": [{"package":"` + marker + `"}], "instances": {}}`, true},
		{"plain", `{"instances": {"1": {"memoryMb": 4096}}}`, false},
		{"escaped key", `{"instances": {"1": {"memoryMb": 4096, "\u0061ppProxyPackages": [{"package":"` + marker + `"}]}}}`, false},
		{"other case", `{"instances": {"1": {"memoryMb": 4096, "APPPROXYPACKAGES": [{"package":"` + marker + `"}], "appproxypackages": []}}}`, false},
		{"escaped instances", `{"\u0049nstances": {"1": {"memoryMb": 4096, "\u0041ppProxy\u0050ackages": [{"package":"` + marker + `"}]}}}`, false},
		{"with BOM", "\xef\xbb\xbf" + `{"instances": {"1": {"memoryMb": 4096, "appProxyPackages": [{"package":"` + marker + `"}]}}}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := testTempDir(t)
			src, dst := filepath.Join(dir, "src.json"), filepath.Join(dir, "dst.json")
			if err := os.WriteFile(src, []byte(tc.text), 0o644); err != nil {
				t.Fatal(err)
			}
			err := copyMetadata(src, dst)
			b, readErr := os.ReadFile(dst)
			if tc.withheld {
				if !errors.Is(err, errMetadataWithheld) {
					t.Errorf("err = %v, want errMetadataWithheld", err)
				}
				if readErr == nil {
					t.Errorf("dst was written: %q", b)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(strings.ToLower(string(b)), strings.ToLower(appproxy.PackagesMetaKey)) || strings.Contains(string(b), marker) {
				t.Errorf("the copy has the app list: %s", b)
			}
			if _, err := jsonord.Parse(b); err != nil {
				t.Fatalf("the copy does not parse: %v\n%s", err, b)
			}
			if !strings.Contains(string(b), "4096") {
				t.Errorf("other keys are gone: %s", b)
			}
		})
	}
}

// TestCollectDropsProxyPackagesAnySpelling: a full report of a mas-avd.json that spells the key in a way the file's
// writer never does (an escaped letter, other case, duplicates) has none of the app list in the ZIP.
func TestCollectDropsProxyPackagesAnySpelling(t *testing.T) {
	f := newFixture(t, "full", testTempDir(t), "")
	guardDials(t, f.adbPort)
	meta := filepath.Join(f.root, root.MetadataFile)
	b, err := os.ReadFile(meta)
	if err != nil {
		t.Fatal(err)
	}
	v, err := jsonord.Parse(b)
	if err != nil {
		t.Fatal(err)
	}
	const marker = "com.example.secret-app"
	pkgs, err := jsonord.Parse([]byte(`[{"package":"` + marker + `","name":"Secret","uid":10123,"system":false}]`))
	if err != nil {
		t.Fatal(err)
	}
	inst := v.Obj().Get("instances").Obj().Get("1").Obj()
	inst.Set("ZZESCAPED", pkgs)
	inst.Set("ZZUPPER", pkgs)
	inst.Set("ZZMIXED", pkgs)
	text := strings.NewReplacer(
		`"ZZESCAPED"`, `"\u0061ppProxyPackages"`,
		`"ZZUPPER"`, `"APPPROXYPACKAGES"`,
		`"ZZMIXED"`, `"AppProxy\u0050ackages"`,
		`"instances"`, `"\u0049nstances"`,
	).Replace(string(v.MarshalPython()))
	if !strings.Contains(text, `\u0061ppProxyPackages`) || !strings.Contains(text, `\u0049nstances`) {
		t.Fatal("the fixture was not rewritten")
	}
	if err := os.WriteFile(meta, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := collect(context.Background(), f.root, f.host, CollectOptions{
		OutDir: filepath.Join(f.base, "out"), StageDir: filepath.Join(f.base, "stage"), NoExplorer: true,
		now: func() time.Time { return f.now }, getenv: f.getenv, pid: 4321,
	})
	if err != nil {
		t.Fatal(err)
	}
	_, files := readZip(t, res.ZipPath)
	out, ok := files[root.MetadataFile]
	if !ok {
		t.Fatal("no mas-avd.json in the archive")
	}
	for name, data := range files {
		if strings.Contains(string(data), marker) {
			t.Errorf("%s in the archive has the app list", name)
		}
	}
	if strings.Contains(strings.ToLower(string(out)), "proxypackages") {
		t.Errorf("the archive's mas-avd.json still has the key:\n%s", out)
	}
	got, err := jsonord.Parse(out)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Obj().Get("Instances").Obj().Get("1").Obj().Has("memoryMb") {
		t.Errorf("other keys of instance 1 are gone:\n%s", out)
	}
}

// TestCollectScopedWithholdsStrayLists: a scoped report of a mas-avd.json with an app list where dropProxyPackages
// does not look (here at the top level) has no mas-avd.json and nothing of the list anywhere in the ZIP.
func TestCollectScopedWithholdsStrayLists(t *testing.T) {
	f := newFixture(t, "full", testTempDir(t), "")
	guardDials(t, f.adbPort)
	meta := filepath.Join(f.root, root.MetadataFile)
	b, err := os.ReadFile(meta)
	if err != nil {
		t.Fatal(err)
	}
	const marker = "com.example.secret-app"
	stray := strings.Replace(string(b), `"instances"`, `"appProxyPackages": [{"package": "`+marker+`"}], "instances"`, 1)
	if stray == string(b) {
		t.Fatal("the fixture was not rewritten")
	}
	if err := os.WriteFile(meta, []byte(stray), 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := collect(context.Background(), f.root, f.host, CollectOptions{
		Instances: []int{1}, OutDir: filepath.Join(f.base, "out"), StageDir: filepath.Join(f.base, "stage"), NoExplorer: true,
		now: func() time.Time { return f.now }, getenv: f.getenv, pid: 4321,
	})
	if err != nil {
		t.Fatal(err)
	}
	_, files := readZip(t, res.ZipPath)
	if _, ok := files[root.MetadataFile]; ok {
		t.Error("the archive has mas-avd.json")
	}
	for name, data := range files {
		if strings.Contains(string(data), marker) {
			t.Errorf("%s in the archive has the app list", name)
		}
	}
}

// TestCollectWithholdsBrokenMetadata: a full report of a root whose mas-avd.json has app lists but does not
// parse has no mas-avd.json and nothing of the lists anywhere in the ZIP, and says why in its log.
func TestCollectWithholdsBrokenMetadata(t *testing.T) {
	f := newFixture(t, "full", testTempDir(t), "")
	guardDials(t, f.adbPort)
	meta := filepath.Join(f.root, root.MetadataFile)
	b, err := os.ReadFile(meta)
	if err != nil {
		t.Fatal(err)
	}
	const marker = "com.example.secret-app"
	broken := strings.Replace(string(b), `"instances"`, `"appProxyPackages": [{"package": "`+marker+`"}], "instances"`, 1)
	broken = strings.TrimRight(broken, " \r\n")
	broken = broken[:len(broken)-1] // cut the closing brace: it no longer parses
	if err := os.WriteFile(meta, []byte(broken), 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := collect(context.Background(), f.root, f.host, CollectOptions{
		OutDir: filepath.Join(f.base, "out"), StageDir: filepath.Join(f.base, "stage"), NoExplorer: true,
		now: func() time.Time { return f.now }, getenv: f.getenv, pid: 4321,
	})
	if err != nil {
		t.Fatal(err)
	}
	_, files := readZip(t, res.ZipPath)
	if _, ok := files[root.MetadataFile]; ok {
		t.Error("the archive has mas-avd.json")
	}
	said := false
	for name, data := range files {
		if strings.Contains(string(data), marker) {
			t.Errorf("%s in the archive has the app list", name)
		}
		said = said || strings.Contains(string(data), "未附 mas-avd.json")
	}
	if !said {
		t.Error("nothing in the archive says mas-avd.json was left out")
	}
}
