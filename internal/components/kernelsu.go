package components

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"modavd/internal/errs"
	"modavd/internal/kernelsu"
	"modavd/internal/logx"
	"modavd/internal/root"
)

// Origin and verification describe independent attributes of the installed LKM.
const (
	KernelSUFromDownload     = "download"
	KernelSUFromImport       = "import"
	KernelSUVerifiedOfficial = "official"
	KernelSUVerifiedTrusted  = "trusted"
)

const (
	kernelSULKMSourceKey     = "ModAVD.LKMSource"
	kernelSULegacySourceKey  = "ModAVD.Source"
	kernelSUKernelVersionKey = "ModAVD.KernelVersion"
	kernelSULKMVerMagicKey   = "ModAVD.LKMVerMagic"
	kernelSULKMSHA256Key     = "ModAVD.LKMSHA256"
	maxKernelSULKMBytes      = 16 << 20
)

// kernelSUProfile is a variable so tests can swap in tiny test fixtures.
var kernelSUProfile = kernelsu.CurrentProfile

// KernelSUFile is one of the five files in sdk\kernelsu.
type KernelSUFile struct {
	Name        string   `json:"name"`
	Aliases     []string `json:"aliases,omitempty"`
	Size        int64    `json:"size"`
	Present     bool     `json:"present"`
	IsLKM       bool     `json:"is_lkm,omitempty"`
	DownloadURL string   `json:"download_url,omitempty"`
}

// KernelSUStatus describes the root's KernelSU component files under <sdk>\kernelsu.
type KernelSUStatus struct {
	Dir               string         `json:"dir"`
	Ready             bool           `json:"ready"`
	Source            string         `json:"source"` // kernel module acquisition, when recorded
	Version           string         `json:"version"`
	KernelVersion     string         `json:"kernel_version"`
	LKMVerMagic       string         `json:"lkm_vermagic,omitempty"`
	LKMSHA256         string         `json:"lkm_sha256,omitempty"`
	LKMVerification   string         `json:"lkm_verification,omitempty"`
	Files             []KernelSUFile `json:"files"`
	DownloadAvailable bool           `json:"download_available"`
	InstallSupported  bool           `json:"install_supported"`
}

// KernelSUImportResult is the result of ImportKernelSU (`components import-ksu`).
type KernelSUImportResult struct {
	Root     string         `json:"root"`
	From     string         `json:"from"`
	Used     []string       `json:"used"`
	Kept     []string       `json:"kept"`
	Skipped  bool           `json:"skipped"`
	SetAside string         `json:"set_aside"`
	Status   KernelSUStatus `json:"status"`
}

// ExpectedKernelVersion reads the system image's kernel-ranchu release release
// from r's RuntimeSDK, falling back to the profile default when the system image is not present yet.
func ExpectedKernelVersion(r *root.Root) string {
	fallback := kernelSUProfile().KernelRelease
	if r == nil {
		return fallback
	}
	return kernelSUExpectedVersion(r.RuntimeSDK(), fallback)
}

func kernelSUExpectedVersion(sdk, fallback string) string {
	kernelPath := filepath.Join(sdk, root.SystemImageDir, "kernel-ranchu")
	if release, _, err := kernelsu.ReadKernelRelease(kernelPath); err == nil && release != "" {
		return release
	}
	return fallback
}

// KernelSUState reads r's KernelSU component files (in the SDK the instances run on).
func KernelSUState(r *root.Root) KernelSUStatus {
	return KernelSUStateForSDK(r.RuntimeSDK())
}

