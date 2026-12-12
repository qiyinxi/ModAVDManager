package report

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"modavd/internal/hostmem"
	"modavd/internal/root"
)

// sectionBootMemory judges, from the boot watch's memory records (hostmem), whether the computer ran short of memory
// while each of the last boots started (ModAVD/ModAVD#254), so that nobody has to ask whoever sent the package what
// else was running. collect-info.ps1 never had it (goOnlySections).
const sectionBootMemory = "开机期间的宿主内存（开机守护记录）"

// bootMemoryBoots: how many boots, the newest first.
const bootMemoryBoots = 5

// bootMemoryLine is the part of a boot watch log line this section reads.
type bootMemoryLine struct {
	Time   string          `json:"time"`
	Memory *hostmem.Sample `json:"memory"`
	Others *hostmem.Others `json:"other_emulators"`
}

// bootMemoryBoot is the records of one emulator process.
type bootMemoryBoot struct {
	instance int
	pid      uint32
	created  uint64
	first    time.Time // the first record's time
	started  time.Time // the first record's time minus its boot_s, when known
	samples  []hostmem.Sample
	others   []hostmem.Others
	topCPU   map[string]hostmem.CPUProcess
}

// readBootMemory reads the records of the boot watch logs in order (the .1 backup first); lines that are not JSON or
// carry neither field are skipped (a copied tail may start in the middle of a line).
func readBootMemory(paths ...string) []*bootMemoryBoot {
	type key struct {
		i       int
		pid     uint32
		created uint64
	}
	byKey := map[key]*bootMemoryBoot{}
	var boots []*bootMemoryBoot
	get := func(i int, pid uint32, created uint64, at time.Time, bootS int64) *bootMemoryBoot {
		k := key{i, pid, created}
		b := byKey[k]
		if b == nil {
			b = &bootMemoryBoot{instance: i, pid: pid, created: created, first: at}
			if bootS >= 0 && !at.IsZero() {
				b.started = at.Add(-time.Duration(bootS) * time.Second)
			}
			byKey[k] = b
			boots = append(boots, b)
		}
		return b
	}
	for _, p := range paths {
		data, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		sc := bufio.NewScanner(bytes.NewReader(data))
		sc.Buffer(make([]byte, 64<<10), 1<<20)
		for sc.Scan() {
			line := sc.Bytes()
			if !bytes.Contains(line, []byte(`"`+hostmem.Field+`"`)) && !bytes.Contains(line, []byte(`"`+hostmem.OthersField+`"`)) {
				continue
			}
			var l bootMemoryLine
			if json.Unmarshal(line, &l) != nil {
				continue
			}
			at, _ := time.Parse("2006-01-02T15:04:05.000Z07:00", l.Time)
			if s := l.Memory; s != nil {
				b := get(s.Instance, s.QemuPID, s.QemuCreated, at, s.BootS)
				b.samples = append(b.samples, *s)
				for _, p := range s.TopCPU {
					if p.Name == "" || strings.ContainsAny(p.Name, "/\\:\r\n") {
						continue
					}
					if b.topCPU == nil {
						b.topCPU = map[string]hostmem.CPUProcess{}
					}
					if old, ok := b.topCPU[p.Name]; !ok || p.Percent > old.Percent {
						b.topCPU[p.Name] = p
					}
				}
			}
			if o := l.Others; o != nil {
				b := get(o.Instance, o.QemuPID, o.QemuCreated, at, o.BootS)
				b.others = append(b.others, *o)
			}
		}
	}
	slices.Reverse(boots) // the logs are in time order: newest first
	return boots
}

// bootMemory writes the judgement of the last bootMemoryBoots boots in the boot watch logs copied into the package.
func (c *collector) bootMemory() error {
	c.section(sectionBootMemory)
	logs := filepath.Join(c.stage, root.LogsDir)
	boots := readBootMemory(filepath.Join(logs, "modavd-bootwatch.log.1"), filepath.Join(logs, "modavd-bootwatch.log"))
	for _, l := range bootMemoryText(boots) {
		c.L(l)
	}
	return nil
}

// bootMemoryText is the section's lines for boots (newest first).
func bootMemoryText(boots []*bootMemoryBoot) []string {
	if len(boots) == 0 {
		return []string{"开机守护日志里没有内存记录（这一版以前的开机守护不记这些）"}
	}
	var out []string
	for k, b := range boots {
		if k == bootMemoryBoots {
			out = append(out, fmt.Sprintf("更早的 %d 次开机略过", len(boots)-k))
			break
		}
		when := b.started
		if when.IsZero() {
			when = b.first
		}
		out = append(out, fmt.Sprintf("mas_%d %s 的开机（qemu pid %d）：", b.instance, when.Local().Format("2006-01-02 15:04"), b.pid))
		v := hostmem.Judge(b.samples, 0, hostmem.DenseMinutes)
		out = append(out, "  判断："+v.Conclusion())
		if d := v.Details(); d != "" {
			out = append(out, fmt.Sprintf("  头 %d 分钟：%s", hostmem.DenseMinutes, d))
		}
		if later := hostmem.Judge(b.samples, hostmem.DenseMinutes, -1); later.Samples > 0 {
			out = append(out, fmt.Sprintf("  %d 分钟以后（只记变化大的和每 10 分钟一次）：%s", hostmem.DenseMinutes, later.Details()))
		}
		if len(b.topCPU) > 0 {
			cpu := make([]hostmem.CPUProcess, 0, len(b.topCPU))
			for _, p := range b.topCPU {
				cpu = append(cpu, p)
			}
			slices.SortFunc(cpu, func(a, b hostmem.CPUProcess) int {
				if a.Percent != b.Percent {
					if a.Percent > b.Percent {
						return -1
					}
					return 1
				}
				return strings.Compare(a.Name, b.Name)
			})
			out = append(out, "  宿主 CPU 前几名（采样最高）："+hostmem.CPUText(cpu[:min(len(cpu), 5)]))
		}
		for n, o := range b.others {
			what := "开机时别的模拟器进程"
			if n == 0 && o.BootS >= 5*60 {
				what = fmt.Sprintf("开机后 %d 分钟（开机守护起来时）别的模拟器进程", o.BootS/60)
			} else if n > 0 {
				what = fmt.Sprintf("开机后 %d 分钟别的模拟器进程变成", max(0, o.BootS/60))
			}
			out = append(out, fmt.Sprintf("  %s：%s", what, hostmem.OthersText(o.List)))
		}
	}
	return out
}

