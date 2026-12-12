package components

import (
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"time"

	"modavd/internal/root"
)

const (
	sdkReceiptName    = ".modavd-sdk-receipt.json"
	sdkContractSchema = 1
	sdkPlatform       = "macos-arm64"
	maxSDKReceipt     = 16 << 20
)

type sdkArchive struct {
	Size   int64  `json:"size"`
	SHA1   string `json:"sha1"`
	SHA256 string `json:"sha256"`
}

type sdkLicense struct {
	ID       string `json:"id"`
	SHA256   string `json:"sha256"`
	Manifest string `json:"manifest"`
}

type sdkLicenseReceipt struct {
	ID         string    `json:"id"`
	SHA256     string    `json:"sha256"`
	AcceptedAt time.Time `json:"acceptedAt"`
}

type sdkFile struct {
	Bytes  int64       `json:"bytes"`
	Mode   fs.FileMode `json:"mode"`
	SHA256 string      `json:"sha256"`
}

type sdkReceipt struct {
	Schema   int                `json:"schema"`
	Platform string             `json:"platform"`
	ID       string             `json:"id"`
	Revision string             `json:"revision"`
	Archive  sdkArchive         `json:"archive"`
	License  sdkLicenseReceipt  `json:"license"`
	Files    map[string]sdkFile `json:"files"`
}

type sdkCatalogueComponent struct {
	ID                 string            `json:"id"`
	Revision           string            `json:"revision"`
	Destination        string            `json:"destination"`
	ArchivePath        string            `json:"archivePath"`
	ArchiveRoot        string            `json:"archiveRoot"`
	Archive            sdkArchive        `json:"archive"`
	License            sdkLicense        `json:"license"`
	RequiredFiles      []string          `json:"requiredFiles"`
	ExecutableFiles    []string          `json:"executableFiles,omitempty"`
	KeyHashes          map[string]string `json:"keyHashes,omitempty"`
	RequiredProperties map[string]string `json:"requiredProperties,omitempty"`
}

type sdkCatalogue struct {
	Schema      int                     `json:"schema"`
	Platform    string                  `json:"platform"`
	ReceiptFile string                  `json:"receiptFile"`
	Components  []sdkCatalogueComponent `json:"components"`
}

func sdkArchiveFor(c root.SDKComponent) sdkArchive {
	return sdkArchive{Size: c.Size, SHA1: c.SHA1, SHA256: c.SHA256}
}

// MacOSSDKCatalogue exports the same pinned components used by the runtime downloader.
func MacOSSDKCatalogue() sdkCatalogue {
	result := sdkCatalogue{Schema: sdkContractSchema, Platform: sdkPlatform, ReceiptFile: sdkReceiptName}
	for _, c := range root.DarwinComponents() {
		result.Components = append(result.Components, sdkCatalogueComponent{
			ID: c.ID, Revision: c.Version, Destination: filepath.ToSlash(c.Target),
			ArchivePath: c.URL, ArchiveRoot: c.ArchiveRoot, Archive: sdkArchiveFor(c),
			License:       sdkLicense{ID: c.LicenseID, SHA256: c.LicenseSHA256, Manifest: c.LicenseManifest},
			RequiredFiles: c.KeyFiles, ExecutableFiles: c.Executables,
			KeyHashes: c.KeyHashes, RequiredProperties: c.RequiredProperties,
		})
	}
	return result
}

type sdkFileReader struct {
	ctx context.Context
	src io.Reader
}

func (r sdkFileReader) Read(p []byte) (int, error) {
	if r.ctx.Err() != nil {
		return 0, canceled(r.ctx)
	}
	return r.src.Read(p)
}

func sameSDKFile(before, after fs.FileInfo) bool {
	return os.SameFile(before, after) && before.Mode() == after.Mode() && before.Size() == after.Size() && before.ModTime().Equal(after.ModTime())
}

// Revalidate on the same descriptor archive/zip will use. Only those verified
// bytes can lead to an installed SDK receipt, even when the ZIP came from cache.
func verifySDKArchive(ctx context.Context, c root.SDKComponent, file *os.File, info fs.FileInfo) error {
	if !info.Mode().IsRegular() || info.Size() != c.Size {
		return rejected("SDK 归档大小或类型与目录不符：%s", c.ID)
	}
	h1, h256 := sha1.New(), sha256.New()
	count, err := io.Copy(io.MultiWriter(h1, h256), sdkFileReader{ctx, file})
	if err != nil {
		return err
	}
	if count != c.Size || hex.EncodeToString(h1.Sum(nil)) != c.SHA1 || hex.EncodeToString(h256.Sum(nil)) != c.SHA256 {
		return rejected("SDK 归档摘要与目录不符：%s", c.ID)
	}
	return nil
}

func sdkFiles(ctx context.Context, dir string) (map[string]sdkFile, error) {
	files := make(map[string]sdkFile)
	err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if ctx.Err() != nil {
			return canceled(ctx)
		}
		if entry.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() || info.Mode()&(os.ModeSetuid|os.ModeSetgid|os.ModeSticky) != 0 {
			return rejected("SDK 文件必须是普通文件：%s", rel)
		}
		if rel == sdkReceiptName {
			return nil
		}
		digest, err := hashSDKFile(ctx, path, info)
		if err == nil {
			files[filepath.ToSlash(rel)] = sdkFile{Bytes: info.Size(), Mode: info.Mode().Perm(), SHA256: digest}
		}
		return err
	})
	return files, err
}