// KernelSUStateForSDK reads the optional component from the SDK selected for use.
func KernelSUStateForSDK(sdk string) KernelSUStatus {
	profile := kernelSUProfile()
	dir := filepath.Join(sdk, root.KernelSUDir)
	wantKernel := kernelSUExpectedVersion(sdk, profile.KernelRelease)
	props := kernelSUProperties(dir)
	st := KernelSUStatus{
		Dir:               dir,
		KernelVersion:     wantKernel,
		Files:             make([]KernelSUFile, 0, len(profile.Files)),
		InstallSupported:  root.CurrentPlatform().Windows(),
		DownloadAvailable: root.CurrentPlatform().Windows() && kernelSUDownloadReady(profile) && wantKernel == profile.KernelRelease,
	}
	all := true
	for _, f := range profile.Files {
		p := filepath.Join(dir, f.Name)
		fi, err := os.Stat(p)
		present := false
		size := f.Size
		if err == nil && fi.Mode().IsRegular() && fi.Size() > 0 {
			if f.IsLKM {
				size = fi.Size()
				if fi.Size() <= maxKernelSULKMBytes {
					if data, rerr := os.ReadFile(p); rerr == nil {
						trusted := props[kernelSULKMSHA256Key]
						if vm, verr := validateKernelSULKM(data, wantKernel, f, trusted); verr == nil {
							present = true
							st.LKMVerMagic = vm
							if trusted == "" {
								trusted = f.SHA256
							}
							st.LKMSHA256 = strings.ToLower(trusted)
							st.LKMVerification = KernelSUVerifiedTrusted
							if int64(len(data)) == f.Size && strings.EqualFold(st.LKMSHA256, f.SHA256) {
								st.LKMVerification = KernelSUVerifiedOfficial
							}
						}
					}
				}
			} else {
				if fi.Size() == f.Size {
					data, err := os.ReadFile(p)
					sum := sha256.Sum256(data)
					present = err == nil && strings.EqualFold(hex.EncodeToString(sum[:]), f.SHA256)
				}
			}
		}
		all = all && present
		downloadURL := f.DownloadURL
		if f.IsLKM && !st.DownloadAvailable {
			downloadURL = ""
		}
		st.Files = append(st.Files, KernelSUFile{
			Name:        f.Name,
			Aliases:     append([]string(nil), f.Aliases...),
			Size:        size,
			Present:     present,
			IsLKM:       f.IsLKM,
			DownloadURL: downloadURL,
		})
	}
	st.Version = root.Revision(dir)
	st.Source = kernelSULKMSource(props)
	if st.LKMVerMagic == "" {
		st.LKMVerMagic = props[kernelSULKMVerMagicKey]
	}
	st.Ready = st.InstallSupported && all && strings.EqualFold(st.Version, profile.Version)
	return st
}

// KernelSUComplete performs full integrity verification (pinned SHA-256 + LKM vermagic + source.properties)
// on dir. Returns nil when ready, or an explanatory error.
func KernelSUComplete(dir, wantKernel string) error {
	profile := kernelSUProfile()
	if wantKernel != profile.KernelRelease {
		return fmt.Errorf("KernelSU 不支持完整版本为 %s 的内核", wantKernel)
	}
	for _, f := range profile.Files {
		p := filepath.Join(dir, f.Name)
		fi, err := os.Stat(p)
		if err != nil || !fi.Mode().IsRegular() || fi.Size() <= 0 {
			return fmt.Errorf("缺少 %s", f.Name)
		}
		if f.IsLKM {
			if fi.Size() > maxKernelSULKMBytes {
				return fmt.Errorf("%s 体积异常（%d 字节）", f.Name, fi.Size())
			}
			data, err := os.ReadFile(p)
			if err != nil {
				return fmt.Errorf("读不了 %s: %w", f.Name, err)
			}
			if _, err := validateKernelSULKM(data, wantKernel, f, kernelSUProperties(dir)[kernelSULKMSHA256Key]); err != nil {
				return fmt.Errorf("%s 校验失败: %w", f.Name, err)
			}
			continue
		}
		if fi.Size() != f.Size {
			return fmt.Errorf("%s 大小不对（是 %d，应为 %d）", f.Name, fi.Size(), f.Size)
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return fmt.Errorf("读不了 %s: %w", f.Name, err)
		}
		sum := sha256.Sum256(data)
		if got := hex.EncodeToString(sum[:]); !strings.EqualFold(got, f.SHA256) {
			return fmt.Errorf("%s 的 SHA-256 不匹配（是 %s，应为 %s）", f.Name, got, f.SHA256)
		}
	}
	if rev := root.Revision(dir); !strings.EqualFold(rev, profile.Version) {
		return fmt.Errorf("source.properties 版本不匹配（是 %q，应为 %q）", rev, profile.Version)
	}
	return nil
}

func kernelSUProperties(dir string) map[string]string {
	data, err := root.ReadFileShared(filepath.Join(dir, "source.properties"))
	if err != nil {
		return nil
	}
	_, values := root.ReadKeyValues(data, false)
	return values
}

// Before acquisition was recorded separately, import could also mean download.
func kernelSULKMSource(props map[string]string) string {
	switch source := props[kernelSULKMSourceKey]; source {
	case KernelSUFromDownload, KernelSUFromImport:
		return source
	case "":
		if props[kernelSULegacySourceKey] == KernelSUFromDownload {
			return KernelSUFromDownload
		}
	}
	return ""
}

