package emu

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"modavd/internal/avd"
	"modavd/internal/host"
	"modavd/internal/instsettings"
	"modavd/internal/logx"
)

// The prefetch reads with every share flag: while it holds the file open, another handle can still open it for
// writing (as qemu does), write to it, and rename it and delete it (a delete or a rename is refused by a handle that
// does not share DELETE). The prefetch is stopped inside the read through the file the test holds.
func TestPrefetchOpenSharesEverything(t *testing.T) {
	p := prefetchTestFile(t, 3<<20)
	f, err := openForPrefetch(p)
	if err != nil {
		t.Fatal(err)
	}
	// another opener asking for read and write without any share flag of its own would need the prefetch to share write
	name, _ := syscall.UTF16PtrFromString(p)
	h, err := syscall.CreateFile(name, syscall.GENERIC_READ|syscall.GENERIC_WRITE,
		syscall.FILE_SHARE_READ|syscall.FILE_SHARE_WRITE, nil, syscall.OPEN_EXISTING, syscall.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		f.Close()
		t.Fatalf("a read and write open while the prefetch has it open: %v", err)
	}
	syscall.CloseHandle(h)
	// a plain write through the os package, and a rename while it is open
	w, err := os.OpenFile(p, os.O_WRONLY, 0)
	if err != nil {
		f.Close()
		t.Fatalf("write open: %v", err)
	}
	if _, err := w.WriteAt([]byte("x"), 0); err != nil {
		t.Errorf("write: %v", err)
	}
	w.Close()
	moved := p + ".moved"
	if err := os.Rename(p, moved); err != nil {
		t.Errorf("rename while open: %v", err)
		moved = p
	}
	if err := os.Remove(moved); err != nil {
		t.Errorf("delete while open: %v", err)
	}
	f.Close()
}

// Reading with a file that another handle holds open for writing.
func TestPrefetchFileWhileHeldForWrite(t *testing.T) {
	p := prefetchTestFile(t, 3<<20)
	w, err := os.OpenFile(p, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	n, err := prefetchFile(context.Background(), p, 2<<20)
	if err != nil || n != 2<<20 {
		t.Fatalf("read while open for writing: %d %v", n, err)
	}
}

// prefetchLogs keeps every line of every level (logx.Collector keeps warnings and errors only).
type prefetchLogs struct {
	mu   sync.Mutex
	msgs []string
}

func (c *prefetchLogs) sink() logx.Sink {
	return func(_ logx.Level, msg string) {
		c.mu.Lock()
		c.msgs = append(c.msgs, msg)
		c.mu.Unlock()
	}
}

func (c *prefetchLogs) all() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string{}, c.msgs...)
}

func prefetchManager(t *testing.T, availMB uint64, err error) (*Manager, *prefetchLogs, *avd.Instance) {
	t.Helper()
	saved := systemMemory
	systemMemory = func() (host.SystemMemory, error) {
		return host.SystemMemory{TotalPhys: 32 << 30, AvailPhys: availMB << 20}, err
	}
	t.Cleanup(func() { systemMemory = saved })
	logs := &prefetchLogs{}
	dir := t.TempDir()
	return &Manager{Log: logx.New(logs.sink())}, logs, &avd.Instance{Index: 4, Name: "mas_4", Dir: dir}
}

func waitLog(t *testing.T, logs *prefetchLogs, sub string) string {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		for _, m := range logs.all() {
			if strings.Contains(m, sub) {
				return m
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("no log line with %q in %q", sub, logs.all())
	return ""
}

func TestStartDataPrefetchReadsAndLogs(t *testing.T) {
	m, logs, inst := prefetchManager(t, 8192, nil)
	if err := os.WriteFile(filepath.Join(inst.Dir, userdataOverlay), make([]byte, 3<<20), 0o644); err != nil {
		t.Fatal(err)
	}
	cancel := m.startDataPrefetch(context.Background(), inst, instsettings.Defaults())
	defer cancel()
	line := waitLog(t, logs, "数据盘预读: 读了")
	if !strings.Contains(line, "读了 3 MB") {
		t.Errorf("log line: %q", line)
	}
	cancel()
	cancel() // more than once
}

func TestStartDataPrefetchSkips(t *testing.T) {
	// the switch off: not read, one line naming where it came from
	m, logs, inst := prefetchManager(t, 8192, nil)
	if err := os.WriteFile(filepath.Join(inst.Dir, userdataOverlay), make([]byte, 1<<20), 0o644); err != nil {
		t.Fatal(err)
	}
	s := instsettings.Defaults()
	s.DataPrefetch = false
	m.startDataPrefetch(context.Background(), inst, s)()
	waitLog(t, logs, "数据盘预读: 已按")
	time.Sleep(50 * time.Millisecond)
	if msgs := logs.all(); len(msgs) != 1 {
		t.Errorf("switch off: %q", msgs)
	}

	// low memory: skipped with its reason
	m, logs, inst = prefetchManager(t, 3000, nil)
	os.WriteFile(filepath.Join(inst.Dir, userdataOverlay), make([]byte, 1<<20), 0o644)
	m.startDataPrefetch(context.Background(), inst, instsettings.Defaults())()
	if l := waitLog(t, logs, "数据盘预读: 跳过"); !strings.Contains(l, "3000 MB") {
		t.Errorf("low memory: %q", l)
	}

	// memory unreadable: skipped
	m, logs, inst = prefetchManager(t, 8192, errors.New("boom"))
	os.WriteFile(filepath.Join(inst.Dir, userdataOverlay), make([]byte, 1<<20), 0o644)
	m.startDataPrefetch(context.Background(), inst, instsettings.Defaults())()
	waitLog(t, logs, "读不到电脑的可用内存")

	// no data disk file: silent
	m, logs, inst = prefetchManager(t, 8192, nil)
	m.startDataPrefetch(context.Background(), inst, instsettings.Defaults())()
	time.Sleep(50 * time.Millisecond)
	if msgs := logs.all(); len(msgs) != 0 {
		t.Errorf("no file: %q", msgs)
	}
}

// The context of the start ends it: the file is closed, so it can be deleted at once.
func TestStartDataPrefetchEndsWithContext(t *testing.T) {
	m, logs, inst := prefetchManager(t, 8192, nil)
	file := filepath.Join(inst.Dir, userdataOverlay)
	if err := os.WriteFile(file, make([]byte, 8<<20), 0o644); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	m.startDataPrefetch(ctx, inst, instsettings.Defaults())
	waitLog(t, logs, "数据盘预读: 开机结束或被取消")
	if err := os.Remove(file); err != nil {
		t.Errorf("file still held: %v", err)
	}
}
