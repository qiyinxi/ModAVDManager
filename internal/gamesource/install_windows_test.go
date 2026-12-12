// Copyright 2026 jinghero. SPDX-License-Identifier: AGPL-3.0-or-later
package gamesource

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"modavd/internal/errs"
)

func TestMuMuRegistryDiscovery(t *testing.T) {
	const uninstall = "SOFTWARE\\Microsoft\\Windows\\CurrentVersion\\Uninstall\\"
	for _, tc := range []struct {
		key, dir, uninstallCommand string
		view                       uint32
		unnamed                    bool // no DisplayName: the edition is the key name
	}{
		{"MuMuPlayer", "nx_main", "", syscall.KEY_WOW64_64KEY, false},
		{"YXArkNights-12.0", "shell", `"%s" /S`, syscall.KEY_WOW64_32KEY, false},
		{"MuMuPlayer-12.0", "shell", `"%s" /S`, syscall.KEY_WOW64_64KEY, false},
		{"MuMuPlayer-15.0", "nx_main", "", syscall.KEY_WOW64_32KEY, false},
		{"MuMuPlayerGlobal-12.0", "shell", "", syscall.KEY_WOW64_64KEY, true},
		{"MuMuPlayerGlobal-15.0", "nx_main", `%s /S`, syscall.KEY_WOW64_32KEY, false},
	} {
		t.Run(tc.key, func(t *testing.T) {
			root := filepath.Join(t.TempDir(), "MuMu install")
			want := filepath.Join(root, tc.dir, "MuMuManager.exe")
			if err := os.MkdirAll(filepath.Dir(want), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(want, nil, 0o600); err != nil {
				t.Fatal(err)
			}

			records := mumuRegistryRecords(func(key, value string, view uint32) string {
				if key != uninstall+tc.key || view != tc.view {
					return ""
				}
				switch value {
				case "DisplayName":
					if !tc.unnamed {
						return "Test " + tc.key
					}
				case "InstallLocation":
					if tc.uninstallCommand == "" {
						return root
					}
					return filepath.Join(root, "missing")
				case "UninstallString":
					if tc.uninstallCommand != "" {
						return fmt.Sprintf(tc.uninstallCommand, filepath.Join(root, "uninstall.exe"))
					}
				}
				return ""
			})
			edition := "Test " + tc.key
			if tc.unnamed {
				edition = tc.key
			}
			if found := mumuInstallations(records); len(found) != 1 || found[0].exe != want || found[0].edition != edition {
				t.Fatalf("found %+v, want %q (%s)", found, want, edition)
			}
		})
	}
}

// Game import and keymap discovery give one installation the same ID, and two installations that both have
// instance 0 can each be selected.
func TestMuMuInstallationIDsMatchAcrossImportAndKeymaps(t *testing.T) {
	pf, other := t.TempDir(), filepath.Join(t.TempDir(), "Ark")
	t.Setenv("ProgramFiles", pf)
	fallback := filepath.Join(pf, "NetEase", "MuMu Player 12")
	for _, exe := range []string{filepath.Join(fallback, "nx_main", "MuMuManager.exe"), filepath.Join(other, "shell", "MuMuManager.exe")} {
		if err := os.MkdirAll(filepath.Dir(exe), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(exe, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	saved := mumuRecords
	t.Cleanup(func() { mumuRecords = saved })
	// The registry also lists the default folder, in other case; that entry wins over the Program Files fallback.
	mumuRecords = func() []mumuRecord {
		return []mumuRecord{{other, "MuMu Ark"}, {strings.ToUpper(fallback) + `\`, "MuMu Player 12 (registered)"}}
	}

	found := installed("mumu")
	if len(found) != 2 || found[0].edition != "MuMu Ark" || found[1].edition != "MuMu Player 12 (registered)" {
		t.Fatalf("installed: %+v", found)
	}
	for k, port := range []int{16384, 16416} {
		found[k].run = func(context.Context, ...string) ([]byte, error) {
			return fmt.Appendf(nil, `{"0":{"index":0,"name":"MuMu","adb_port":%d,"is_android_started":true,"is_process_started":true}}`, port), nil
		}
	}
	rows, err := listAll(t.Context(), found)
	if err != nil || len(rows) != 2 || rows[0].Index != 0 || rows[1].Index != 0 || rows[0].Install == rows[1].Install {
		t.Fatalf("rows=%+v, err=%v", rows, err)
	}
	installs, err := KeymapInstalls("mumu")
	if err != nil || len(installs) != 2 {
		t.Fatalf("keymap installs=%+v, err=%v", installs, err)
	}
	for k, row := range rows {
		if row.Install != installs[k].ID || row.Edition != found[k].edition {
			t.Fatalf("row %d: %+v, keymap install %+v", k, row, installs[k])
		}
		// IDs already handed out by keymap discovery keep their value.
		if want := keymapID("mumu\x00" + strings.ToLower(found[k].exe) + "\x00" + strings.ToLower(found[k].data)); row.Install != want {
			t.Fatalf("row %d: installation %q, want %q", k, row.Install, want)
		}
		i, err := locate(row.Source)
		if err != nil || i.exe != found[k].exe {
			t.Fatalf("locate %+v: %+v, %v", row.Source, i, err)
		}
		if i, err := keymapLookup("mumu", installs[k].ID); err != nil || i.exe != found[k].exe {
			t.Fatalf("keymap lookup %q: %+v, %v", installs[k].ID, i, err)
		}
		p, err := found[k].ready(t.Context(), row.Source)
		if err != nil || p.Port != 16384+32*k || p.Install != row.Install {
			t.Fatalf("ready %d: %+v, %v", k, p, err)
		}
	}
	if i, err := locate(Source{Kind: "mumu"}); err != nil || i.exe != found[0].exe {
		t.Fatalf("without an installation the first one is used: %+v, %v", i, err)
	}
	if _, err := locate(Source{Kind: "mumu", Install: "unknown"}); errs.CodeOf(err) != errs.NotFound {
		t.Fatalf("unknown installation: %v", err)
	}
}
