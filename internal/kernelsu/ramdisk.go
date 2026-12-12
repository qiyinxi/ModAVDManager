package kernelsu

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
)

var (
	lz4LegacyMagic = []byte{0x02, 0x21, 0x4c, 0x18}
	cpioNewcMagic  = []byte("070701")
)

const (
	// MaxRamdiskBytes bounds ramdisk reads to guard against malformed inputs.
	MaxRamdiskBytes = 64 << 20
	// MaxDecompressedCPIO bounds the decompressed first ramdisk stream.
	MaxDecompressedCPIO = 128 << 20
	lz4LiteralBlockSize = 1 << 20
)

type cpioEntry struct {
	ino      uint32
	mode     uint32
	uid      uint32
	gid      uint32
	nlink    uint32
	mtime    uint32
	devmajor uint32
	devminor uint32
	rdevmaj  uint32
	rdevmin  uint32
	name     string
	data     []byte
}

// PatchRamdisk takes a stock Android Emulator ramdisk.img (which contains two concatenated
// lz4_legacy cpio streams: stream 0 with /init, followed by stream 1 with fstab.ranchu and
// /lib/modules), rewrites only stream 0 so that /init becomes /init.real and /init is ksuinit
// alongside /kernelsu.ko, and appends the trailing vendor ramdisk stream(s) verbatim.
func PatchRamdisk(baseRamdisk, ksuinitBytes, koBytes []byte) ([]byte, error) {
	if len(baseRamdisk) < 4 || !bytes.Equal(baseRamdisk[:4], lz4LegacyMagic) {
		return nil, fmt.Errorf("原版 ramdisk.img 不是 Android lz4_legacy 格式")
	}
	if len(ksuinitBytes) == 0 {
		return nil, fmt.Errorf("ksuinit 为空")
	}
	if len(koBytes) == 0 {
		return nil, fmt.Errorf("kernelsu.ko 为空")
	}

	stream0, tail, err := splitFirstLZ4LegacyStream(baseRamdisk)
	if err != nil {
		return nil, fmt.Errorf("解压 ramdisk.img 失败: %w", err)
	}
	entries, err := parseNewcCPIO(stream0)
	if err != nil {
		return nil, fmt.Errorf("解析 ramdisk cpio 失败: %w", err)
	}

	var maxIno uint32
	foundInit := false
	alreadyPatched := false
	outEntries := make([]cpioEntry, 0, len(entries)+2)
	for _, e := range entries {
		if e.ino > maxIno {
			maxIno = e.ino
		}
		if e.name == "init.real" {
			alreadyPatched = true
		}
	}
	if alreadyPatched {
		return nil, fmt.Errorf("输入的 ramdisk 已经包含 init.real，拒绝重复修补")
	}

	for _, e := range entries {
		if e.name == "kernelsu.ko" {
			continue
		}
		if e.name == "init" {
			foundInit = true
			e.name = "init.real"
		}
		outEntries = append(outEntries, e)
	}
	if !foundInit {
		return nil, fmt.Errorf("原版 ramdisk.img 第一段里找不到 /init")
	}

	outEntries = append(outEntries,
		cpioEntry{
			ino:   maxIno + 1,
			mode:  0o100750,
			nlink: 1,
			name:  "init",
			data:  ksuinitBytes,
		},
		cpioEntry{
			ino:   maxIno + 2,
			mode:  0o100644,
			nlink: 1,
			name:  "kernelsu.ko",
			data:  koBytes,
		},
	)

	newCPIO := packNewcCPIO(outEntries)
	encodedStream0 := encodeLZ4LegacyLiteral(newCPIO)
	result := make([]byte, 0, len(encodedStream0)+len(tail))
	result = append(result, encodedStream0...)
	result = append(result, tail...)
	return result, nil
}

