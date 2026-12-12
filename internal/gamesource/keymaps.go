// Copyright 2026 jinghero. SPDX-License-Identifier: AGPL-3.0-or-later
package gamesource

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"

	"modavd/internal/appproxy"
	"modavd/internal/errs"
)

const (
	keymapMaxEntries   = 4096
	keymapMaxInstances = 256
	keymapMaxMetadata  = 256 << 10
)

type KeymapInstall struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
	Path string `json:"path"`
}

type KeymapInstance struct {
	Source
	Name string `json:"name"`
}

type KeymapFile struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Shared bool   `json:"shared"`
}

func KeymapInstalls(kind string) ([]KeymapInstall, error) {
	if runtime.GOOS != "windows" {
		return nil, errs.New(errs.Unsupported, "查找本机厂商方案需要 Windows")
	}
	if kind != "" && kind != "mumu" && kind != "ldplayer" {
		return nil, errs.New(errs.InvalidArgument, "模拟器类型须为 mumu 或 ldplayer")
	}
	list := []KeymapInstall{}
	seen := map[string]bool{}
	for _, candidate := range []string{"mumu", "ldplayer"} {
		if kind != "" && kind != candidate {
			continue
		}
		for _, i := range installed(candidate) {
			id := i.id()
			if !seen[id] {
				seen[id] = true
				list = append(list, KeymapInstall{Kind: candidate, ID: id, Path: i.keymapInstallPath()})
			}
		}
	}
	return list, nil
}

func (i installation) keymapInstallPath() string {
	if i.kind == "mumu" {
		return filepath.Dir(filepath.Dir(i.exe))
	}
	return filepath.Dir(i.exe)
}

func keymapID(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])
}

func keymapLookup(kind, id string) (installation, error) {
	if kind != "mumu" && kind != "ldplayer" || id == "" {
		return installation{}, errs.New(errs.InvalidArgument, "请选择厂商模拟器的安装")
	}
	for _, i := range installed(kind) {
		if i.id() == id {
			return i, nil
		}
	}
	return installation{}, errs.New(errs.NotFound, "找不到所选模拟器安装")
}

func KeymapInstances(kind, install string) ([]KeymapInstance, error) {
	i, err := keymapLookup(kind, install)
	if err != nil {
		return nil, err
	}
	list, err := i.keymapInstances()
	if err != nil {
		return nil, keymapSourceError(err)
	}
	return list, nil
}

type keymapLayout struct{ data, prefix string }

type muMuKeymapConfig struct {
	Product struct {
		InstallDir string `json:"install_dir"`
	} `json:"product"`
	Engines map[string]struct {
		VMs struct {
			InstallDir string `json:"install_dir"`
		} `json:"vms"`
	} `json:"engines"`
}

func (i installation) keymapLayouts() ([]keymapLayout, error) {
	if i.kind == "ldplayer" {
		return []keymapLayout{{i.data, "leidian"}}, nil
	}
	base, err := openKeymapRoot(i.keymapInstallPath())
	if err != nil {
		return nil, err
	}
	defer base.Close()
	var cfg muMuKeymapConfig
	err = readKeymapMetadata(base, filepath.Join("configs", "install_config.json"), &cfg)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if err == nil && !i.ownsMuMuKeymaps(cfg) {
		return nil, errKeymapUnsafe
	}
	layouts := []keymapLayout{{i.data, "MuMuPlayer-12.0-"}, {i.data, "MuMuPlayer-15.0-"}}
	for n, engine := range []string{"nemux", "mumu15"} {
		if path := cfg.Engines[engine].VMs.InstallDir; path != "" {
			layouts[n].data = path
		}
	}
	return layouts, nil
}

func (i installation) ownsMuMuKeymaps(cfg muMuKeymapConfig) bool {
	return strings.EqualFold(filepath.Clean(cfg.Product.InstallDir), filepath.Clean(i.keymapInstallPath()))
}

