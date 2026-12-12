//go:build windows

package host

import "testing"

func TestPowerStatusOf(t *testing.T) {
	for _, tc := range []struct {
		ac, flag, pct uint8
		saver         bool
		want          PowerStatus
	}{
		{1, 128, 255, false, PowerStatus{AC: PowerAC, Percent: -1}}, // a desktop
		{0, 1, 54, true, PowerStatus{AC: PowerBattery, HasBattery: true, Percent: 54, Saver: true}},
		{1, 8, 100, false, PowerStatus{AC: PowerAC, HasBattery: true, Percent: 100}},     // charging
		{255, 255, 255, false, PowerStatus{AC: PowerUnknown, Percent: -1}},               // unknown
		{0, 2, 255, false, PowerStatus{AC: PowerBattery, HasBattery: true, Percent: -1}}, // percent unknown
	} {
		if got := powerStatusOf(tc.ac, tc.flag, tc.pct, tc.saver); got != tc.want {
			t.Errorf("powerStatusOf(%d, %d, %d, %v) = %+v, want %+v", tc.ac, tc.flag, tc.pct, tc.saver, got, tc.want)
		}
	}
	if _, err := GetPowerStatus(); err != nil {
		t.Errorf("GetPowerStatus: %v", err)
	}
	if _, err := ProcessSnapshot(); err != nil {
		t.Errorf("ProcessSnapshot: %v", err)
	}
}
