//go:build windows

package emu

import (
	"testing"

	"modavd/internal/avd"
)

// The boot screen is laid out for the orientation this round boots in: a title-bar rotation saved into the config is the
// next boot's, so the round's marker comes first.
func TestBootOrientationPrefersRoundMarker(t *testing.T) {
	land, port := avd.OrientationLandscape, avd.OrientationPortrait
	for _, tc := range []struct {
		name       string
		mk         setupMarker
		ok         bool
		configured string
		want       string
	}{
		{"marker of this round", setupMarker{Round: testRound, Orientation: port}, true, land, port},
		{"marker of this round, landscape", setupMarker{Round: testRound, Orientation: land}, true, port, land},
		{"marker names none", setupMarker{Round: testRound}, true, port, port},
		{"marker of another round", setupMarker{Round: "other", Orientation: port}, true, land, land},
		{"no marker", setupMarker{}, false, port, port},
	} {
		if got := bootOrientation(tc.mk, tc.ok, testRound, tc.configured); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
}