func (i installation) keymapInstances() ([]KeymapInstance, error) {
	layouts, err := i.keymapLayouts()
	if err != nil {
		return nil, err
	}
	list := []KeymapInstance{}
	counts := map[int]int{}
	for _, layout := range layouts {
		rows, err := layout.instances(i.kind)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			counts[row.Index]++
		}
		list = append(list, rows...)
	}
	list = slices.DeleteFunc(list, func(p KeymapInstance) bool { return counts[p.Index] != 1 })
	slices.SortFunc(list, func(a, b KeymapInstance) int { return a.Index - b.Index })
	return list, nil
}

func (l keymapLayout) instances(kind string) ([]KeymapInstance, error) {
	data, err := openKeymapRoot(l.data)
	if err != nil {
		return nil, err
	}
	defer data.Close()
	entries, err := keymapDirEntries(data)
	if err != nil {
		return nil, err
	}
	var list []KeymapInstance
	visited := 0
	for _, entry := range entries {
		dir := entry.Name()
		suffix, ok := strings.CutPrefix(dir, l.prefix)
		index, err := strconv.Atoi(suffix)
		if !ok || !entry.IsDir() || err != nil || index < 0 || strconv.Itoa(index) != suffix {
			continue
		}
		visited++
		if visited > keymapMaxInstances {
			return nil, errKeymapBudget
		}
		vm, name, err := openKeymapInstance(data, kind, dir)
		if err != nil {
			continue
		}
		vm.Close()
		list = append(list, KeymapInstance{Source: Source{Kind: kind, Index: index}, Name: name})
	}
	return list, nil
}

func openKeymapInstance(data *os.Root, kind, dir string) (*os.Root, string, error) {
	vm, err := openKeymapDir(data, dir)
	if err != nil {
		return nil, "", err
	}
	name, err := keymapInstanceName(data, vm, kind, dir)
	if err != nil {
		vm.Close()
		return nil, "", err
	}
	return vm, name, nil
}

func keymapInstanceName(data, vm *os.Root, kind, dir string) (string, error) {
	if kind == "ldplayer" {
		var row struct {
			Name string `json:"statusSettings.playerName"`
		}
		err := readKeymapMetadata(data, filepath.Join("config", dir+".config"), &row)
		return row.Name, err
	}
	var row struct {
		Name string `json:"playerName"`
	}
	err := readKeymapMetadata(vm, filepath.Join("configs", "extra_config.json"), &row)
	return row.Name, err
}

func KeymapFiles(source Source) ([]KeymapFile, error) {
	var list []KeymapFile
	err := withKeymapFiles(source, func(_ *os.Root, files []KeymapFile) error {
		list = files
		return nil
	})
	return list, err
}

func ReadKeymapFile(source Source, file string, limit int) ([]byte, error) {
	var body []byte
	err := withKeymapFiles(source, func(root *os.Root, files []KeymapFile) error {
		for _, f := range files {
			if f.ID == file {
				var err error
				body, err = readKeymapFile(root, f.Name, limit)
				return err
			}
		}
		return os.ErrNotExist
	})
	return body, err
}

func withKeymapFiles(source Source, use func(*os.Root, []KeymapFile) error) error {
	if !source.Valid() {
		return errs.New(errs.InvalidArgument, "请选择源模拟器和实例")
	}
	i, err := keymapLookup(source.Kind, source.Install)
	if err != nil {
		return err
	}
	return keymapSourceError(i.withKeymapFiles(source.Index, use))
}

