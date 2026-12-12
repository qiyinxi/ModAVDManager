package emu

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"modavd/internal/avd"
	"modavd/internal/instsettings"
)

// The data prefetch (host.data_prefetch, ModAVD/ModAVD#525). With the host's file cache cold, what a boot reads from the
// instance's data disk (userdata-qemu.img.qcow2) are small random reads, mostly in the first 2 GB of the file, each of
// them one disk latency (the basis is the read set of an xperf trace of a cold boot). So that qemu finds them in the
// cache, a goroutine reads the first dataPrefetchLimit bytes of the file front to back, in big blocks, while qemu starts
// and discards what it read: only the cache is wanted. The start does not wait for it, and nothing it meets fails the
// start: it is a line in the log. The gain with a cold cache has not been measured (only that a warm one is not slowed).
//
// Ending it is asking it to stop: cancelling keeps the next block from being read, but a read already issued is a
// synchronous one and is not interrupted, so a start that has returned does not mean the goroutine has exited.
const (
	// dataPrefetchLimit is how much of the file's start is read.
	dataPrefetchLimit int64 = 2 << 30
	// dataPrefetchBlock is the size of one read.
	dataPrefetchBlock = 1 << 20
	// dataPrefetchMinAvail is the least available physical memory that allows it: reading fills the file cache with up to
	// dataPrefetchLimit, which takes the memory the instance and the games need or pushes out other files' cache. Below
	// it the prefetch is skipped.
	dataPrefetchMinAvail uint64 = 4 << 30
)

// dataPrefetchFile is the file of inst the prefetch reads; the instance's own folder, as the disk code names it.
func dataPrefetchFile(inst *avd.Instance) string { return filepath.Join(inst.Dir, userdataOverlay) }

// prefetchFile reads the first min(size, limit) bytes of path front to back and throws them away. It returns how many it
// read; an error (a missing file is fs.ErrNotExist) or ctx's cancellation ends it early, with the count so far. The file
// is open for as short a time as it reads, and shared with everyone (openForPrefetch).
func prefetchFile(ctx context.Context, path string, limit int64) (int64, error) {
	f, err := openForPrefetch(path)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return 0, err
	}
	want := min(info.Size(), limit)
	buf := make([]byte, dataPrefetchBlock)
	var done int64
	for done < want {
		if err := ctx.Err(); err != nil {
			return done, err
		}
		n, err := f.Read(buf[:min(int64(len(buf)), want-done)])
		done += int64(n)
		if err != nil {
			if errors.Is(err, io.EOF) {
				break // the file is shorter than it was
			}
			return done, err
		}
	}
	return done, nil
}

// startDataPrefetch starts the prefetch of inst's data disk in the background, before the emulator is launched, and
// returns the function that ends it (always callable, more than once). It does nothing where the host does not have it
// (not Windows), when the switch is off, when the file is not there or when the available memory is low.
func (m *Manager) startDataPrefetch(ctx context.Context, inst *avd.Instance, settings instsettings.Settings) context.CancelFunc {
	none := func() {}
	if !dataPrefetchSupported {
		return none
	}
	i := inst.Index
	if !settings.DataPrefetch {
		m.Log.Infof("实例 %d 数据盘预读: 已按 %s 关闭", i, settings.Origin(instsettings.KeyDataPrefetch))
		return none
	}
	path := dataPrefetchFile(inst)
	if _, err := os.Stat(path); err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			m.Log.Infof("实例 %d 数据盘预读: 跳过，读不到数据盘文件的信息: %v", i, err)
		}
		return none
	}
	// read here, not in the goroutine: the number is the one at the moment the boot is launched
	sys, err := systemMemory()
	if err != nil {
		m.Log.Infof("实例 %d 数据盘预读: 跳过，读不到电脑的可用内存: %v", i, err)
		return none
	}
	if sys.AvailPhys < dataPrefetchMinAvail {
		m.Log.Infof("实例 %d 数据盘预读: 跳过，电脑的可用物理内存只有 %d MB，不到 %d MB", i, sys.AvailPhys>>20, dataPrefetchMinAvail>>20)
		return none
	}
	pctx, cancel := context.WithCancel(ctx)
	go func() {
		// the background I/O priority is the thread's: it must stay on this one
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		end := beginBackgroundIO()
		defer end()
		t0 := time.Now()
		n, err := prefetchFile(pctx, path, dataPrefetchLimit)
		took := time.Since(t0).Seconds()
		switch {
		case err == nil:
			m.Log.Infof("实例 %d 数据盘预读: 读了 %d MB，用了 %.1f 秒", i, n>>20, took)
		case errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded):
			m.Log.Infof("实例 %d 数据盘预读: 开机结束或被取消，读了 %d MB（%.1f 秒）就停了", i, n>>20, took)
		case errors.Is(err, fs.ErrNotExist):
			// gone between the check and the open
		default:
			m.Log.Infof("实例 %d 数据盘预读: 出错，读了 %d MB（%.1f 秒）就停了: %v", i, n>>20, took, err)
		}
	}()
	return cancel
}
