// Copyright 2026 jinghero. SPDX-License-Identifier: AGPL-3.0-or-later
//go:build !windows

package gamesource

import (
	"os"
	"syscall"
)

func keymapIsLink(info os.FileInfo) bool { return info.Mode()&os.ModeSymlink != 0 }

func keymapPlainFile(_ *os.File, info os.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return info.Mode().IsRegular() && ok && stat.Nlink == 1
}