// PatchRamdiskFile reads basePath, ksuinitPath, and koPath, builds the patched ramdisk,
// and writes it atomically to outPath.
func PatchRamdiskFile(basePath, ksuinitPath, koPath, outPath string) error {
	baseBytes, err := readBounded(basePath, MaxRamdiskBytes)
	if err != nil {
		return fmt.Errorf("读不了原版 ramdisk.img: %w", err)
	}
	ksuinitBytes, err := readBounded(ksuinitPath, 16<<20)
	if err != nil {
		return fmt.Errorf("读不了 ksuinit: %w", err)
	}
	koBytes, err := readBounded(koPath, 16<<20)
	if err != nil {
		return fmt.Errorf("读不了 kernelsu.ko: %w", err)
	}
	patched, err := PatchRamdisk(baseBytes, ksuinitBytes, koBytes)
	if err != nil {
		return err
	}

	dir := filepath.Dir(outPath)
	tmp, err := os.CreateTemp(dir, ".modavd-ramdisk-*.tmp")
	if err != nil {
		return fmt.Errorf("建不了临时 ramdisk 文件: %w", err)
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			os.Remove(tmpPath)
		}
	}()
	if _, err := tmp.Write(patched); err != nil {
		tmp.Close()
		return fmt.Errorf("写临时 ramdisk 失败: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return fmt.Errorf("落盘临时 ramdisk 失败: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("关闭临时 ramdisk 失败: %w", err)
	}
	if err := os.Rename(tmpPath, outPath); err != nil {
		return fmt.Errorf("替换实例 ramdisk 失败: %w", err)
	}
	cleanup = false
	return nil
}

func readBounded(path string, maxBytes int64) ([]byte, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%s 不是普通文件", path)
	}
	if fi.Size() > maxBytes {
		return nil, fmt.Errorf("%s 过大（%d 字节）", path, fi.Size())
	}
	return os.ReadFile(path)
}

func splitFirstLZ4LegacyStream(raw []byte) (decompressed, tail []byte, err error) {
	if len(raw) < 4 || !bytes.Equal(raw[:4], lz4LegacyMagic) {
		return nil, nil, fmt.Errorf("缺少 lz4_legacy 魔数")
	}
	pos := 4
	var out bytes.Buffer
	blocks := 0
	for pos+4 <= len(raw) {
		if bytes.Equal(raw[pos:pos+4], lz4LegacyMagic) {
			break
		}
		blen := int(binary.LittleEndian.Uint32(raw[pos : pos+4]))
		if blen <= 0 || pos+4+blen > len(raw) {
			return nil, nil, fmt.Errorf("偏移 %d 处的 lz4 块长度无效（%d）", pos, blen)
		}
		pos += 4
		dec, err := decompressLZ4Block(raw[pos:pos+blen], MaxDecompressedCPIO-out.Len())
		if err != nil {
			return nil, nil, fmt.Errorf("解压偏移 %d 处的 lz4 块失败: %w", pos, err)
		}
		out.Write(dec)
		pos += blen
		blocks++
	}
	if blocks == 0 {
		return nil, nil, fmt.Errorf("lz4_legacy 第一段不包含任何数据块")
	}
	return out.Bytes(), raw[pos:], nil
}

func decompressLZ4Block(src []byte, maxOut int) ([]byte, error) {
	out := make([]byte, 0, min(len(src)*2, maxOut))
	i, n := 0, len(src)
	for i < n {
		token := int(src[i])
		i++
		litLen := token >> 4
		if litLen == 15 {
			for {
				if i >= n {
					return nil, fmt.Errorf("literal 长度截断")
				}
				b := int(src[i])
				i++
				litLen += b
				if b != 255 {
					break
				}
			}
		}
		if i+litLen > n {
			return nil, fmt.Errorf("literal 数据截断")
		}
		if len(out)+litLen > maxOut {
			return nil, fmt.Errorf("解压结果超过上限")
		}
		out = append(out, src[i:i+litLen]...)
		i += litLen
		if i >= n {
			break
		}
		if i+2 > n {
			return nil, fmt.Errorf("match 偏移截断")
		}
		offset := int(src[i]) | int(src[i+1])<<8
		i += 2
		if offset == 0 || offset > len(out) {
			return nil, fmt.Errorf("无效的 match 偏移 %d（已输出 %d 字节）", offset, len(out))
		}
		matchLen := (token & 0x0f) + 4
		if (token & 0x0f) == 15 {
			for {
				if i >= n {
					return nil, fmt.Errorf("match 长度截断")
				}
				b := int(src[i])
				i++
				matchLen += b
				if b != 255 {
					break
				}
			}
		}
		if len(out)+matchLen > maxOut {
			return nil, fmt.Errorf("解压结果超过上限")
		}
		start := len(out) - offset
		for j := 0; j < matchLen; j++ {
			out = append(out, out[start+j])
		}
	}
	return out, nil
}

