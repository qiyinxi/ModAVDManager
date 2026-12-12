package kernelsu

import (
	"bytes"
	"debug/elf"
	"encoding/binary"
	"fmt"
	"os"
	"strings"
)

// ReadKernelRelease reads the x86 Linux bzImage boot-protocol kernel_version string
// from kernel-ranchu (header magic "HdrS" at 0x202, version offset uint16 at 0x20E + 0x200).
// Returns the full release string (e.g. "6.1.23-android14-4-00257-g7e35917775b8-ab9964412")
// and the leading X.Y.Z version prefix (e.g. "6.1.23").
func ReadKernelRelease(kernelPath string) (release, versionPrefix string, err error) {
	f, err := os.Open(kernelPath)
	if err != nil {
		return "", "", err
	}
	defer f.Close()

	// Boot header + version string sit within the first 64 KiB of bzImage.
	buf := make([]byte, 64<<10)
	n, rerr := f.Read(buf)
	if n < 0x220 {
		if rerr != nil {
			return "", "", rerr
		}
		return "", "", fmt.Errorf("kernel-ranchu 太小（%d 字节），不是有效的 x86 bzImage", n)
	}
	buf = buf[:n]
	return parseBzImageRelease(buf)
}

func parseBzImageRelease(buf []byte) (release, versionPrefix string, err error) {
	if len(buf) < 0x220 || !bytes.Equal(buf[0x202:0x206], []byte("HdrS")) {
		return "", "", fmt.Errorf("kernel-ranchu 缺少 x86 bzImage 头标识（HdrS）")
	}
	off := int(binary.LittleEndian.Uint16(buf[0x20E:0x210])) + 0x200
	if off < 0x200 || off >= len(buf) {
		return "", "", fmt.Errorf("kernel-ranchu 的版本偏移（%#x）超出文件头范围", off)
	}
	end := bytes.IndexByte(buf[off:], 0)
	if end <= 0 {
		return "", "", fmt.Errorf("kernel-ranchu 的版本字符串未以 NUL 结尾")
	}
	raw := strings.TrimSpace(string(buf[off : off+end]))
	fields := strings.Fields(raw)
	if len(fields) == 0 {
		return "", "", fmt.Errorf("kernel-ranchu 的版本字符串为空")
	}
	release = fields[0]
	versionPrefix, _, _ = strings.Cut(release, "-")
	return release, versionPrefix, nil
}

// ValidateLKM reads the kernel loader metadata for a non-unloadable x86_64 KernelSU LKM.
func ValidateLKM(koBytes []byte, expectedRelease string) (string, error) {
	module, err := elf.NewFile(bytes.NewReader(koBytes))
	if err != nil || module.Class != elf.ELFCLASS64 || module.Data != elf.ELFDATA2LSB ||
		module.Type != elf.ET_REL || module.Machine != elf.EM_X86_64 {
		return "", fmt.Errorf("不是有效的 x86_64 ELF 内核模块")
	}
	defer module.Close()
	var sec *elf.Section
	for _, candidate := range module.Sections {
		if candidate.Flags&elf.SHF_COMPRESSED != 0 {
			return "", fmt.Errorf("KernelSU 内核模块不能含压缩 ELF 节")
		}
		if candidate.Name == ".modinfo" {
			if sec != nil {
				return "", fmt.Errorf("模块缺少有效的 .modinfo 节")
			}
			sec = candidate
		}
	}
	if sec == nil || sec.Type != elf.SHT_PROGBITS || sec.Size > uint64(len(koBytes)) {
		return "", fmt.Errorf("模块缺少有效的 .modinfo 节")
	}
	info, err := sec.Data()
	if err != nil || len(info) == 0 || info[len(info)-1] != 0 {
		return "", fmt.Errorf("读不了模块的 .modinfo 节")
	}
	var name, vermagic string
	for _, entry := range strings.Split(string(info), "\x00") {
		key, value, _ := strings.Cut(entry, "=")
		switch key {
		case "name":
			if name != "" || value != "kernelsu" {
				return "", fmt.Errorf("模块 modinfo 里没有唯一的 name=kernelsu")
			}
			name = value
		case "vermagic":
			if vermagic != "" || value == "" {
				return "", fmt.Errorf("模块缺少唯一的 vermagic")
			}
			vermagic = strings.TrimSpace(value)
		}
	}
	if name == "" {
		return "", fmt.Errorf("模块 modinfo 里没有唯一的 name=kernelsu")
	}
	if fields := strings.Fields(vermagic); len(fields) == 0 || fields[0] != expectedRelease {
		return vermagic, fmt.Errorf("内核模块 vermagic 为「%s」，与当前系统镜像内核（%s）不匹配", vermagic, expectedRelease)
	}
	symbols, err := module.Symbols()
	if err != nil {
		return "", fmt.Errorf("读不了 KernelSU 模块符号表")
	}
	for _, sym := range symbols {
		if sym.Name == "cleanup_module" && sym.Section != elf.SHN_UNDEF {
			return "", fmt.Errorf("KernelSU 模块仍支持在线卸载，不能启用")
		}
	}
	return vermagic, nil
}
