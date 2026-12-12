// Copyright 2026 Ji Mao Cai
// SPDX-License-Identifier: AGPL-3.0-or-later

package report

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"modavd/internal/hostsample"
	"modavd/internal/root"
)

func (c *collector) hostSamples(logDir string, files []fs.FileInfo) {
	names := map[string]bool{hostsample.Current: true, hostsample.Interrupted: true}
	for i := 0; i < hostsample.IncidentCount; i++ {
		names[hostsample.IncidentName(i)] = true
	}
	for _, f := range files {
		if !names[f.Name()] || !f.Mode().IsRegular() || f.Size() > hostsample.MaxBytes {
			continue
		}
		dest := filepath.Join(c.stage, root.LogsDir, f.Name())
		_, stat, err := c.copyBounded(filepath.Join(logDir, f.Name()), dest, hostsample.MaxBytes)
		if err != nil {
			c.L("  复制 " + f.Name() + " 失败：" + errText(err))
			continue
		}
		b, err := os.ReadFile(dest)
		var window hostsample.Window
		if err != nil || stat.Size() > hostsample.MaxBytes || json.Unmarshal(b, &window) != nil || !shareableWindow(window) {
			_ = c.discardStageFile(dest)
			continue
		}
		// Write only the known sample schema to the ZIP. An unexpected field from
		// an older or locally modified diagnostic file may contain private data.
		b, err = json.Marshal(window)
		if err != nil || os.WriteFile(dest, b, 0600) != nil {
			_ = c.discardStageFile(dest)
			continue
		}
		if window.MissingSamples {
			c.L(fmt.Sprintf("  %s：事件发生时没有可用的宿主采样", f.Name()))
		} else {
			start, end := window.Samples[0].At, window.Samples[len(window.Samples)-1].At
			c.L(fmt.Sprintf("  %s：%d 条宿主采样，%s 至 %s", f.Name(), len(window.Samples), start.Format(time.RFC3339), end.Format(time.RFC3339)))
		}
		if window.AdditionalGaps > 0 {
			c.L(fmt.Sprintf("    写盘失败期间另有 %d 次采样中断", window.AdditionalGaps))
		}
		for _, e := range window.Events {
			c.L(fmt.Sprintf("    %s  mas_%d  qemu PID %d  %s", e.At.Format(time.RFC3339), e.Instance, e.QemuPID, e.Reason))
		}
	}
}

func shareableWindow(w hostsample.Window) bool {
	if len(w.Samples) == 0 && (w.Reason != "incident" || !w.MissingSamples || len(w.Events) == 0) || len(w.Samples) > 0 && w.MissingSamples {
		return false
	}
	if len(w.Samples) > hostsample.WindowSize || len(w.Events) > 32 {
		return false
	}
	switch w.Reason {
	case "checkpoint", "watch-ended", "incident":
	default:
		return false
	}
	for _, e := range w.Events {
		switch e.Reason {
		case "emulator-hang", "qemu-exit", "sampling-gap":
		default:
			return false
		}
	}
	for _, r := range w.Samples {
		if len(r.Metrics.TopCPU) > 5 {
			return false
		}
		for _, p := range r.Metrics.TopCPU {
			if strings.ContainsAny(p.Name, "/\\:\r\n") || len(p.Name) > 1024 {
				return false
			}
		}
		for _, status := range []string{r.Metrics.GPU.Status, r.Metrics.Desktop.Status} {
			switch status {
			case "", "partial", "ok", "timeout", "no_response", "unavailable":
			default:
				return false
			}
		}
		for kind := range r.Metrics.GPU.Busiest {
			switch kind {
			case "3d", "copy", "videodecode", "videoencode", "videoprocessing", "compute", "other":
			default:
				return false
			}
		}
	}
	return true
}