// encodeLZ4LegacyLiteral encodes data as a valid LZ4 legacy stream using literal-only blocks.
// It needs zero third-party dependencies, is deterministic, and is accepted directly by Linux's
// init/do_mounts_rd.c LZ4 legacy decompressor.
func encodeLZ4LegacyLiteral(data []byte) []byte {
	var out bytes.Buffer
	out.Write(lz4LegacyMagic)
	var lenBuf [4]byte
	for off := 0; off < len(data); off += lz4LiteralBlockSize {
		end := min(off+lz4LiteralBlockSize, len(data))
		chunk := data[off:end]
		n := len(chunk)
		var blk bytes.Buffer
		if n < 15 {
			blk.WriteByte(byte(n << 4))
		} else {
			blk.WriteByte(0xF0)
			rem := n - 15
			for rem >= 255 {
				blk.WriteByte(255)
				rem -= 255
			}
			blk.WriteByte(byte(rem))
		}
		blk.Write(chunk)
		binary.LittleEndian.PutUint32(lenBuf[:], uint32(blk.Len()))
		out.Write(lenBuf[:])
		out.Write(blk.Bytes())
	}
	return out.Bytes()
}

func parseNewcCPIO(buf []byte) ([]cpioEntry, error) {
	pos := 0
	var out []cpioEntry
	for pos+110 <= len(buf) {
		if !bytes.Equal(buf[pos:pos+6], cpioNewcMagic) {
			return nil, fmt.Errorf("偏移 %d 处不是 070701 newc cpio 头", pos)
		}
		hdr := buf[pos : pos+110]
		parseHex := func(a, b int) (uint32, error) {
			v, err := strconv.ParseUint(string(hdr[a:b]), 16, 32)
			return uint32(v), err
		}
		ino, err1 := parseHex(6, 14)
		mode, err2 := parseHex(14, 22)
		uid, err3 := parseHex(22, 30)
		gid, err4 := parseHex(30, 38)
		nlink, err5 := parseHex(38, 46)
		mtime, err6 := parseHex(46, 54)
		fsize, err7 := parseHex(54, 62)
		devmaj, err8 := parseHex(62, 70)
		devmin, err9 := parseHex(70, 78)
		rdevmaj, err10 := parseHex(78, 86)
		rdevmin, err11 := parseHex(86, 94)
		nsize, err12 := parseHex(94, 102)
		for _, e := range []error{err1, err2, err3, err4, err5, err6, err7, err8, err9, err10, err11, err12} {
			if e != nil {
				return nil, fmt.Errorf("偏移 %d 处的 cpio 头字段无效: %w", pos, e)
			}
		}
		if nsize == 0 || pos+110+int(nsize) > len(buf) {
			return nil, fmt.Errorf("偏移 %d 处的 cpio 文件名长度越界", pos)
		}
		name := string(buf[pos+110 : pos+110+int(nsize)-1])
		dataStart := align4(pos + 110 + int(nsize))
		if dataStart+int(fsize) > len(buf) {
			return nil, fmt.Errorf("偏移 %d 处的 cpio 文件内容越界", pos)
		}
		data := append([]byte(nil), buf[dataStart:dataStart+int(fsize)]...)
		pos = align4(dataStart + int(fsize))
		if name == "TRAILER!!!" {
			return out, nil
		}
		out = append(out, cpioEntry{
			ino: ino, mode: mode, uid: uid, gid: gid, nlink: nlink, mtime: mtime,
			devmajor: devmaj, devminor: devmin, rdevmaj: rdevmaj, rdevmin: rdevmin,
			name: name, data: data,
		})
	}
	return nil, fmt.Errorf("cpio 归档缺少 TRAILER!!!")
}

func packNewcCPIO(entries []cpioEntry) []byte {
	var out bytes.Buffer
	writeEntry := func(e cpioEntry) {
		nameBytes := append([]byte(e.name), 0)
		fmt.Fprintf(&out, "070701%08x%08x%08x%08x%08x%08x%08x%08x%08x%08x%08x%08x%08x",
			e.ino, e.mode, e.uid, e.gid, e.nlink, e.mtime, len(e.data),
			e.devmajor, e.devminor, e.rdevmaj, e.rdevmin, len(nameBytes), 0)
		out.Write(nameBytes)
		for out.Len()%4 != 0 {
			out.WriteByte(0)
		}
		out.Write(e.data)
		for out.Len()%4 != 0 {
			out.WriteByte(0)
		}
	}
	for _, e := range entries {
		writeEntry(e)
	}
	writeEntry(cpioEntry{nlink: 1, name: "TRAILER!!!"})
	for out.Len()%512 != 0 {
		out.WriteByte(0)
	}
	return out.Bytes()
}

func align4(v int) int {
	return (v + 3) &^ 3
}
