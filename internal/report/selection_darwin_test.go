//go:build darwin && arm64 && cgo

package report

import (
	"archive/zip"
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"modavd/internal/root"
)

func TestDarwinCollectInstanceSelection(t *testing.T) {
	r, err := root.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	write := func(relative, contents string) {
		t.Helper()
		path := filepath.Join(r.Dir, relative)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(contents), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, index := range []int{1, 2} {
		name := root.AvdName(index)
		dir := filepath.Join("avd", name+".avd")
		write(filepath.Join(dir, "config.ini"), "AvdId="+name+"\n")
		write(filepath.Join(dir, "launch.log"), "launch-marker-"+name)
		write(filepath.Join("logs", name+"-run.log"), "root-log-marker-"+name)
	}
	host := &fakeHost{sc: &scenario{OSErr: "test-host-marker"}}
	for _, tc := range []struct {
		name          string
		indices       []int
		first, second bool
	}{
		{"legacy", nil, true, true}, {"first", []int{1}, true, false}, {"host-only", []int{}, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result, err := collectDarwin(context.Background(), r, host, CollectOptions{Instances: tc.indices, OutDir: t.TempDir(), StageDir: t.TempDir(), NoExplorer: true})
			if err != nil {
				t.Fatal(err)
			}
			archive, err := zip.OpenReader(result.ZipPath)
			if err != nil {
				t.Fatal(err)
			}
			defer archive.Close()
			var contents strings.Builder
			for _, f := range archive.File {
				data, err := fs.ReadFile(&archive.Reader, f.Name)
				if err != nil {
					t.Fatal(err)
				}
				fmt.Fprintln(&contents, f.Name, string(data))
			}
			all := contents.String()
			if !strings.Contains(all, "test-host-marker") {
				t.Fatal("missing host summary")
			}
			for index, wanted := range map[int]bool{1: tc.first, 2: tc.second} {
				name := root.AvdName(index)
				for _, marker := range []string{"avd/" + name + ".avd/config.ini.txt", fmt.Sprintf("实例 %d（", index), "launch-marker-" + name, "root-log-marker-" + name} {
					if strings.Contains(all, marker) != wanted {
						t.Errorf("presence of %q, want %t", marker, wanted)
					}
				}
			}
		})
	}
}

func TestDarwinScopedLogCounts(t *testing.T) {
	r, err := root.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, i := range []int{1, 2, 3} {
		name := root.AvdName(i)
		dir := filepath.Join(r.Dir, "avd", name+".avd")
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "config.ini"), []byte("AvdId="+name+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	dir := filepath.Join(r.Dir, "logs")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	for n := 0; n < 9; n++ {
		index := 1
		if n == 0 {
			index = 2
		}
		path := filepath.Join(dir, fmt.Sprintf("%s-%02d.log", root.AvdName(index), n))
		if err := os.WriteFile(path, []byte(root.AvdName(index)), 0600); err != nil {
			t.Fatal(err)
		}
		stamp := time.Unix(1700000000+int64(n), 0)
		if err := os.Chtimes(path, stamp, stamp); err != nil {
			t.Fatal(err)
		}
	}
	result, err := collectDarwin(context.Background(), r, &fakeHost{sc: &scenario{OSErr: "fixture"}}, CollectOptions{Instances: []int{1, 2, 3}, OutDir: t.TempDir(), StageDir: t.TempDir(), NoExplorer: true})
	if err != nil {
		t.Fatal(err)
	}
	archive, err := zip.OpenReader(result.ZipPath)
	if err != nil {
		t.Fatal(err)
	}
	defer archive.Close()
	summary, err := fs.ReadFile(&archive.Reader, "summary.txt")
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range []string{"mas_1：找到模拟器日志 8 份，已打包 8 份", "mas_2：找到模拟器日志 1 份，已打包 0 份", "mas_3：找到模拟器日志 0 份，已打包 0 份"} {
		if !strings.Contains(string(summary), line) {
			t.Errorf("missing %q", line)
		}
	}
	copied := 0
	for _, entry := range archive.File {
		if !strings.HasPrefix(entry.Name, "logs/") {
			continue
		}
		data, err := fs.ReadFile(&archive.Reader, entry.Name)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(entry.Name, "logs/mas_1/") || string(data) != "mas_1" {
			t.Fatalf("unexpected log %q: %s", entry.Name, data)
		}
		copied++
	}
	if copied != 8 {
		t.Fatalf("packed %d logs", copied)
	}
}
