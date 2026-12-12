//go:build !windows

package theme

// readSystemDark: only Windows has an emulator title bar of ours to colour; elsewhere System is light.
func readSystemDark() bool { return false }
