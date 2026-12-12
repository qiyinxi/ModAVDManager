package keymap

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"strconv"

	"modavd/internal/errs"
	"modavd/internal/gamesource"
)

// VendorSelection contains the identifiers returned by source discovery and preview.
// A zero selection uses the caller's existing file input.
type VendorSelection struct {
	Install, Index, File, Hash string
}

func ListVendorSources(kind, install, index string) (any, error) {
	if install == "" && index == "" {
		return gamesource.KeymapInstalls(kind)
	}
	if index == "" {
		return gamesource.KeymapInstances(kind, install)
	}
	source, err := vendorKeymapSource(kind, install, index)
	if err != nil {
		return nil, err
	}
	return gamesource.KeymapFiles(source)
}

func vendorKeymapSource(kind, install, index string) (gamesource.Source, error) {
	n, err := strconv.Atoi(index)
	source := gamesource.Source{Kind: kind, Index: n, Install: install}
	if err != nil || !source.Valid() || install == "" {
		return gamesource.Source{}, errs.New(errs.InvalidArgument, "请选择厂商模拟器的安装和实例")
	}
	return source, nil
}

func (s VendorSelection) Preview(input io.Reader, opts VendorOptions, importing bool) (VendorPreview, error) {
	return s.preview(input, opts, importing, gamesource.ReadKeymapFile)
}

func (s VendorSelection) preview(input io.Reader, opts VendorOptions, importing bool, read func(gamesource.Source, string, int) ([]byte, error)) (VendorPreview, error) {
	if s == (VendorSelection{}) {
		return PreviewVendor(input, opts)
	}
	source, err := vendorKeymapSource(string(opts.Source), s.Install, s.Index)
	if err != nil {
		return VendorPreview{}, err
	}
	if s.File == "" || importing != (s.Hash != "") {
		return VendorPreview{}, errs.New(errs.InvalidArgument, "请选择厂商方案，导入前请先预览")
	}
	body, err := read(source, s.File, MaxBytes)
	if err != nil {
		return VendorPreview{}, err
	}
	sum := sha256.Sum256(body)
	hash := hex.EncodeToString(sum[:])
	if importing && s.Hash != hash {
		return VendorPreview{}, errs.New(errs.Busy, "厂商方案已变更，请重新预览")
	}
	preview, err := PreviewVendor(bytes.NewReader(body), opts)
	preview.SourceHash = hash
	return preview, err
}
