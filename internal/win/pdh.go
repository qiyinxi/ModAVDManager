//go:build windows

package win

import (
	"fmt"
	"syscall"
	"unsafe"
)

var (
	modpdh                    = syscall.NewLazyDLL(systemDir() + `\pdh.dll`)
	procPdhOpenQueryW         = modpdh.NewProc("PdhOpenQueryW")
	procPdhAddEnglishCounterW = modpdh.NewProc("PdhAddEnglishCounterW")
	procPdhCollectQueryData   = modpdh.NewProc("PdhCollectQueryData")
	procPdhGetRawCounterValue = modpdh.NewProc("PdhGetRawCounterValue")
	procPdhCloseQuery         = modpdh.NewProc("PdhCloseQuery")
)

// The counters behind PagingQuery, by their English names (PdhAddEnglishCounterW: the same on every display language).
const (
	pagesInputCounter  = `\Memory\Pages Input/sec`
	pagesOutputCounter = `\Memory\Pages Output/sec`
)

// pdhRawCounter is PDH_RAW_COUNTER.
type pdhRawCounter struct {
	cStatus     uint32
	timeStamp   [2]uint32 // FILETIME
	firstValue  int64
	secondValue int64
	multiCount  uint32
}

// PagingQuery is an open PDH query on the two paging counters. For a "/sec" counter of this kind the raw value is
// the count since the computer started, so a Read gives counts and two Reads their difference. Not for concurrent use.
type PagingQuery struct {
	query, in, out uintptr
}

func pdhErr(what string, r uintptr) error {
	return fmt.Errorf("%s 失败（PDH 0x%08X）", what, uint32(r))
}

// OpenPaging opens the query. Close it.
func OpenPaging() (*PagingQuery, error) {
	for _, p := range []*syscall.LazyProc{procPdhOpenQueryW, procPdhAddEnglishCounterW, procPdhCollectQueryData,
		procPdhGetRawCounterValue, procPdhCloseQuery} {
		if err := p.Find(); err != nil {
			return nil, err
		}
	}
	q := &PagingQuery{}
	if r, _, _ := procPdhOpenQueryW.Call(0, 0, uintptr(unsafe.Pointer(&q.query))); r != 0 {
		return nil, pdhErr("PdhOpenQuery", r)
	}
	for _, c := range []struct {
		path string
		h    *uintptr
	}{{pagesInputCounter, &q.in}, {pagesOutputCounter, &q.out}} {
		path, err := syscall.UTF16PtrFromString(c.path)
		if err != nil {
			q.Close()
			return nil, err
		}
		if r, _, _ := procPdhAddEnglishCounterW.Call(q.query, uintptr(unsafe.Pointer(path)), 0,
			uintptr(unsafe.Pointer(c.h))); r != 0 {
			q.Close()
			return nil, pdhErr("PdhAddEnglishCounter "+c.path, r)
		}
	}
	return q, nil
}

// Read collects the counters now and returns the pages read in and written out since the computer started.
func (q *PagingQuery) Read() (in, out uint64, err error) {
	if q == nil || q.query == 0 {
		return 0, 0, fmt.Errorf("PDH 查询已关闭")
	}
	if r, _, _ := procPdhCollectQueryData.Call(q.query); r != 0 {
		return 0, 0, pdhErr("PdhCollectQueryData", r)
	}
	raw := func(h uintptr, path string) (uint64, error) {
		var v pdhRawCounter
		if r, _, _ := procPdhGetRawCounterValue.Call(h, 0, uintptr(unsafe.Pointer(&v))); r != 0 {
			return 0, pdhErr("PdhGetRawCounterValue "+path, r)
		}
		// PDH_CSTATUS_VALID_DATA 0, PDH_CSTATUS_NEW_DATA 1
		if v.cStatus > 1 || v.firstValue < 0 {
			return 0, fmt.Errorf("%s 读不到（状态 0x%08X）", path, v.cStatus)
		}
		return uint64(v.firstValue), nil
	}
	if in, err = raw(q.in, pagesInputCounter); err != nil {
		return 0, 0, err
	}
	if out, err = raw(q.out, pagesOutputCounter); err != nil {
		return 0, 0, err
	}
	return in, out, nil
}

// Close closes the query (and its counters).
func (q *PagingQuery) Close() {
	if q != nil && q.query != 0 {
		procPdhCloseQuery.Call(q.query)
		q.query = 0
	}
}