func validateKernelSULKM(data []byte, release string, file kernelsu.File, trusted string) (string, error) {
	if trusted == "" {
		trusted = file.SHA256
		if file.Size > 0 && int64(len(data)) != file.Size {
			return "", fmt.Errorf("KernelSU 模块大小与固定清单不符")
		}
	}
	if decoded, err := hex.DecodeString(trusted); err != nil || len(decoded) != sha256.Size {
		return "", fmt.Errorf("没有可信的 KernelSU 模块 SHA-256")
	}
	sum := sha256.Sum256(data)
	if !strings.EqualFold(trusted, hex.EncodeToString(sum[:])) {
		return "", fmt.Errorf("KernelSU 模块 SHA-256 与固定值不符")
	}
	return kernelsu.ValidateLKM(data, release)
}

// KernelSUImportFiles turns CLI paths into ImportFiles: regular files are taken as-is;
// directories are scanned for KernelSU canonical names, upstream release aliases, and *.ko files.
func KernelSUImportFiles(paths []string) ([]ImportFile, error) {
	profile := kernelSUProfile()
	known := map[string]bool{}
	for _, f := range profile.Files {
		known[strings.ToLower(f.Name)] = true
		for _, a := range f.Aliases {
			known[strings.ToLower(a)] = true
		}
	}
	var out []ImportFile
	for _, p := range paths {
		fi, err := os.Stat(p)
		if err != nil {
			return nil, errs.Newf(errs.NotFound, "找不到 %s", p)
		}
		if !fi.IsDir() {
			out = append(out, ImportFile{Path: p})
			continue
		}
		entries, err := os.ReadDir(p)
		if err != nil {
			return nil, errs.Wrap(errs.Internal, err, "读不了文件夹 "+p)
		}
		before := len(out)
		for _, e := range entries {
			if e.IsDir() {
				continue
			}
			low := strings.ToLower(e.Name())
			if known[low] || strings.HasSuffix(low, ".ko") {
				q := filepath.Join(p, e.Name())
				if st, serr := os.Stat(q); serr == nil && st.Mode().IsRegular() {
					out = append(out, ImportFile{Path: q})
				}
			}
		}
		if len(out) == before {
			return nil, errs.Newf(errs.InvalidArgument, "文件夹 %s 里没有 KernelSU 组件文件（%s）", p, strings.Join(kernelSUNames(profile), "、"))
		}
	}
	return out, nil
}

func kernelSUNames(profile kernelsu.Profile) []string {
	names := make([]string, len(profile.Files))
	for k, f := range profile.Files {
		names[k] = f.Name
	}
	return names
}

type ksuImportItem struct {
	ImportFile
	size     int64
	slot     int
	lkmBytes []byte
	vermagic string
}

// ImportKernelSU verifies and installs the five KernelSU component files into <root>\sdk\kernelsu.
// Pinned upstream binaries (ksuinit, ksud, KernelSU.apk, meta-overlayfs.zip) are verified by size and SHA-256;
// kernelsu.ko is verified as an x86_64 KernelSU LKM matching the root's kernel-ranchu version.
// Existing valid files in sdk\kernelsu are kept when omitted from this import.
func ImportKernelSU(ctx context.Context, r *root.Root, files []ImportFile, o Options) (*KernelSUImportResult, error) {
	return installKernelSUComponents(ctx, r, files, o, KernelSUFromImport)
}

