//go:build windows

package avd

import (
	"testing"

	"modavd/internal/root"
)

func TestEngineKindKeepsLegacyDefaultAndReadsNextGenMarker(t *testing.T) {
	for _, tc := range []struct {
		name, marker string
		want         root.EngineKind
	}{
		{name: "missing", want: root.EngineClassic},
		{name: "classic", marker: "2", want: root.EngineClassic},
		{name: "next", marker: "10", want: root.EngineNextGen},
		{name: "next newer", marker: "11", want: root.EngineNextGen},
		{name: "unknown", marker: "9", want: root.EngineClassic},
		{name: "invalid", marker: "wat", want: root.EngineClassic},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := NewIni()
			if tc.marker != "" {
				cfg.Set("trampoline.force_version", tc.marker)
			}
			if got := (&Instance{Config: cfg}).EngineKind(); got != tc.want {
				t.Fatalf("EngineKind() = %q, want %q", got, tc.want)
			}
		})
	}
}
