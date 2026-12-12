//go:build windows

package theme

import (
	"syscall"
	"unsafe"
)

// readSystemDark reads HKCU\Software\Microsoft\Windows\CurrentVersion\Themes\Personalize AppsUseLightTheme (a DWORD,
// 0 = dark), as the emulator does; a missing or unreadable value is light.
func readSystemDark() bool {
	path, _ := syscall.UTF16PtrFromString(`Software\Microsoft\Windows\CurrentVersion\Themes\Personalize`)
	var key syscall.Handle
	if syscall.RegOpenKeyEx(syscall.HKEY_CURRENT_USER, path, 0, syscall.KEY_QUERY_VALUE, &key) != nil {
		return false
	}
	defer syscall.RegCloseKey(key)
	name, _ := syscall.UTF16PtrFromString("AppsUseLightTheme")
	var typ, v uint32
	n := uint32(unsafe.Sizeof(v))
	if syscall.RegQueryValueEx(key, name, nil, &typ, (*byte)(unsafe.Pointer(&v)), &n) != nil || typ != syscall.REG_DWORD {
		return false
	}
	return v == 0
}