func (i installation) withKeymapFiles(index int, use func(*os.Root, []KeymapFile) error) error {
	layouts, err := i.keymapLayouts()
	if err != nil {
		return err
	}
	fileIDs := func(root *os.Root, files []KeymapFile) error {
		scope := i.id() + "\x00" + strconv.Itoa(index) + "\x00"
		for n := range files {
			files[n].ID = keymapID(scope + files[n].Name)
		}
		return use(root, files)
	}
	matched := 0
	for _, layout := range layouts {
		data, err := openKeymapRoot(layout.data)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		defer data.Close()
		dir := layout.prefix + strconv.Itoa(index)
		vm, _, err := openKeymapInstance(data, i.kind, dir)
		if err != nil {
			if i.kind == "ldplayer" {
				return err
			}
			continue
		}
		defer vm.Close()
		if i.kind == "ldplayer" {
			return ldKeymapFiles(data, vm, fileIDs)
		}
		matched++
	}
	if matched != 1 {
		return os.ErrNotExist
	}
	return i.muMuKeymapFiles(os.Getenv("APPDATA"), fileIDs)
}

func ldKeymapFiles(data, instance *os.Root, use func(*os.Root, []KeymapFile) error) error {
	var apps []struct {
		Package string `json:"packageName"`
	}
	if err := readKeymapMetadata(instance, "appsinfo.data", &apps); errors.Is(err, os.ErrNotExist) {
		return use(nil, []KeymapFile{})
	} else if err != nil {
		return err
	}
	packages := make(map[string]bool, len(apps))
	for _, app := range apps {
		if appproxy.ValidPackage(app.Package) {
			packages[app.Package] = true
		}
	}
	return listKeymapFiles(data, "customizeConfigs", true, func(name string) bool {
		if filepath.Ext(name) != ".kmp" {
			return false
		}
		stem := strings.TrimSuffix(name, ".kmp")
		at := strings.LastIndexByte(stem, '_')
		return at > 0 && packages[stem[:at]] && keymapDimensions(stem[at+1:])
	}, use)
}

func keymapDimensions(value string) bool {
	w, h, ok := strings.Cut(value, "x")
	width, we := strconv.Atoi(w)
	height, he := strconv.Atoi(h)
	return ok && we == nil && he == nil && width > 0 && height > 0 && width <= 16384 && height <= 16384 &&
		strconv.Itoa(width) == w && strconv.Itoa(height) == h
}

func (i installation) muMuKeymapFiles(appData string, use func(*os.Root, []KeymapFile) error) error {
	if appData == "" {
		return use(nil, []KeymapFile{})
	}
	settings, err := openKeymapRoot(filepath.Join(appData, "Netease", "MuMuPlayer"))
	if errors.Is(err, os.ErrNotExist) {
		return use(nil, []KeymapFile{})
	}
	if err != nil {
		return err
	}
	defer settings.Close()
	var owner muMuKeymapConfig
	if err := readKeymapMetadata(settings, "install_config.json", &owner); errors.Is(err, os.ErrNotExist) {
		return use(nil, []KeymapFile{})
	} else if err != nil {
		return err
	}
	if !i.ownsMuMuKeymaps(owner) {
		return use(nil, []KeymapFile{})
	}
	return listKeymapFiles(settings, filepath.Join("data", "keymapConfig"), true, func(name string) bool {
		stem, ok := strings.CutSuffix(name, ".json")
		pkg, scheme, named := strings.Cut(stem, "-")
		return ok && named && scheme != "" && appproxy.ValidPackage(pkg)
	}, use)
}

func listKeymapFiles(data *os.Root, folder string, shared bool, match func(string) bool, use func(*os.Root, []KeymapFile) error) error {
	base, err := openKeymapDir(data, folder)
	if errors.Is(err, os.ErrNotExist) {
		return use(nil, []KeymapFile{})
	}
	if err != nil {
		return err
	}
	defer base.Close()
	entries, err := keymapDirEntries(base)
	if err != nil {
		return err
	}
	files := []KeymapFile{}
	for _, entry := range entries {
		name := entry.Name()
		if entry.Type().IsRegular() && filepath.IsLocal(name) && !strings.ContainsAny(name, ":/\\") && match(name) {
			files = append(files, KeymapFile{Name: name, Shared: shared})
		}
	}
	slices.SortFunc(files, func(a, b KeymapFile) int { return strings.Compare(a.Name, b.Name) })
	return use(base, files)
}

