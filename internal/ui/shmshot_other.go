//go:build !windows

package ui

import (
	"bytes"
	"context"
	"errors"
	"time"

	"modavd/internal/adb"
	"modavd/internal/errs"
)

const sharedMemoryScreenshots = false

// Non-Windows packages have no shared-memory library. This is their screenshot path.
func (s *server) capturePlatformFrame(i int, _ *shotEntry) ([]byte, string, error) {
	const timeout = 10 * time.Second
	ctx, cancel := context.WithTimeout(s.ctx, timeout)
	defer cancel()
	res := s.mgr.AdbRun(ctx, adb.RunOptions{Serial: s.mgr.Serial(i), Timeout: timeout, Raw: true},
		"exec-out", "screencap", "-p")
	if res.Code == 0 && bytes.HasPrefix(res.Stdout, []byte("\x89PNG\r\n\x1a\n")) {
		return res.Stdout, "", nil
	}
	if ctx.Err() != nil {
		if s.ctx.Err() != nil {
			return nil, "", errs.New(errs.Canceled, "管理器正在退出")
		}
		return nil, "", errs.Newf(errs.Timeout, "实例 %d 截图超时（%.0f 秒）", i, timeout.Seconds())
	}
	if res.Code != 0 {
		return nil, "", errs.Newf(errs.Internal, "实例 %d 截图失败: %s", i, clip(res.Out, 300))
	}
	return nil, "", errs.Newf(errs.Internal, "实例 %d 截图的数据不是 PNG（%d 字节）", i, len(res.Stdout))
}

// shmFrame: the screenshot library is Windows only; elsewhere thumbnails stay on adb.
func shmFrame(rootDir, serial string, _ uint32, _ func(sharedFrame) bool) (sharedFrame, error) {
	return sharedFrame{}, errors.New("shared-memory screenshots are not available on this platform")
}
