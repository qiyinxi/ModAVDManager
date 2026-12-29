//go:build !linux || !amd64

package host

// KVMGuestIBT: there is no KVM here.
func KVMGuestIBT() (bool, error) { return false, nil }
