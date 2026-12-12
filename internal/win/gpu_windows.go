// Copyright 2026 Ji Mao Cai
// SPDX-License-Identifier: AGPL-3.0-or-later

package win

import (
	"math"
	"strings"
	"syscall"
	"unsafe"
)

type GPUQuery struct{ query, engines, dedicated uintptr }

var pdhArray = modpdh.NewProc("PdhGetFormattedCounterArrayW")

func (q *GPUQuery) Close() {
	if q.query != 0 {
		procPdhCloseQuery.Call(q.query)
		*q = GPUQuery{}
	}
}

func (q *GPUQuery) open() bool {
	if rc, _, _ := procPdhOpenQueryW.Call(0, 0, uintptr(unsafe.Pointer(&q.query))); rc != 0 {
		return false
	}
	for path, h := range map[string]*uintptr{
		`\GPU Engine(*)\Utilization Percentage`:  &q.engines,
		`\GPU Adapter Memory(*)\Dedicated Usage`: &q.dedicated,
	} {
		p, _ := syscall.UTF16PtrFromString(path)
		procPdhAddEnglishCounterW.Call(q.query, uintptr(unsafe.Pointer(p)), 0, uintptr(unsafe.Pointer(h)))
	}
	return true
}

// Read returns dedicated memory summed across adapters and the busiest physical engine of each type.
// Windows reports engine utilization per process; add those shares before comparing engines.
func (q *GPUQuery) Read() (*uint64, map[string]float64) {
	if q.query == 0 && !q.open() {
		return nil, nil
	}
	if rc, _, _ := procPdhCollectQueryData.Call(q.query); rc != 0 {
		q.Close()
		return nil, nil
	}
	var memory uint64
	haveMemory := walkGPUCounter(q.dedicated, func(name string, v float64) { memory += uint64(v) })
	engines := map[string]float64{}
	walkGPUCounter(q.engines, func(name string, v float64) {
		_, key, ok := strings.Cut(strings.ToLower(name), "_luid_")
		if ok {
			engines[key] += v
		}
	})
	busiest := map[string]float64{}
	for engine, v := range engines {
		_, kind, ok := strings.Cut(engine, "_engtype_")
		if !ok {
			continue
		}
		switch kind {
		case "3d", "copy", "videodecode", "videoencode", "videoprocessing", "compute":
		default:
			kind = "other"
		}
		busiest[kind] = min(100, max(busiest[kind], v))
	}
	if !haveMemory {
		return nil, busiest
	}
	return &memory, busiest
}

func walkGPUCounter(h uintptr, visit func(string, float64)) bool {
	if h == 0 {
		return false
	}
	var size, count uint32
	const format = 0x200 | 0x8000 // PDH_FMT_DOUBLE | PDH_FMT_NOCAP100
	rc, _, _ := pdhArray.Call(h, format, uintptr(unsafe.Pointer(&size)), uintptr(unsafe.Pointer(&count)), 0)
	if uint32(rc) != 0x800007d2 || size == 0 || size > 8<<20 {
		return false
	} // PDH_MORE_DATA
	buf := make([]uint64, (size+7)/8)
	start := unsafe.Pointer(&buf[0])
	rc, _, _ = pdhArray.Call(h, format, uintptr(unsafe.Pointer(&size)), uintptr(unsafe.Pointer(&count)), uintptr(start))
	type item struct {
		name   *uint16
		status uint32
		_      uint32
		value  float64
	}
	if rc != 0 || uint64(count)*uint64(unsafe.Sizeof(item{})) > uint64(size) || uint64(size) > uint64(len(buf))*8 {
		return false
	}
	seen := false
	for _, x := range unsafe.Slice((*item)(start), count) {
		addr := uintptr(unsafe.Pointer(x.name))
		offset := addr - uintptr(start)
		if offset >= uintptr(size) || offset%2 != 0 || x.status > 1 || x.value < 0 || math.IsNaN(x.value) || math.IsInf(x.value, 0) {
			continue
		}
		name := unsafe.Slice(x.name, (uintptr(size)-offset)/2)
		visit(syscall.UTF16ToString(name), x.value)
		seen = true
	}
	return seen
}