func readKeymapMetadata(root *os.Root, name string, dst any) error {
	body, err := readKeymapFile(root, name, keymapMaxMetadata)
	if err != nil {
		return err
	}
	return json.Unmarshal(bytes.TrimPrefix(body, []byte{0xef, 0xbb, 0xbf}), dst)
}

var (
	errKeymapUnsafe = errors.New("unsafe path")
	errKeymapBudget = errors.New("keymap scan limit exceeded")
)

func keymapSourceError(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, os.ErrNotExist):
		return errs.New(errs.NotFound, "找不到所选厂商实例或方案").WithAdvice("可从方案文件手动导入")
	case errors.Is(err, errKeymapUnsafe):
		return errs.New(errs.InvalidArgument, "厂商方案路径含链接或非常规文件").WithAdvice("可从方案文件手动导入")
	case errors.Is(err, errKeymapBudget):
		return errs.New(errs.InvalidArgument, "厂商方案查找超出文件大小或数量限制").WithAdvice("可从方案文件手动导入")
	default:
		return errs.New(errs.InvalidArgument, "无法读取所选模拟器的方案目录或配置").WithAdvice("可从方案文件手动导入")
	}
}

func openKeymapRoot(path string) (*os.Root, error) {
	path = filepath.Clean(path)
	volume := filepath.VolumeName(path)
	if !filepath.IsAbs(path) || runtime.GOOS == "windows" && (len(volume) != 2 || volume[1] != ':') {
		return nil, errKeymapUnsafe
	}
	base := volume + string(filepath.Separator)
	anchor, err := os.OpenRoot(base)
	if err != nil {
		return nil, err
	}
	defer anchor.Close()
	return openKeymapDir(anchor, strings.TrimPrefix(path, base))
}

func openKeymapDir(root *os.Root, path string) (*os.Root, error) {
	current, err := root.OpenRoot(".")
	if err != nil {
		return nil, err
	}
	if path == "" || path == "." {
		return current, nil
	}
	for part := range strings.SplitSeq(path, string(filepath.Separator)) {
		next, err := openKeymapChildDir(current, part)
		current.Close()
		if err != nil {
			return nil, err
		}
		current = next
	}
	return current, nil
}

func openKeymapChildDir(root *os.Root, name string) (*os.Root, error) {
	before, err := root.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !before.IsDir() || keymapIsLink(before) {
		return nil, errKeymapUnsafe
	}
	dir, err := root.OpenRoot(name)
	if err != nil {
		return nil, err
	}
	after, err := dir.Stat(".")
	if err != nil || !os.SameFile(before, after) || keymapIsLink(after) {
		dir.Close()
		return nil, errKeymapUnsafe
	}
	return dir, nil
}

func readKeymapFile(root *os.Root, path string, limit int) ([]byte, error) {
	dir, err := openKeymapDir(root, filepath.Dir(path))
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	name := filepath.Base(path)
	before, err := dir.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !before.Mode().IsRegular() || keymapIsLink(before) {
		return nil, errKeymapUnsafe
	}
	if before.Size() > int64(limit) {
		return nil, errKeymapBudget
	}
	f, err := dir.Open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	after, err := f.Stat()
	if err != nil || !os.SameFile(before, after) || !keymapPlainFile(f, after) {
		return nil, errKeymapUnsafe
	}
	body, err := io.ReadAll(io.LimitReader(f, int64(limit)+1))
	if len(body) > limit {
		return nil, errKeymapBudget
	}
	return body, err
}

func keymapDirEntries(dir *os.Root) ([]os.DirEntry, error) {
	f, err := dir.Open(".")
	if err != nil {
		return nil, err
	}
	defer f.Close()
	entries, err := f.ReadDir(keymapMaxEntries + 1)
	if len(entries) > keymapMaxEntries {
		return nil, errKeymapBudget
	}
	if errors.Is(err, io.EOF) {
		err = nil
	}
	return entries, err
}
