// Copyright 2026 jinghero

package cli

import (
	"fmt"
	"io"

	"modavd/internal/usage"
)

func runUsage(c *cmdCtx) (any, error) {
	r, err := c.deps.resolveRoot(c.inv.root)
	if err != nil {
		return nil, err
	}
	return usage.Scan(c.ctx, r)
}

func usageSize(n uint64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.1f GB", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.0f MB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.0f KB", float64(n)/(1<<10))
	default:
		return fmt.Sprintf("%d B", n)
	}
}

func formatUsage(w io.Writer, r *usage.Result) {
	fmt.Fprintf(w, "根目录总占用 %s\n", usageSize(r.TotalBytes))
	fmt.Fprintf(w, "全部实例 %s\n", usageSize(r.InstancesBytes))
	for _, inst := range r.Instances {
		fmt.Fprintf(w, "  实例 %d  %s（数据盘 %s，系统和 vendor 覆盖层 %s，其他 %s）\n",
			inst.Index, usageSize(inst.TotalBytes), usageSize(inst.DataBytes), usageSize(inst.OverlayBytes), usageSize(inst.OtherBytes))
	}
	fmt.Fprintf(w, "程序和组件 %s\n", usageSize(r.ComponentsBytes))
	fmt.Fprintf(w, "下载、更新和缓存 %s\n", usageSize(r.CacheBytes))
	fmt.Fprintf(w, "日志和问题包 %s\n", usageSize(r.LogsBytes))
	fmt.Fprintf(w, "其他 %s\n", usageSize(r.OtherBytes))
	free := "—"
	if r.FreeBytes != nil {
		free = usageSize(*r.FreeBytes)
	}
	fmt.Fprintf(w, "磁盘剩余空间 %s\n", free)
	if r.Unreadable > 0 {
		fmt.Fprintf(w, "有 %d 项无法读取，合计仅含可读取的部分。\n", r.Unreadable)
	}
	if r.SkippedLinks > 0 {
		fmt.Fprintf(w, "已跳过 %d 个链接或重解析点。\n", r.SkippedLinks)
	}
}
