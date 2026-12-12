//go:build windows

package win

import (
	"syscall"
	"time"
	"unsafe"
)

// QEMU publishes the height of its in-client title bar in physical pixels,
// plus one so a window with a native caption can advertise a zero inset.
var (
	bootContentTop, _    = syscall.UTF16PtrFromString("ModAVD.BootContentTop")
	bootCoverTarget, _   = syscall.UTF16PtrFromString("ModAVD.BootCoverTarget")
	bootCoverAccepted, _ = syscall.UTF16PtrFromString("ModAVD.BootCoverAccepted")
	procGetPropW         = moduser32.NewProc("GetPropW")
	procSetPropW         = moduser32.NewProc("SetPropW")
	procRemovePropW      = moduser32.NewProc("RemovePropW")
	bootCoverChanged     = func() uintptr {
		name, _ := syscall.UTF16PtrFromString("ModAVD.BootCoverChanged")
		id, _, _ := procRegisterWindowMsgW.Call(uintptr(unsafe.Pointer(name)))
		return id
	}()
)

func windowProperty(hwnd uintptr, key *uint16) uintptr {
	value, _, _ := procGetPropW.Call(hwnd, uintptr(unsafe.Pointer(key)))
	return value
}

type bootInput struct {
	requested   bool
	accepted    bool
	lastRequest time.Time
}

// Both processes write only their own HWND. If either process exits, Windows
// destroys its half of the binding along with its windows; so does the
// emulator window when it takes its child, the cover, along (c.hwnd is 0 then).
func (c *cover) requestBootInput(on bool) {
	if !on || c.hwnd == 0 {
		if c.input.requested && c.hwnd != 0 {
			procRemovePropW.Call(c.hwnd, uintptr(unsafe.Pointer(bootCoverTarget)))
			procPostMessageW.Call(c.owner, bootCoverChanged, c.hwnd, 0)
		}
		c.input = bootInput{}
		return
	}
	if bootCoverChanged == 0 {
		return
	}
	if !c.input.requested {
		ok, _, _ := procSetPropW.Call(c.hwnd, uintptr(unsafe.Pointer(bootCoverTarget)), c.owner)
		if ok == 0 {
			return
		}
		c.input.requested = true
	}
	c.input.accepted = windowProperty(c.owner, bootCoverAccepted) == c.hwnd
	if !c.input.accepted && time.Since(c.input.lastRequest) >= 250*time.Millisecond {
		c.input.lastRequest = time.Now()
		procPostMessageW.Call(c.owner, bootCoverChanged, c.hwnd, 0)
	}
}

// GuestInputBlocked reports whether QEMU has disabled guest controls itself.
func (o *Overlay) GuestInputBlocked(owner uintptr) bool {
	c := o.covers[owner]
	return c != nil && c.input.accepted
}
