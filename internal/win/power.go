//go:build windows

package win

import "unsafe"

var procGetSystemPowerStatus = modkernel32.NewProc("GetSystemPowerStatus")

// systemPowerStatus is SYSTEM_POWER_STATUS.
type systemPowerStatus struct {
	acLineStatus        uint8
	batteryFlag         uint8
	batteryLifePercent  uint8
	systemStatusFlag    uint8
	batteryLifeTime     uint32
	batteryFullLifeTime uint32
}

// PowerStatus is GetSystemPowerStatus as it comes: ACLineStatus, BatteryFlag, BatteryLifePercent, and whether
// battery saver is on (SystemStatusFlag 1).
func PowerStatus() (ac, batteryFlag, percent uint8, saver bool, err error) {
	var s systemPowerStatus
	if r, _, e := procGetSystemPowerStatus.Call(uintptr(unsafe.Pointer(&s))); r == 0 {
		return 0, 0, 0, false, e
	}
	return s.acLineStatus, s.batteryFlag, s.batteryLifePercent, s.systemStatusFlag == 1, nil
}
