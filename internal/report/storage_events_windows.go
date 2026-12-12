// Copyright 2026 Ji Mao Cai
// SPDX-License-Identifier: AGPL-3.0-or-later

package report

import (
	"context"
	_ "embed"
)

//go:embed storage_events.ps1
var storageScript string

func (h *winHost) StorageEvents(ctx context.Context, path string) (storageSnapshot, error) {
	var raw []storageSnapshot
	err := h.part(ctx, path, "storageEvents", &raw)
	return first(raw, err, "宿主存储事件")
}
