// Copyright 2026 Ji Mao Cai
// SPDX-License-Identifier: AGPL-3.0-or-later

package hostsample

import (
	"sync/atomic"
	"testing"
	"time"

	"modavd/internal/win"
)

func TestActivitySharesAndPIDReuse(t *testing.T) {
	s := Sampler{}
	base := win.CPUTimes{Kernel: 1000, User: 1000, Idle: 100, DPC: 3, Interrupt: 1}
	ps := []win.ProcessCounters{{PID: 4, Created: 10, CPUTime: 66, Name: `X:\private\test.exe`, Commit: 999}, {PID: 7, Created: 2, CPUTime: 6, Name: "gone"}}
	if cpu, _ := s.activity(base, ps, true); cpu != nil {
		t.Fatal("first observation reported a rate")
	}
	ps[0].CPUTime += 17
	ps[1].Created = 5
	ps[1].Name = "replacement"
	ps[1].CPUTime = 56
	ps = append(ps, win.ProcessCounters{PID: 9, Created: 7, CPUTime: 4, Name: "new"})
	current := win.CPUTimes{Kernel: 1070, User: 1030, Idle: 104, DPC: 9, Interrupt: 8}
	cpu, top := s.activity(current, ps, true)
	if cpu == nil || *cpu != (CPU{User: 30, Kernel: 53, DPC: 6, IRQ: 7}) {
		t.Fatalf("cpu = %+v", cpu)
	}
	if len(top) != 3 || top[0] != (Process{Name: "replacement", Percent: 56}) ||
		top[1] != (Process{Name: "test.exe", Percent: 17, Commit: 999}) || top[2] != (Process{Name: "new", Percent: 4}) {
		t.Fatalf("top = %+v", top)
	}
}

func TestBlockedGPUTimeoutAndCleanup(t *testing.T) {
	release, closed := make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	worker := startGPU(func() GPU {
		calls.Add(1)
		<-release
		return GPU{Status: "ok"}
	}, func() { close(closed) })
	for range 10 {
		if got := worker.sample(time.Millisecond); got.Status != "timeout" {
			t.Fatalf("got %+v", got)
		}
	}
	close(worker.requests)
	close(release)
	select {
	case <-closed:
	case <-time.After(time.Second):
		t.Fatal("worker did not close after provider returned")
	}
	if calls.Load() != 1 {
		t.Fatalf("started %d reads while blocked", calls.Load())
	}
}

func TestHostActivityContinuesWhileGPUIsBlocked(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	s := Sampler{gpu: startGPU(func() GPU {
		<-release
		return GPU{}
	}, func() {})}
	defer s.Close()

	first := s.Sample()
	second := s.Sample()
	if first.GPU.Status != "timeout" || second.GPU.Status != "timeout" ||
		second.CPU == nil || second.Memory == nil {
		t.Fatalf("GPU %s then %s, CPU %+v, memory %+v", first.GPU.Status, second.GPU.Status, second.CPU, second.Memory)
	}
}
