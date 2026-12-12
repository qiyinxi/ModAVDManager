//go:build !windows && (!darwin || !arm64)

package ui

import (
	"modavd/internal/errs"
	"modavd/internal/logx"
	"os"
	"path/filepath"
	"time"
)

type Window struct {
	Edge    bool
	Wails   bool
	PID     uint32
	Started time.Time
	Done    <-chan struct{}
}

func LaunchWindow(string, string) (*Window, error) {
	return nil, errs.New(errs.Unsupported, "当前平台暂不支持窗口操作")
}
func LaunchWindowLogged(root, url string, _ *logx.Logger) (*Window, error) {
	return LaunchWindow(root, url)
}
func AppDataDir() string {
	base, _ := os.UserCacheDir()
	if base == "" {
		base = os.TempDir()
	}
	return filepath.Join(base, "ModAVD")
}
func removeOldEdgeProfiles(string, string, *logx.Logger) {}
func FindEdge() string                                   { return "" }
func shellOpen(string) error {
	return errs.New(errs.Unsupported, "当前平台暂不支持打开目录或浏览器")
}
