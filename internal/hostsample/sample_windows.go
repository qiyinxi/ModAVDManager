// Copyright 2026 Ji Mao Cai
// SPDX-License-Identifier: AGPL-3.0-or-later

package hostsample

import (
	"math"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"modavd/internal/win"
)

type Sampler struct {
	previous  win.CPUTimes
	processes map[uint32]win.ProcessCounters
	gpu       gpuWorker
}

// A timed-out provider keeps its one worker and query handle. Close requests
// cleanup without waiting for the driver; a late result is discarded.
type gpuWorker struct {
	requests chan chan GPU
	pending  chan GPU
}

func startGPU(read func() GPU, closeQuery func()) gpuWorker {
	requests := make(chan chan GPU)
	go func() {
		defer closeQuery()
		for result := range requests {
			result <- read()
		}
	}()
	return gpuWorker{requests: requests}
}

func (w *gpuWorker) sample(timeout time.Duration) GPU {
	if w.pending != nil {
		select {
		case <-w.pending:
			w.pending = nil
		default:
			return GPU{Status: "timeout"}
		}
	}
	w.pending = make(chan GPU, 1)
	w.requests <- w.pending
	select {
	case value := <-w.pending:
		w.pending = nil
		return value
	case <-time.After(timeout):
		return GPU{Status: "timeout"}
	}
}

func NewSampler() *Sampler {
	q := new(win.GPUQuery)
	return &Sampler{gpu: startGPU(func() GPU {
		dedicated, engines := q.Read()
		status := "ok"
		if dedicated == nil || len(engines) == 0 {
			status = "partial"
		}
		if dedicated == nil && len(engines) == 0 {
			status = "unavailable"
		}
		return GPU{Status: status, Dedicated: dedicated, Busiest: engines}
	}, q.Close)}
}

// Sample and Close are called serially by the sampling loop.
func (s *Sampler) Close() { close(s.gpu.requests) }

func (s *Sampler) Sample() Metrics {
	var m Metrics
	current, _ := win.ProcessorTimes()
	ps, err := win.SystemProcesses()
	m.CPU, m.TopCPU = s.activity(current, ps, err == nil)
	if _, avail, limit, used, err := win.SystemMemory(); err == nil {
		m.Memory = &Memory{Available: avail, Committed: used, Limit: limit}
	}
	m.Desktop.Status, m.Desktop.Milliseconds = win.DesktopResponse()
	m.GPU = s.gpu.sample(500 * time.Millisecond)
	return m
}

func percent(part, total uint64) float64 {
	return math.Round(min(1, float64(part)/float64(total))*10000) / 100
}

func (s *Sampler) activity(cur win.CPUTimes, ps []win.ProcessCounters, haveProcs bool) (*CPU, []Process) {
	old, prior := s.previous, s.processes
	s.previous = cur
	s.processes = nil
	if haveProcs {
		s.processes = make(map[uint32]win.ProcessCounters, len(ps))
		for _, p := range ps {
			s.processes[p.PID] = p
		}
	}
	if old.Kernel == 0 || cur.Kernel < old.Kernel || cur.User < old.User || cur.Idle < old.Idle || cur.DPC < old.DPC || cur.Interrupt < old.Interrupt {
		return nil, nil
	}
	kernel, user := cur.Kernel-old.Kernel, cur.User-old.User
	total := kernel + user
	if total == 0 {
		return nil, nil
	}
	dpc, irq := cur.DPC-old.DPC, cur.Interrupt-old.Interrupt
	excluded := cur.Idle - old.Idle + dpc + irq
	cpu := &CPU{User: percent(user, total), Kernel: percent(kernel-min(kernel, excluded), total), DPC: percent(dpc, total), IRQ: percent(irq, total)}
	if prior == nil || !haveProcs {
		return cpu, nil
	}
	top := make([]Process, 0, 5)
	for _, p := range ps {
		var before uint64
		if prev, ok := prior[p.PID]; ok && prev.Created == p.Created {
			before = prev.CPUTime
		}
		if p.PID == 0 || p.Name == "" || p.CPUTime <= before {
			continue
		}
		name := filepath.Base(p.Name)
		if name == "." || strings.ContainsAny(name, "/\\:") {
			continue
		}
		top = append(top, Process{Name: name, Percent: percent(p.CPUTime-before, total), Commit: p.Commit})
	}
	sort.Slice(top, func(i, j int) bool {
		if top[i].Percent != top[j].Percent {
			return top[i].Percent > top[j].Percent
		}
		return top[i].Name < top[j].Name
	})
	return cpu, top[:min(len(top), 5)]
}
