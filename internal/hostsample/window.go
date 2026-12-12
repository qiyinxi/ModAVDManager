// Copyright 2026 Ji Mao Cai
// SPDX-License-Identifier: AGPL-3.0-or-later

package hostsample

import (
	"fmt"
	"time"
)

const (
	Current       = "host-samples-current.json"
	Interrupted   = "host-samples-interrupted.json"
	IncidentCount = 3
	MaxBytes      = 1 << 20
	WindowSize    = 60 // five minutes at one sample per five seconds
)

func IncidentName(slot int) string { return fmt.Sprintf("host-samples-incident-%d.json", slot) }

type Event struct {
	At         time.Time `json:"at"`
	Reason     string    `json:"reason"`
	Instance   int       `json:"instance"`
	QemuPID    uint32    `json:"qemu_pid"`
	IntervalMS int64     `json:"interval_ms,omitempty"`
}

type Reading struct {
	At      time.Time `json:"at"`
	Metrics Metrics   `json:"metrics"`
}

type Window struct {
	SavedAt        time.Time `json:"saved_at"`
	Reason         string    `json:"reason"`
	Events         []Event   `json:"events,omitempty"`
	AdditionalGaps uint64    `json:"additional_sampling_gaps,omitempty"`
	MissingSamples bool      `json:"no_contemporaneous_samples,omitempty"`
	Samples        []Reading `json:"samples"`
}
