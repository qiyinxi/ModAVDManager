// Copyright 2026 jinghero

package usage

import (
	"io/fs"
	"os"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"

	"modavd/internal/host"
)

type fileID struct {
	volume uint64
	id     [16]byte
}

func isLink(info fs.FileInfo) bool {
	return info.Sys().(*syscall.Win32FileAttributeData).FileAttributes&syscall.FILE_ATTRIBUTE_REPARSE_POINT != 0
}

func available(dir string) (uint64, error) { return host.DiskFree(dir) }

// Read attributes only, sharing delete as well as reads and writes. In
// particular, never hold an instance's data disk open for reading.
func allocation(anchor *os.File, path string, _ fs.FileInfo) (uint64, fileID, error) {
	var id fileID
	p, err := windows.NewNTUnicodeString(path)
	if err != nil {
		return 0, id, err
	}
	const share = windows.FILE_SHARE_READ | windows.FILE_SHARE_WRITE | windows.FILE_SHARE_DELETE
	// A directory may have turned into a junction since the walk. Reject
	// reparse points anywhere in the relative name, including its parents.
	oa := windows.OBJECT_ATTRIBUTES{RootDirectory: windows.Handle(anchor.Fd()), ObjectName: p, Attributes: windows.OBJ_DONT_REPARSE}
	oa.Length = uint32(unsafe.Sizeof(oa))
	var h windows.Handle
	var status windows.IO_STATUS_BLOCK
	err = windows.NtCreateFile(&h, windows.FILE_READ_ATTRIBUTES, &oa, &status, nil, 0, share, windows.FILE_OPEN, windows.FILE_NON_DIRECTORY_FILE, 0, 0)
	if err != nil {
		return 0, id, err
	}
	defer windows.CloseHandle(h)
	var attr windows.ByHandleFileInformation
	if err = windows.GetFileInformationByHandle(h, &attr); err != nil {
		return 0, id, err
	}
	if attr.FileAttributes&(windows.FILE_ATTRIBUTE_REPARSE_POINT|windows.FILE_ATTRIBUTE_DIRECTORY) != 0 {
		return 0, id, fs.ErrInvalid
	}
	if attr.NumberOfLinks > 1 {
		if err = windows.GetFileInformationByHandleEx(h, windows.FileIdInfo, (*byte)(unsafe.Pointer(&id)), uint32(unsafe.Sizeof(id))); err != nil {
			return 0, id, err
		}
	}
	// FILE_STANDARD_INFO starts with AllocationSize. Sparse and compressed
	// files report their occupied ranges in FILE_COMPRESSION_INFO instead.
	class := uint32(windows.FileStandardInfo)
	if attr.FileAttributes&(windows.FILE_ATTRIBUTE_COMPRESSED|windows.FILE_ATTRIBUTE_SPARSE_FILE) != 0 {
		class = windows.FileCompressionInfo
	}
	var data [3]uint64
	err = windows.GetFileInformationByHandleEx(h, class, (*byte)(unsafe.Pointer(&data)), uint32(unsafe.Sizeof(data)))
	return data[0], id, err
}
