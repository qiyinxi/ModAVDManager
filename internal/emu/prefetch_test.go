package emu

import (
	"bytes"
	"debug/elf"
	"encoding/binary"
	"strings"
	"testing"
)

func TestLaunchPrefetchReport(t *testing.T) {
	// replaying in the background, two manifests
	status := "watchers: 5481 \r\nboot: replaying com.hypergryph.arknights\r\n" +
		"com.hypergryph.arknights: 312 MB, recorded 5 h ago\r\nde.jrpie.android.launcher: 2 MB, recorded 30 h ago\r\n"
	warn, msg := launchPrefetchReport(3, "", status)
	if warn || msg != "实例 3 启动预读: 守护已起（pid 5481）；本次开机在后台回放 com.hypergryph.arknights；"+
		"清单: com.hypergryph.arknights（312 MB，5 小时前录的），de.jrpie.android.launcher（2 MB，30 小时前录的）" {
		t.Errorf("replaying: %v %q", warn, msg)
	}
	// nothing recorded yet
	warn, msg = launchPrefetchReport(1, "", "watchers: 7\nboot: none (no manifest of at least 32 MB yet)\n")
	if warn || msg != "实例 1 启动预读: 守护已起（pid 7）；本次开机不回放（还没有够大的清单）；还没有清单（游戏开着 2 分钟后录）" {
		t.Errorf("none: %v %q", warn, msg)
	}
	// every boot state the script writes, and one this build does not know
	for state, want := range map[string]string{
		"not started": "本次开机还没回放",
		"replayed com.x: 12 of 30 files, 40 ranges, 12.0 MB requested in 0.50 s (24 MB/s), skipped: gone 0 size 0 mtime 1": "本次开机已回放 com.x" +
			"（12 of 30 files, 40 ranges, 12.0 MB requested in 0.50 s (24 MB/s), skipped: gone 0 size 0 mtime 1）",
		"partial com.x: 9 of 30 files, 20 ranges, 8.0 MB read in 120.00 s (0 MB/s), skipped: gone 0 size 0 mtime 0, io errors 0, short reads 0, partial files 1, planned 40.0 MB, STOPPED (deadline or signal), PARTIAL": "本次开机只回放了 com.x 的一部分" +
			"（9 of 30 files, 20 ranges, 8.0 MB read in 120.00 s (0 MB/s), skipped: gone 0 size 0 mtime 0, io errors 0, short reads 0, partial files 1, planned 40.0 MB, STOPPED (deadline or signal), PARTIAL）",
		"stale com.x (20 of 30 files changed)": "本次开机的清单已过期（游戏更新过），删掉了，下次玩的时候重录: com.x (20 of 30 files changed)",
		"failed com.x (exit 3)":                "本次开机回放失败: com.x (exit 3)",
		"something new":                        "something new",
	} {
		warn, msg = launchPrefetchReport(2, "", "watchers: 9\nboot: "+state+"\ncom.x: 40 MB, recorded 1 h ago\n")
		if warn || msg != "实例 2 启动预读: 守护已起（pid 9）；"+want+"；清单: com.x（40 MB，1 小时前录的）" {
			t.Errorf("%s: %v %q", state, warn, msg)
		}
	}
	// a manifest line this build does not know stays as it is
	if _, msg = launchPrefetchReport(2, "", "watchers: 9\nboot: not started\ncom.x: weird\n"); !strings.HasSuffix(msg, "清单: com.x（weird）") {
		t.Errorf("unknown manifest state: %q", msg)
	}
	// no watcher: a warning with what the script said
	warn, msg = launchPrefetchReport(4, "oops\n", "watchers: \nboot: not started\n")
	if !warn || msg != "实例 4 启动预读没起来: oops / watchers: \nboot: not started" {
		t.Errorf("no watcher: %v %q", warn, msg)
	}
	if warn, _ = launchPrefetchReport(4, "", ""); !warn {
		t.Error("empty status: no warning")
	}
}

// elfHeader is a 64-byte ELF header without program or section headers: what prefetchToolCheck looks at.
func elfHeader(class elf.Class, machine elf.Machine, typ elf.Type) []byte {
	var b bytes.Buffer
	b.Write([]byte{0x7f, 'E', 'L', 'F', byte(class), byte(elf.ELFDATA2LSB), byte(elf.EV_CURRENT), 0})
	b.Write(make([]byte, 8))
	le := binary.LittleEndian
	binary.Write(&b, le, uint16(typ))
	binary.Write(&b, le, uint16(machine))
	binary.Write(&b, le, uint32(elf.EV_CURRENT))
	if class == elf.ELFCLASS32 {
		binary.Write(&b, le, [3]uint32{})
		binary.Write(&b, le, uint32(0))
		binary.Write(&b, le, [6]uint16{52})
		return b.Bytes()
	}
	binary.Write(&b, le, [3]uint64{}) // entry, phoff, shoff
	binary.Write(&b, le, uint32(0))   // flags
	binary.Write(&b, le, [6]uint16{64})
	return b.Bytes()
}

func TestPrefetchToolCheck(t *testing.T) {
	if err := prefetchToolCheck(elfHeader(elf.ELFCLASS64, elf.EM_X86_64, elf.ET_DYN)); err != nil {
		t.Fatalf("x86_64 PIE refused: %v", err)
	}
	if err := prefetchToolCheck(elfHeader(elf.ELFCLASS64, elf.EM_X86_64, elf.ET_EXEC)); err != nil {
		t.Fatalf("x86_64 executable refused: %v", err)
	}
	for name, b := range map[string][]byte{
		"empty":       nil,
		"not elf":     []byte("#!/system/bin/sh\necho hi\n"),
		"arm64":       elfHeader(elf.ELFCLASS64, elf.EM_AARCH64, elf.ET_DYN),
		"32-bit":      elfHeader(elf.ELFCLASS32, elf.EM_386, elf.ET_DYN),
		"object":      elfHeader(elf.ELFCLASS64, elf.EM_X86_64, elf.ET_REL),
		"too large":   append(elfHeader(elf.ELFCLASS64, elf.EM_X86_64, elf.ET_DYN), make([]byte, 17<<20)...),
		"cut-off elf": elfHeader(elf.ELFCLASS64, elf.EM_X86_64, elf.ET_DYN)[:20],
	} {
		if err := prefetchToolCheck(b); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}
