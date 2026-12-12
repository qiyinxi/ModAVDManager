package emu

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"slices"
	"time"

	"modavd/internal/root"
)

// One bar for a start (ModAVD/ModAVD#383): the Done/Total a start reports to its caller (the manager's job, an MCP
// client) is also what the boot screen on the emulator's window (overlay.go), the viewer's boot screen and status show,
// from the launch to the end of the setup, with no indeterminate stretch in between. A start publishes it under its round
// (bootProgressPath) while it holds the start lock; a start inside the execution bridge's task does not, the task does
// (bridgeboot.go, the same values mapped onto the task's bar).
//
// The boot wait is counted by how long this instance took to boot the last few times (bootHistoryPath): the bar goes
// evenly to bootEstimateShare of the wait's span while the estimate lasts, then on towards its end without reaching it.

const (
	// defaultBootEstimate: the boot wait's estimate for an instance with no boot on record (a launch to
	// sys.boot_completed of an instance set up before takes 20–35 s on the machines measured).
	defaultBootEstimate = 30 * time.Second
	// bootHistoryMax: how many of the last boots the estimate looks at.
	bootHistoryMax = 5
	// bootEstimateShare: how much of the boot wait's span the bar covers by the time the estimate is used up.
	bootEstimateShare = 0.85
	// bootOverrunScale: past the estimate, another this many estimates cover 63 % of what is left of the span.
	bootOverrunScale = 1.0
)

// bootWaitDone is where the bar is (per mille) elapsed into the boot wait of an instance expected to boot in expect:
// from bootProgressFrom evenly to bootEstimateShare of the span at expect, then closer and closer to bootProgressTo
// without reaching it.
func bootWaitDone(elapsed, expect time.Duration) int {
	if expect <= 0 {
		expect = defaultBootEstimate
	}
	f := max(elapsed.Seconds(), 0) / expect.Seconds()
	share := bootEstimateShare * f
	if f > 1 {
		share = bootEstimateShare + (1-bootEstimateShare)*(1-math.Exp(-(f-1)/bootOverrunScale))
	}
	done := bootProgressFrom + int(float64(bootProgressTo-bootProgressFrom)*share)
	return min(done, bootProgressTo-1)
}

// bootEstimateOf is the boot time expected from the last boots (seconds, oldest first): their median, or
// defaultBootEstimate when there are none.
func bootEstimateOf(seconds []float64) time.Duration {
	s := slices.DeleteFunc(slices.Clone(seconds), func(v float64) bool { return !(v > 0) || math.IsInf(v, 0) })
	if len(s) == 0 {
		return defaultBootEstimate
	}
	slices.Sort(s)
	mid := s[len(s)/2]
	if len(s)%2 == 0 {
		mid = (s[len(s)/2-1] + s[len(s)/2]) / 2
	}
	return time.Duration(mid * float64(time.Second))
}

// bootHistory is the content of bootHistoryPath: the boot times of the last launches (launch to sys.boot_completed, as
// StartResult.BootSeconds), oldest first.
type bootHistory struct {
	Seconds []float64 `json:"seconds"`
}

// bootHistoryPath is <root>\avd\.mas_<i>.boot-times.json.
func (m *Manager) bootHistoryPath(i int) string {
	return filepath.Join(m.Root.AvdHome(), "."+root.AvdName(i)+".boot-times.json")
}

func (m *Manager) readBootHistory(i int) bootHistory {
	var h bootHistory
	if b, err := os.ReadFile(m.bootHistoryPath(i)); err == nil {
		_ = json.Unmarshal(b, &h)
	}
	return h
}

// bootEstimate is how long instance i is expected to take from launch to sys.boot_completed.
func (m *Manager) bootEstimate(i int) time.Duration {
	return bootEstimateOf(m.readBootHistory(i).Seconds)
}

// recordBootSeconds adds the boot time of a launch of instance i (the caller holds the start lock); a failure only costs
// the estimate, so it is a debug line.
func (m *Manager) recordBootSeconds(i int, seconds float64) {
	if !(seconds > 0) || math.IsInf(seconds, 0) {
		return
	}
	h := m.readBootHistory(i)
	h.Seconds = append(h.Seconds, math.Round(seconds*10)/10)
	if n := len(h.Seconds); n > bootHistoryMax {
		h.Seconds = h.Seconds[n-bootHistoryMax:]
	}
	b, err := json.Marshal(h)
	if err == nil {
		err = writeFileReplace(m.bootHistoryPath(i), b, "boot-times")
	}
	if err != nil {
		m.Log.Debugf("实例 %d 记不下这次开机用时: %v", i, err)
	}
}

// bootProgressState is the content of bootProgressPath: the bar of the start of round Round.
type bootProgressState struct {
	Round string `json:"round"`
	Step  string `json:"step"`
	Done  int    `json:"done"`
}

// bootProgressPath is <root>\avd\.mas_<i>.boot-progress.json.
func (m *Manager) bootProgressPath(i int) string {
	return filepath.Join(m.Root.AvdHome(), "."+root.AvdName(i)+".boot-progress.json")
}

func (m *Manager) publishBootProgress(i int, round, step string, done int) {
	b, err := json.Marshal(bootProgressState{Round: round, Step: step, Done: done})
	if err == nil {
		err = writeFileReplace(m.bootProgressPath(i), b, round)
	}
	if err != nil {
		m.Log.Debugf("实例 %d 记不下开机进度: %v", i, err)
	}
}

// readBootProgress is the bar a start published; ok=false when there is none (or it cannot be read). Whether that start
// still runs is the reader's to check (the start lock, the round).
func (m *Manager) readBootProgress(i int) (bootProgressState, bool) {
	var s bootProgressState
	b, err := os.ReadFile(m.bootProgressPath(i))
	if err != nil || json.Unmarshal(b, &s) != nil || s.Round == "" || s.Done <= 0 {
		return bootProgressState{}, false
	}
	return s, true
}

func (m *Manager) clearBootProgress(i int) {
	if err := os.Remove(m.bootProgressPath(i)); err != nil && !os.IsNotExist(err) {
		m.Log.Debugf("实例 %d 删不掉开机进度: %v", i, err)
	}
}

// startBar is the bar of the start that holds instance i now, per mille (0: none): the execution bridge's task when one
// runs, else the start's own (only while some start holds the start lock: what a killed start left is not believed).
func (m *Manager) startBar(i int, startHeld bool) int {
	if task, ok := m.readBridgeBoot(i); ok {
		return task.Done
	}
	if p, ok := m.readBootProgress(i); ok && startHeld {
		return p.Done
	}
	return 0
}
