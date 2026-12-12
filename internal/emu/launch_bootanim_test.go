package emu

import "testing"

// TestSkipBootAnim: a window without the boot cover (macOS) keeps the boot animation, its only sign of progress.
func TestSkipBootAnim(t *testing.T) {
	for _, c := range []struct {
		headless, cover, want bool
	}{
		{true, true, true},
		{true, false, true},
		{false, true, true},
		{false, false, false},
	} {
		if got := skipBootAnim(c.headless, c.cover); got != c.want {
			t.Errorf("skipBootAnim(headless=%v, cover=%v) = %v, want %v", c.headless, c.cover, got, c.want)
		}
	}
}
