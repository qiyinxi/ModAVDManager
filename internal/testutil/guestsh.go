// Copyright 2026 Ji Mao Cai
// SPDX-License-Identifier: AGPL-3.0-or-later

package testutil

import (
	"runtime"
	"testing"
)

// SkipGuestShellOnWindows skips a test that runs a guest (Android) shell script in a POSIX sh on this computer.
// The scripts only ever run in the guest, and Linux and macOS CI cover them; Git's sh on Windows starts child
// processes so slowly that these tests took minutes there.
func SkipGuestShellOnWindows(t testing.TB) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("guest shell scripts are tested on Linux and macOS; Git's sh on Windows is too slow")
	}
}