func hashSDKFile(ctx context.Context, path string, before fs.FileInfo) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil || !sameSDKFile(before, opened) {
		return "", rejected("SDK 文件在校验期间发生变化：%s", path)
	}
	hash := sha256.New()
	if _, err := io.Copy(hash, sdkFileReader{ctx, file}); err != nil {
		return "", err
	}
	after, err := os.Lstat(path)
	if err != nil || !sameSDKFile(before, after) {
		return "", rejected("SDK 文件在校验期间发生变化：%s", path)
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

func (l sdkLicenseReceipt) matches(c root.SDKComponent) bool {
	return l.ID == c.LicenseID && l.SHA256 == c.LicenseSHA256 && !l.AcceptedAt.IsZero()
}

func writeSDKReceipt(ctx context.Context, c root.SDKComponent, dir string, license sdkLicenseReceipt) error {
	if !license.matches(c) {
		return rejected("SDK 组件没有本次运行的许可接受记录：%s", c.ID)
	}
	files, err := sdkFiles(ctx, dir)
	if err != nil {
		return err
	}
	receipt := sdkReceipt{Schema: sdkContractSchema, Platform: sdkPlatform, ID: c.ID, Revision: c.Version,
		Archive: sdkArchiveFor(c), License: license, Files: files}
	data, err := json.MarshalIndent(receipt, "", "  ")
	if err != nil {
		return err
	}
	if len(data)+1 > maxSDKReceipt {
		return rejected("SDK 收据超过大小限制：%s", c.ID)
	}
	file, err := os.OpenFile(filepath.Join(dir, sdkReceiptName), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	_, err = file.Write(append(data, '\n'))
	closeErr := file.Close()
	if err != nil {
		return err
	}
	return closeErr
}

func readSDKReceipt(dir string) (sdkReceipt, error) {
	var receipt sdkReceipt
	path := filepath.Join(dir, sdkReceiptName)
	info, err := os.Lstat(path)
	if err != nil {
		return receipt, err
	}
	if !info.Mode().IsRegular() || info.Size() > maxSDKReceipt {
		return receipt, fmt.Errorf("invalid SDK receipt file: %s", path)
	}
	file, err := os.Open(path)
	if err != nil {
		return receipt, err
	}
	defer file.Close()
	decoder := json.NewDecoder(io.LimitReader(file, maxSDKReceipt+1))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&receipt); err != nil {
		return receipt, err
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return receipt, fmt.Errorf("unexpected trailing data in SDK receipt")
	}
	return receipt, nil
}

type sdkComponentSummary struct {
	Revision      string `json:"revision"`
	ArchiveSHA1   string `json:"archiveSha1"`
	ArchiveSHA256 string `json:"archiveSha256"`
}

// VerifyMacOSSDK checks the copied package SDK and returns the inventory summary.
// Runtime readiness remains independent of receipts from the acquisition step.
func VerifyMacOSSDK(ctx context.Context, sdk, licenses string) (map[string]sdkComponentSummary, error) {
	result := make(map[string]sdkComponentSummary)
	for _, c := range root.DarwinComponents() {
		if err := verifySDKComponent(ctx, c, sdk, licenses); err != nil {
			return nil, fmt.Errorf("SDK component %s: %w", c.ID, err)
		}
		result[c.ID] = sdkComponentSummary{Revision: c.Version, ArchiveSHA1: c.SHA1, ArchiveSHA256: c.SHA256}
	}
	return result, nil
}

func verifySDKComponent(ctx context.Context, c root.SDKComponent, sdk, licenses string) error {
	dir := sdk
	for _, part := range append([]string{""}, strings.Split(filepath.ToSlash(c.Target), "/")...) {
		dir = filepath.Join(dir, part)
		info, err := os.Lstat(dir)
		if err != nil || !info.IsDir() {
			return fmt.Errorf("required SDK directory is missing or a link: %s", dir)
		}
	}
	receipt, err := readSDKReceipt(dir)
	if err != nil {
		return fmt.Errorf("read installer receipt (prepare the SDK using Manager components fetch): %w", err)
	}
	if receipt.Schema != sdkContractSchema || receipt.Platform != sdkPlatform || receipt.ID != c.ID ||
		receipt.Revision != c.Version || receipt.Archive != sdkArchiveFor(c) || !receipt.License.matches(c) {
		return fmt.Errorf("receipt does not match the pinned component or accepted license")
	}
	license, err := os.ReadFile(filepath.Join(licenses, c.LicenseID+".txt"))
	if err != nil || LicenseSHA256(string(license)) != receipt.License.SHA256 {
		return fmt.Errorf("bundled license text does not match the receipt: %s", c.LicenseID)
	}
	actualFiles, err := sdkFiles(ctx, dir)
	if err != nil {
		return err
	}
	if !maps.Equal(actualFiles, receipt.Files) {
		return fmt.Errorf("installed file inventory differs from the receipt")
	}
	if !c.Complete(dir) {
		return fmt.Errorf("required files, hashes or component metadata do not match the catalogue")
	}
	return nil
}
