package components

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"

	"modavd/internal/download"
	"modavd/internal/errs"
	"modavd/internal/kernelsu"
	"modavd/internal/root"
)

func kernelSUDownloadReady(profile kernelsu.Profile) bool {
	if len(profile.Files) == 0 {
		return false
	}
	for _, file := range profile.Files {
		digest, err := hex.DecodeString(file.SHA256)
		if err != nil || len(digest) != sha256.Size || file.Size <= 0 ||
			!strings.HasPrefix(file.DownloadURL, "https://github.com/") {
			return false
		}
	}
	return true
}

var kernelSUDownloadFile = func(ctx context.Context, client *download.Client, options download.FileOptions) error {
	return client.File(ctx, options)
}

// FetchKernelSU installs the five optional pinned assets from their release URLs.
func FetchKernelSU(ctx context.Context, r *root.Root, o Options) (*KernelSUImportResult, error) {
	if fetchGOOS != "windows" {
		return nil, errs.New(errs.Unsupported, "当前系统不支持 KernelSU 组件下载")
	}
	if r == nil {
		return nil, errs.New(errs.NotFound, "找不到 ModAVD 根目录")
	}
	profile := kernelSUProfile()
	if !kernelSUDownloadReady(profile) {
		return nil, errs.New(errs.NotReady, "正式的 KernelSU 模块尚未发布，还不能下载").
			WithAdvice("自己编的模块可以导入：modavd components import-ksu <文件或文件夹> --lkm-sha256 <kernelsu.ko 的 SHA-256>")
	}
	if r.LocalSDKRoot() != "" {
		return nil, errs.New(errs.NotReady, "使用本地 SDK 时不能下载 KernelSU 组件")
	}
	if want := ExpectedKernelVersion(r); want != profile.KernelRelease {
		return nil, importRejected(ImportReasonMismatch, "KernelSU 不支持完整版本为 %s 的内核", want)
	}
	if st := KernelSUState(r); st.Ready && st.LKMVerification == KernelSUVerifiedOfficial {
		return &KernelSUImportResult{Root: r.Dir, From: KernelSUFromDownload, Skipped: true, Used: []string{}, Kept: []string{}, Status: st}, nil
	}
	dir, err := os.MkdirTemp("", "modavd-kernelsu-download-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	f := &fetcher{o: o}
	client := f.downloader()
	files := make([]ImportFile, 0, len(profile.Files))
	for _, file := range profile.Files {
		path := filepath.Join(dir, file.Name)
		meter := newMeter(o.Progress, "downloading", file.Name, file.Size, 0)
		err := kernelSUDownloadFile(ctx, client, download.FileOptions{
			URL: file.DownloadURL, Path: path, Size: file.Size, Label: file.Name,
			Progress: meter.add,
		})
		if ctx.Err() != nil {
			return nil, canceled(ctx)
		}
		if err != nil {
			return nil, errs.Wrap(errs.ComponentsUnavailable, err, "下载 KernelSU 文件失败："+file.Name)
		}
		fi, err := os.Stat(path)
		if err != nil || !fi.Mode().IsRegular() || fi.Size() != file.Size ||
			!archiveSHA256Matches(path, strings.ToLower(file.SHA256)) {
			return nil, importRejected(ImportReasonMismatch, "下载的 KernelSU 文件大小或 SHA-256 不匹配：%s", file.Name)
		}
		meter.finish(file.Size)
		files = append(files, ImportFile{Path: path})
	}
	o.KernelSULKMSHA256 = ""
	return installKernelSUComponents(ctx, r, files, o, KernelSUFromDownload)
}
