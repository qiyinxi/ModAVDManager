package report

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"modavd/internal/hostsample"
	"modavd/internal/root"
)

// TestHostSamplesSummaryHonorsSelection goes through hostSamples, which reads back the file copyBounded filtered:
// with instance 0 selected the summary names only mas_0's events, and a window left without samples or events once
// the other instances' events are gone is dropped, not reported as an error.
func TestHostSamplesSummaryHonorsSelection(t *testing.T) {
	dir := t.TempDir()
	withSamples := hostsample.IncidentName(0)
	eventsOnly := hostsample.IncidentName(1)
	for name, body := range map[string]string{
		withSamples: `{"reason":"incident","samples":[{"at":"2026-01-01T12:00:00Z","metrics":{}}],"events":[` +
			`{"at":"2026-01-01T12:00:00Z","reason":"emulator-hang","instance":0,"qemu_pid":100},` +
			`{"at":"2026-01-01T12:00:01Z","reason":"qemu-exit","instance":2,"qemu_pid":222}]}`,
		eventsOnly: `{"reason":"incident","no_contemporaneous_samples":true,"samples":[],"events":[` +
			`{"at":"2026-01-01T12:00:00Z","reason":"emulator-hang","instance":2,"qemu_pid":222}]}`,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	files, err := listFiles(dir)
	if err != nil {
		t.Fatal(err)
	}
	c := collector{opt: CollectOptions{Instances: []int{0}}, ctx: context.Background(), stage: t.TempDir()}
	c.hostSamples(dir, files)
	summary := strings.Join(c.lines, "\n")
	if !strings.Contains(summary, "mas_0  qemu PID 100") || strings.Contains(summary, "mas_2") || strings.Contains(summary, "222") || strings.Contains(summary, "失败") {
		t.Fatalf("summary:\n%s", summary)
	}
	if _, err := os.Stat(filepath.Join(c.stage, root.LogsDir, withSamples)); err != nil {
		t.Fatalf("window with samples not staged: %v", err)
	}
	if _, err := os.Stat(filepath.Join(c.stage, root.LogsDir, eventsOnly)); !os.IsNotExist(err) {
		t.Fatalf("window with only another instance's events staged: %v", err)
	}
}

func TestBoundedHostSampleSelection(t *testing.T) {
	dir := t.TempDir()
	name := "host-samples-incident-0.json"
	src := filepath.Join(dir, name)
	data := `{"samples":[{"cpu":123}],"Events":[{"instance":0,"qemu_pid":100},{"instance":2,"qemu_pid":222},{"qemu_pid":777}]}`
	if err := os.WriteFile(src, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name    string
		indices []int
		events  int
	}{
		{"legacy", nil, 3}, {"selected zero", []int{0}, 1}, {"host only", []int{}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := collector{opt: CollectOptions{Instances: tc.indices}, ctx: context.Background(), stage: t.TempDir()}
			dest := filepath.Join(c.stage, root.LogsDir, name)
			n, _, err := c.copyBounded(src, dest, 1<<20)
			if err != nil {
				t.Fatal(err)
			}
			b, err := os.ReadFile(dest)
			if err != nil {
				t.Fatal(err)
			}
			var w struct {
				Samples []struct{ CPU int }
				Events  []struct{ Instance int }
			}
			if err := json.Unmarshal(b, &w); err != nil {
				t.Fatal(err)
			}
			if len(w.Samples) != 1 || w.Samples[0].CPU != 123 || len(w.Events) != tc.events || int64(len(b)) != n {
				t.Fatalf("unexpected staged sample: %s", b)
			}
			if tc.indices != nil && (strings.Contains(string(b), "222") || strings.Contains(string(b), "777")) {
				t.Fatal("found excluded or unowned event")
			}
			if tc.indices == nil && string(b) != data {
				t.Fatal("changed default snapshot")
			}
		})
	}
}
