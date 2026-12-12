// Copyright 2026 Ji Mao Cai
// SPDX-License-Identifier: AGPL-3.0-or-later

package components

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"modavd/internal/errs"
	"modavd/internal/root"
	"modavd/internal/testutil"
)

func TestSDKReceipt(t *testing.T) {
	const terms = "test license"
	const payload = "test payload"
	c := root.SDKComponent{
		ID: "tools", Target: "tools", Version: "1", KeyFiles: []string{"bin/tool"},
		Size: 123, SHA1: strings.Repeat("a", 40), SHA256: strings.Repeat("b", 64),
		LicenseID: "test", LicenseSHA256: LicenseSHA256(terms),
	}
	accepted := sdkLicenseReceipt{ID: c.LicenseID, SHA256: c.LicenseSHA256, AcceptedAt: time.Unix(123, 0).UTC()}
	sdk, licenses := testutil.TempDir(t), testutil.TempDir(t)
	dir := c.Dir(sdk)
	file := filepath.Join(dir, "bin", "tool")
	license := filepath.Join(licenses, c.LicenseID+".txt")
	path := filepath.Join(dir, sdkReceiptName)
	write := func(t *testing.T, name, text string) {
		t.Helper()
		if err := os.WriteFile(name, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		t.Fatal(err)
	}
	write(t, file, payload)
	write(t, license, terms)
	ctx := t.Context()
	if err := writeSDKReceipt(ctx, c, dir, sdkLicenseReceipt{}); errs.CodeOf(err) != errs.ComponentsRejected {
		t.Fatalf("missing acceptance: %v", err)
	}
	if err := writeSDKReceipt(ctx, c, dir, accepted); err != nil {
		t.Fatal(err)
	}
	if err := writeSDKReceipt(ctx, c, dir, accepted); !errors.Is(err, fs.ErrExist) {
		t.Fatalf("second write: %v", err)
	}
	info, err := os.Stat(file)
	if err != nil {
		t.Fatal(err)
	}
	want := sdkReceipt{
		Schema: sdkContractSchema, Platform: sdkPlatform, ID: c.ID, Revision: c.Version,
		Archive: sdkArchive{Size: c.Size, SHA1: c.SHA1, SHA256: c.SHA256}, License: accepted,
		Files: map[string]sdkFile{"bin/tool": {
			Bytes: int64(len(payload)), Mode: info.Mode().Perm(), SHA256: fmt.Sprintf("%x", sha256.Sum256([]byte(payload))),
		}},
	}
	got, err := readSDKReceipt(dir)
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("read back %+v, want %+v: %v", got, want, err)
	}
	if err := verifySDKComponent(ctx, c, sdk, licenses); err != nil {
		t.Fatal(err)
	}

	for name, change := range map[string]func(*sdkReceipt){
		"inventory":       func(r *sdkReceipt) { r.Files = map[string]sdkFile{} },
		"archive SHA1":    func(r *sdkReceipt) { r.Archive.SHA1 = strings.Repeat("0", 40) },
		"archive SHA256":  func(r *sdkReceipt) { r.Archive.SHA256 = strings.Repeat("0", 64) },
		"license digest":  func(r *sdkReceipt) { r.License.SHA256 = strings.Repeat("0", 64) },
		"acceptance time": func(r *sdkReceipt) { r.License.AcceptedAt = time.Time{} },
	} {
		t.Run(name, func(t *testing.T) {
			modified := got
			change(&modified)
			data, err := json.Marshal(modified)
			if err != nil {
				t.Fatal(err)
			}
			write(t, path, string(data))
			if err := verifySDKComponent(ctx, c, sdk, licenses); err == nil {
				t.Fatal("accepted modified receipt")
			}
		})
	}
	data, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	write(t, path, string(data))
	write(t, file, "fake payload")
	if err := verifySDKComponent(ctx, c, sdk, licenses); err == nil {
		t.Error("accepted same-size file with different contents")
	}
	write(t, file, payload)
	write(t, license, "other terms")
	if err := verifySDKComponent(ctx, c, sdk, licenses); err == nil {
		t.Error("accepted different license text")
	}
	// Even a matching replacement pair must disagree with the catalogue pin.
	got.License.SHA256 = LicenseSHA256("other terms")
	data, err = json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	write(t, path, string(data))
	if err := verifySDKComponent(ctx, c, sdk, licenses); err == nil {
		t.Error("accepted replacement license and matching receipt")
	}

	// Valid JSON even with the padding, so only the size check rejects it.
	write(t, path, string(data)+strings.Repeat(" ", maxSDKReceipt+1-len(data)))
	if _, err := readSDKReceipt(dir); err == nil {
		t.Error("accepted oversized receipt")
	}
}

func TestSDKFilesRejectNonRegular(t *testing.T) {
	t.Run("symlink", func(t *testing.T) {
		dir := testutil.TempDir(t)
		if err := os.Symlink(dir, filepath.Join(dir, "link")); err != nil {
			t.Skipf("cannot create symlink: %v", err)
		}
		if _, err := sdkFiles(t.Context(), dir); errs.CodeOf(err) != errs.ComponentsRejected {
			t.Fatalf("symlink: %v", err)
		}
	})
	t.Run("socket", func(t *testing.T) {
		dir := testutil.TempDir(t)
		t.Chdir(dir) // keep the socket path short even under a long temporary path
		l, err := net.Listen("unix", "sock")
		if err != nil {
			t.Skipf("cannot create Unix socket: %v", err)
		}
		defer l.Close()
		if _, err := sdkFiles(t.Context(), dir); errs.CodeOf(err) != errs.ComponentsRejected {
			t.Fatalf("socket: %v", err)
		}
	})
}
