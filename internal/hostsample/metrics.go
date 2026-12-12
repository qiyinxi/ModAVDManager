// Copyright 2026 Ji Mao Cai
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package hostsample records host activity around an emulator stall.
package hostsample

type Metrics struct {
	CPU     *CPU      `json:"cpu"`
	TopCPU  []Process `json:"top_cpu"`
	Memory  *Memory   `json:"memory"`
	GPU     GPU       `json:"gpu"`
	Desktop Desktop   `json:"desktop"`
}

type CPU struct {
	User   float64 `json:"user_pct"`
	Kernel float64 `json:"kernel_excluding_idle_dpc_irq_pct"`
	DPC    float64 `json:"dpc_pct"`
	IRQ    float64 `json:"interrupt_pct"`
}

type Process struct {
	Name    string  `json:"name"`
	Percent float64 `json:"host_cpu_pct"`
	Commit  uint64  `json:"private_commit_bytes"`
}

type Memory struct {
	Available uint64 `json:"available_physical_bytes"`
	Committed uint64 `json:"committed_bytes"`
	Limit     uint64 `json:"commit_limit_bytes"`
}

type GPU struct {
	Status    string             `json:"status"`
	Dedicated *uint64            `json:"dedicated_bytes,omitempty"`
	Busiest   map[string]float64 `json:"busiest_engine_pct_by_type,omitempty"`
}

type Desktop struct {
	Status       string `json:"status"`
	Milliseconds int64  `json:"elapsed_ms"`
}