func installKernelSUComponents(ctx context.Context, r *root.Root, files []ImportFile, o Options, from string) (res *KernelSUImportResult, err error) {
	if fetchGOOS != "windows" {
		return nil, errs.New(errs.Unsupported, "当前系统不支持 KernelSU 组件导入").WithAdvice("目前仅支持 Windows x86_64 模拟器")
	}
	if r == nil {
		return nil, errs.New(errs.NotFound, "找不到 ModAVD 根目录")
	}
	profile := kernelSUProfile()
	if len(files) == 0 {
		return nil, errs.New(errs.Usage, "没有给要导入的 KernelSU 文件").
			WithAdvice("给出 KernelSU 组件文件：" + strings.Join(kernelSUNames(profile), "、"))
	}
	if o.Log == nil {
		o.Log = logx.Nop()
	}
	f := &fetcher{r: r, o: o, sdk: r.SDK()}
	emulator := filepath.Join("sdk", "emulator", root.CurrentPlatform().Emulator)
	if _, err := os.Stat(filepath.Join(f.sdk, "emulator", root.CurrentPlatform().Emulator)); err != nil {
		return nil, errs.Newf(errs.NotReady, "这里没有 %s，不像是 ModAVD 的文件夹：%s", emulator, r.Dir)
	}
	if r.LocalSDKRoot() != "" {
		return nil, errs.New(errs.NotReady, "这个根目录在 mas-avd.json 里设了 sdkRoot（开发用的本地 SDK），不导入组件").
			WithAdvice(`实例用的是那份 SDK；要给这个根目录的 sdk\ 导入，先去掉 sdkRoot`)
	}
	f.openLog()
	defer f.closeLog()
	lock, err := f.lock()
	if err != nil {
		return nil, err
	}
	defer lock.Unlock()
	defer func() {
		if err != nil {
			if f.where != "" {
				f.note("失败：" + f.where)
			}
			f.note("原因：" + errs.As(err).Error())
			f.clearStaging()
		}
		f.note(fmt.Sprintf("退出码 %d", errs.ExitCode(err)))
	}()

	if from == KernelSUFromDownload {
		f.say("ModAVD：安装下载的 KernelSU 组件文件")
	} else {
		f.say("ModAVD：导入 KernelSU 组件文件")
	}
	f.say("文件夹：" + r.Dir)
	f.clearStaging()

	wantKernel := ExpectedKernelVersion(r)
	if wantKernel != profile.KernelRelease {
		return nil, importRejected(ImportReasonMismatch, "KernelSU 不支持完整版本为 %s 的内核", wantKernel)
	}
	items, err := classifyKernelSUImport(files, profile, wantKernel, strings.ToLower(strings.TrimSpace(o.KernelSULKMSHA256)), o.KernelSUFromPage)
	if err != nil {
		return nil, err
	}
	res = &KernelSUImportResult{Root: r.Dir, From: from, Used: []string{}, Kept: []string{}}
	need := int64(200 << 20)
	for _, it := range items {
		f.note(fmt.Sprintf("  给的文件：%s（%d 字节）", it.name(), it.size))
		need += it.size
	}
	if err := f.importSpace(need); err != nil {
		return nil, err
	}

	staging := filepath.Join(f.stagingRoot(), "kernelsu")
	f.removeStaging(staging)
	out := filepath.Join(staging, root.KernelSUDir)
	if err := os.MkdirAll(out, 0o755); err != nil {
		return nil, errs.Wrap(errs.Internal, err, "建不了 "+out+"："+err.Error())
	}
	defer f.removeStaging(staging)

	have := make([]bool, len(profile.Files))
	source := from
	vermagic := ""
	var importedLKMHash string
	for _, it := range items {
		if ctx.Err() != nil {
			return nil, canceled(ctx)
		}
		want := profile.Files[it.slot]
		f.where = "校验 " + it.name()
		f.say(fmt.Sprintf("校验 %s（%s）…", it.name(), want.Name))
		if want.IsLKM {
			if have[it.slot] {
				return nil, importRejected(ImportReasonMismatch, "一次只能导入一个 kernelsu.ko")
			}
			sum := sha256.Sum256(it.lkmBytes)
			importedLKMHash = hex.EncodeToString(sum[:])
			vermagic = it.vermagic
			if err := os.WriteFile(filepath.Join(out, want.Name), it.lkmBytes, 0o644); err != nil {
				return nil, errs.Wrap(errs.Internal, err, "写不了 "+want.Name+"："+err.Error())
			}
			have[it.slot] = true
		} else {
			var sum string
			if have[it.slot] {
				sum, err = f.readHashed(ctx, it.Path, sha256.New(), nil, it.name(), want.Size)
			} else {
				sum, err = f.copyHashed(ctx, it.Path, filepath.Join(out, want.Name), it.name(), want.Size)
			}
			if err != nil {
				return nil, err
			}
			if !strings.EqualFold(sum, want.SHA256) {
				return nil, importRejected(ImportReasonMismatch, "%s 和 KernelSU v%s 的 %s 大小一样，SHA-256 却对不上（是 %s，应为 %s）",
					it.name(), profile.Version, want.Name, sum, want.SHA256)
			}
			have[it.slot] = true
		}
		res.Used = append(res.Used, it.name())
	}

	target := filepath.Join(f.sdk, root.KernelSUDir)
	if KernelSUComplete(target, wantKernel) == nil {
		sameLKM := importedLKMHash == ""
		if importedLKMHash != "" {
			if existing, rerr := os.ReadFile(filepath.Join(target, "kernelsu.ko")); rerr == nil {
				sum := sha256.Sum256(existing)
				sameLKM = strings.EqualFold(hex.EncodeToString(sum[:]), importedLKMHash)
			}
		}
		if sameLKM {
			f.say(`sdk\` + root.KernelSUDir + " 里五个文件都已齐全、校验无误，没有改动")
			res.Skipped = true
			res.Status = KernelSUState(r)
			return res, nil
		}
	}

	var missing []string
	existingProps := kernelSUProperties(target)
	for k, pf := range profile.Files {
		if have[k] {
			continue
		}
		existingPath := filepath.Join(target, pf.Name)
		if pf.IsLKM {
			if data, rerr := os.ReadFile(existingPath); rerr == nil && len(data) > 0 && len(data) <= maxKernelSULKMBytes {
				if vm, verr := validateKernelSULKM(data, wantKernel, pf, existingProps[kernelSULKMSHA256Key]); verr == nil {
					sum := sha256.Sum256(data)
					importedLKMHash = hex.EncodeToString(sum[:])
					if werr := os.WriteFile(filepath.Join(out, pf.Name), data, 0o644); werr == nil {
						vermagic = vm
						source = kernelSULKMSource(existingProps)
						res.Kept = append(res.Kept, pf.Name)
						continue
					}
				}
			}
			missing = append(missing, pf.Name)
			continue
		}
		if fi, serr := os.Stat(existingPath); serr == nil && fi.Mode().IsRegular() && fi.Size() == pf.Size {
			sum, cerr := f.copyHashed(ctx, existingPath, filepath.Join(out, pf.Name), pf.Name, pf.Size)
			if errs.CodeOf(cerr) == errs.Canceled {
				return nil, cerr
			}
			if cerr == nil && strings.EqualFold(sum, pf.SHA256) {
				res.Kept = append(res.Kept, pf.Name)
				continue
			}
			os.Remove(filepath.Join(out, pf.Name))
		}
		missing = append(missing, pf.Name)
	}
	if len(missing) > 0 {
		return nil, importRejected(ImportReasonIncomplete, "还缺 %s，什么也没有改", strings.Join(missing, "、")).
			WithAdvice("请把 KernelSU 所需的五个文件一起导入：" + strings.Join(kernelSUNames(profile), "、"))
	}

	props := fmt.Sprintf("Pkg.Desc=KernelSU LKM and tools for ModAVD.\nPkg.Revision=%s\n%s=%s\n%s=%s\n%s=%s\n%s=%s\n",
		profile.Version, kernelSULKMSourceKey, source,
		kernelSUKernelVersionKey, wantKernel, kernelSULKMVerMagicKey, vermagic, kernelSULKMSHA256Key, importedLKMHash)
	if err := os.WriteFile(filepath.Join(out, "source.properties"), []byte(props), 0o644); err != nil {
		return nil, errs.Wrap(errs.Internal, err, "写不了 source.properties："+err.Error())
	}
	if err := KernelSUComplete(out, wantKernel); err != nil {
		return nil, rejected("KernelSU 文件校验失败：%v", err)
	}
	if ctx.Err() != nil {
		return nil, canceled(ctx)
	}

	aside, err := f.placeKernelSU(out, target, wantKernel)
	res.SetAside = setAsideRel(f.sdk, aside)
	if err != nil {
		return nil, err
	}
	f.say(`已装好：sdk\` + root.KernelSUDir)
	res.Status = KernelSUState(r)
	return res, nil
}

func (f *fetcher) placeKernelSU(extracted, target, wantKernel string) (setAside string, err error) {
	f.where = `把校验好的 KernelSU 组件挪到 sdk\` + root.KernelSUDir
	if _, err := os.Lstat(target); err == nil {
		setAside, err = asideName(target, time.Now())
		if err != nil {
			return "", errs.Wrap(errs.Internal, err, "选不了旧目录迁移位置："+err.Error())
		}
		if err := moveComponent(target, setAside); err != nil {
			return "", errs.Wrap(errs.Internal, err, `挪不开原有的 sdk\`+root.KernelSUDir+"："+err.Error())
		}
		f.warn(fmt.Sprintf(`  原有的 sdk\%s 已改名为 %s，确认没用后可以自己删掉`, root.KernelSUDir, filepath.Base(setAside)))
	}
	moveErr := os.MkdirAll(filepath.Dir(target), 0o755)
	if moveErr == nil {
		moveErr = installComponent(extracted, target)
	}
	if moveErr != nil {
		if setAside != "" && moveComponent(setAside, target) == nil {
			f.warn(fmt.Sprintf(`  新的挪不进去，已把 %s 改回 sdk\%s`, filepath.Base(setAside), root.KernelSUDir))
			setAside = ""
		}
		return setAside, errs.Wrap(errs.Internal, moveErr, `挪不进 sdk\`+root.KernelSUDir+"："+moveErr.Error())
	}
	if err := KernelSUComplete(target, wantKernel); err != nil {
		return setAside, rejected(`装完后 sdk\%s 校验未通过：%v`, root.KernelSUDir, err)
	}
	return setAside, nil
}

// kernelSULKMAdvice is what to do about a refused kernelsu.ko. The command line can pass --lkm-sha256; the manager's
// page (fromPage) cannot, so there it says whether the official module can be downloaded and names the whole command
// for a self-built one.
func kernelSULKMAdvice(profile kernelsu.Profile, fromPage bool) string {
	if !fromPage {
		return "请用与当前内核完全匹配的受信构建，自编模块需用 --lkm-sha256 显式确认 SHA-256"
	}
	const own = "自己编的模块请在命令行导入：modavd components import-ksu <文件> --lkm-sha256 <它的 SHA-256>"
	if !kernelSUDownloadReady(profile) {
		return "正式的 KernelSU 模块尚未发布，管理器里还不能导入 kernelsu.ko；" + own
	}
	return "管理器里只能导入正式发布的 KernelSU 模块，可以在「KernelSU 组件」那块点「下载…」获取；" + own
}

func classifyKernelSUImport(files []ImportFile, profile kernelsu.Profile, wantKernel, trusted string, fromPage bool) ([]ksuImportItem, error) {
	lkmSlot := -1
	for k, f := range profile.Files {
		if f.IsLKM {
			lkmSlot = k
			break
		}
	}
	var items []ksuImportItem
	for _, in := range files {
		fi, err := os.Stat(in.Path)
		if err != nil {
			return nil, errs.Newf(errs.NotFound, "找不到 %s", in.name())
		}
		if !fi.Mode().IsRegular() {
			return nil, importRejected(ImportReasonUnknown, "%s 不是普通文件", in.name())
		}
		it := ksuImportItem{ImportFile: in, size: fi.Size(), slot: -1}
		for k, pf := range profile.Files {
			if !pf.IsLKM && pf.Size == fi.Size() {
				it.slot = k
				break
			}
		}
		if it.slot < 0 && lkmSlot >= 0 && fi.Size() > 0 && fi.Size() <= maxKernelSULKMBytes {
			isKoName := strings.HasSuffix(strings.ToLower(in.name()), ".ko")
			if isKoName || hasELFMagic(in.Path) {
				data, rerr := os.ReadFile(in.Path)
				if rerr != nil {
					return nil, errs.Wrap(errs.Internal, rerr, "读不了 "+in.name()+"："+rerr.Error())
				}
				vm, verr := validateKernelSULKM(data, wantKernel, profile.Files[lkmSlot], trusted)
				if verr != nil {
					return nil, importRejected(ImportReasonMismatch, "%s 不是匹配当前系统镜像内核（%s）的 KernelSU 内核模块：%v", in.name(), wantKernel, verr).
						WithAdvice(kernelSULKMAdvice(profile, fromPage))
				}
				it.slot = lkmSlot
				it.lkmBytes = data
				it.vermagic = vm
			}
		}
		if it.slot < 0 {
			return nil, importRejected(ImportReasonUnknown, "%s（%d 字节）不是 KernelSU v%s 所需的组件文件之一（%s）",
				in.name(), fi.Size(), profile.Version, strings.Join(kernelSUNames(profile), "、"))
		}
		items = append(items, it)
	}
	return items, nil
}

func hasELFMagic(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	var hdr [4]byte
	n, err := f.Read(hdr[:])
	return err == nil && n == 4 && bytes.Equal(hdr[:], []byte{0x7f, 'E', 'L', 'F'})
}
