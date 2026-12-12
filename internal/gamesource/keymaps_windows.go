// Copyright 2026 jinghero. SPDX-License-Identifier: AGPL-3.0-or-later
package gamesource

import (
	"os"
	"syscall"
)

func keymapIsLink(info os.FileInfo) bool {
	attrs, ok := info.Sys().(*syscall.Win32FileAttributeData)
	return !ok || attrs.FileAttributes&syscall.FILE_ATTRIBUTE_REPARSE_POINT != 0
}

func keymapPlainFile(f *os.File, info os.FileInfo) bool {
	var handle syscall.ByHandleFileInformation
	return info.Mode().IsRegular() && syscall.GetFileInformationByHandle(syscall.Handle(f.Fd()), &handle) == nil &&
		handle.FileAttributes&syscall.FILE_ATTRIBUTE_REPARSE_POINT == 0 && handle.NumberOfLinks == 1
}
