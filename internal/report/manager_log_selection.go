package report

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"

	"modavd/internal/root"
)

var managerLogHeader = regexp.MustCompile(`(?m)^\d{4}-\d\d-\d\d \d\d:\d\d:\d\d\.\d{3} \[[^\]\r\n]+\] `)
var managerJobPrefix = regexp.MustCompile(`^\[j[0-9]+\] `)
var managerJobStart = regexp.MustCompile(`^开始(?:[^\r\n]+实例 [0-9]+|补全组件|收集问题信息|导入 Google Play 商店的文件|导入 KernelSU 组件文件|整包更新)\r?\n$`)
var logInstanceRef = regexp.MustCompile(`(?i)(实例\s*|\binstance\s+|mas_|modavd-bridge-|emulator-|SHM_videmulator)([0-9]+)`)

// An operation may mention both source and destination, including a second instance
// in an indented error. Only keep the record when all its explicit owners are selected.
func (c *collector) logRecordOwners(record []byte) (attributed, allowed bool) {
	refs := logInstanceRef.FindAllSubmatch(record, -1)
	for _, ref := range refs {
		i, err := strconv.Atoi(string(ref[2]))
		if err != nil {
			return true, false
		}
		if bytes.EqualFold(ref[1], []byte("emulator-")) || bytes.EqualFold(ref[1], []byte("SHM_videmulator")) {
			index, ok := c.plan.IndexOfConsole(i)
			if !ok {
				return true, false
			}
			i = index
		}
		if !c.opt.includes(i) {
			return true, false
		}
	}
	return len(refs) > 0, true
}

func (c *collector) copyManagerLog(src, dst string) error {
	in, err := root.OpenShared(src)
	if err != nil {
		return err
	}
	defer in.Close()
	info, err := in.Stat()
	if err != nil {
		return err
	}
	start := max(0, info.Size()-managerLogTailBytes)
	data, err := io.ReadAll(io.NewSectionReader(in, start, info.Size()-start))
	if err != nil {
		return err
	}
	// A tail can start mid-message. A growing file can also end mid-line;
	// its partial last record does not yet identify every participant.
	if start > 0 {
		if n := bytes.IndexByte(data, '\n'); n >= 0 {
			data = data[n+1:]
		} else {
			data = nil
		}
	}
	headers := managerLogHeader.FindAllIndex(data, -1)
	var out bytes.Buffer
	jobs := make(map[string]bool)
	for j, header := range headers {
		end := len(data)
		if j+1 < len(headers) {
			end = headers[j+1][0]
		}
		record := data[header[0]:end]
		if len(record) == 0 || record[len(record)-1] != '\n' {
			continue
		}
		message := data[header[1]:end]
		attributed, allowed := c.logRecordOwners(message)
		if bytes.HasPrefix(message, []byte("管理器已启动: ")) {
			clear(jobs)
		}
		if prefix := managerJobPrefix.Find(message); prefix != nil {
			id := string(prefix)
			if managerJobStart.Match(message[len(prefix):]) {
				jobs[id] = allowed
			}
			if keep, known := jobs[id]; known {
				allowed = keep && allowed
			} else {
				allowed = attributed && allowed
			}
		}
		if allowed {
			out.Write(record)
		}
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0755); err != nil {
		return err
	}
	return os.WriteFile(dst, out.Bytes(), 0600)
}
