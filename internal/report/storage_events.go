// Copyright 2026 Ji Mao Cai
// SPDX-License-Identifier: AGPL-3.0-or-later

package report

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"modavd/internal/root"
)

const sectionDiskEvents = "实例根所在磁盘与存储事件（最近 72 小时）"

type storageEvent struct {
	Time, Provider, Relation string
	ID                       int
}

type storageLog struct {
	Channel, Status string
	Events          []storageEvent
}

type storageSnapshot struct {
	Number *int
	Bus    string
	Logs   []storageLog
}

type storageReporter interface {
	StorageEvents(context.Context, string) (storageSnapshot, error)
}

func (c *collector) diskEvents() error {
	h, ok := c.h.(storageReporter)
	if !ok {
		return nil
	}
	c.section(sectionDiskEvents)
	path := filepath.Join(c.root, root.AvdDir)
	if _, err := os.Lstat(path); os.IsNotExist(err) {
		c.L("实例目录尚未创建，以下按 ModAVD 根目录查询。")
		path = c.root
	}
	data, err := h.StorageEvents(c.ctx, path)
	if err != nil {
		return fmt.Errorf("无法读取宿主存储信息")
	}
	if data.Number == nil {
		c.L("无法确定实例根所在的本地物理磁盘，事件归属未知。")
	} else {
		c.L(fmt.Sprintf("按采集时的磁盘映射，实例根位于磁盘 %d（%s）。", *data.Number, data.Bus))
		if strings.EqualFold(data.Bus, "USB") {
			c.L("实例位于 USB 磁盘，若复位或重试时间与卡顿重合，请检查连接、供电和硬盘盒。")
		}
	}
	var timeline []string
	for _, log := range data.Logs {
		c.L(log.Channel)
		switch log.Status {
		case "limited":
			c.L("  达到查询上限，仅统计最新 1000 条候选事件。")
		case "unavailable":
			c.L("  日志关闭、访问失败或读取不完整。")
		}
		groups := map[string][]string{}
		for _, event := range log.Events {
			label := "归属未知"
			if event.Relation == "root" {
				label = "实例根所在盘"
			}
			key := fmt.Sprintf("%s %d（%s）", event.Provider, event.ID, label)
			groups[key] = append(groups[key], event.Time)
			timeline = append(timeline, fmt.Sprintf("%s\t%s\t%d\t%s", event.Time, event.Provider, event.ID, event.Relation))
		}
		if len(groups) == 0 && log.Status == "ok" {
			c.L("  没有匹配实例盘或归属未知的事件。")
		}
		var keys []string
		for key := range groups {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for _, key := range keys {
			times := groups[key] // Get-WinEvent returns newest first.
			c.L(fmt.Sprintf("  %s：%d 次，最近 %s", key, len(times), strings.Join(times[:min(len(times), 3)], "、")))
		}
	}
	if len(timeline) != 0 {
		sort.Strings(timeline)
		c.L("逐条 UTC 时间见 storage-events.tsv。仅含控制器标识的复位事件列为归属未知。")
		return writeLinesBOM(filepath.Join(c.stage, "storage-events.tsv"), append([]string{"time_utc\tprovider\tevent_id\trelation"}, timeline...))
	}
	return nil
}
