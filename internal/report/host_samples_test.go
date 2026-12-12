// Copyright 2026 Ji Mao Cai
// SPDX-License-Identifier: AGPL-3.0-or-later

package report

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"modavd/internal/hostsample"
	"modavd/internal/root"
)

func TestHostSamplesOnlyPacksNamedWindowsAndFields(t *testing.T) {
	dir := t.TempDir()
	c := collector{ctx: context.Background(), stage: t.TempDir()}
	for k, v := range map[string]string{
		hostsample.Current:            `{"reason":"checkpoint","command_line":"private argument","samples":[{"metrics":{"top_cpu":[{"name":"game.exe","path":"private directory"}]}}]}`,
		hostsample.Interrupted:        `{"reason":"checkpoint","samples":[{"metrics":{"top_cpu":[{"name":"private/path.exe"}]}}]}`,
		"host-samples-arbitrary.json": "private text",
	} {
		if err := os.WriteFile(filepath.Join(dir, k), []byte(v), 0600); err != nil {
			t.Fatal(err)
		}
	}
	files, err := listFiles(dir)
	if err != nil {
		t.Fatal(err)
	}
	c.hostSamples(dir, files)
	result := filepath.Join(c.stage, root.LogsDir)
	got, err := os.ReadDir(result)
	if err != nil || len(got) != 1 || got[0].Name() != hostsample.Current {
		t.Fatalf("staged: %v %v", got, err)
	}
	b, err := os.ReadFile(filepath.Join(result, hostsample.Current))
	if err != nil || strings.Contains(string(b), "private ") || !strings.Contains(string(b), "game.exe") {
		t.Fatalf("projection %s, %v", b, err)
	}
}

func TestHostSamplesMissingCoverageInSummaryAndArchive(t *testing.T) {
	dir := t.TempDir()
	c := collector{ctx: context.Background(), stage: t.TempDir()}
	file := hostsample.IncidentName(0)
	body := []byte(`{"reason":"incident","no_contemporaneous_samples":true,"events":[{"at":"2026-01-01T12:00:00Z","reason":"emulator-hang"}],"samples":[]}`)
	if err := os.WriteFile(filepath.Join(dir, file), body, 0600); err != nil {
		t.Fatal(err)
	}
	files, err := listFiles(dir)
	if err != nil {
		t.Fatal(err)
	}
	c.hostSamples(dir, files)
	data, err := os.ReadFile(filepath.Join(c.stage, root.LogsDir, file))
	if err != nil || !strings.Contains(string(data), "no_contemporaneous_samples") || !strings.Contains(strings.Join(c.lines, "\n"), "事件发生时没有可用的宿主采样") {
		t.Fatalf("%s %v %v", data, c.lines, err)
	}
}
