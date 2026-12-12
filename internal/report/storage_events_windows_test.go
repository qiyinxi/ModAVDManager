// Copyright 2026 Ji Mao Cai
// SPDX-License-Identifier: AGPL-3.0-or-later

package report

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Run the shipping PS 5.1 reader on classic insertion strings and named manifest
// fields. The Ntfs payload contains a filename that must never reach the package.
func TestStorageEventAttribution(t *testing.T) {
	const fixtures = `
function Get-Volume { @{ Path = 'volume' } }
function Get-Partition { [pscustomobject]@{ AccessPaths = @('E:\') } }
function Get-Disk { [pscustomobject]@{ Number = 1; BusType = 'USB' } }
function Event($provider, $id, $data) {
    $e = [pscustomobject]@{ ProviderName = $provider; Id = $id; Data = $data; TimeCreated = [DateTime]::UtcNow }
    $e | Add-Member -MemberType ScriptMethod -Name ToXml -Value { "<Event><EventData>$($this.Data)</EventData></Event>" }
    $e
}

function Get-WinEvent {
    param($ListLog, $LogName, $FilterXPath, $MaxEvents, $ErrorAction)
    if ($ListLog) { return @{ IsEnabled = $true } }
    if ($MaxEvents -ne 1001 -or $FilterXPath -notmatch '259200000') { throw 'unbounded' }
    if ($LogName -eq 'System') {
        if ($FilterXPath -match 'EventID=98') { throw 'healthy volume notification in fault query' }
        Event 'disk' 153 '<Data>\Device\Harddisk1\DR7</Data>'
        Event 'disk' 51 '<Data>\Device\Harddisk10\DR7</Data>'
        Event 'UASPStor' 129 '<Data>\Device\RaidPort1</Data>'
    } else {
        Event 'Microsoft-Windows-Ntfs' 147 '<Data Name="VolumeName">E:</Data><Data Name="FileName">secret.txt</Data>'
    }
}

`
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	ps := filepath.Join(windowsDir(), "System32", "WindowsPowerShell", "v1.0", "powershell.exe")
	cmd := exec.CommandContext(ctx, ps, "-NoProfile", "-NonInteractive", "-Command", "-")
	cmd.Stdin = strings.NewReader(fixtures + storageScript + "\n")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("read storage events: %v, %s", err, out)
	}
	var result struct{ StorageEvents []storageSnapshot }
	if err := json.Unmarshal(out, &result); err != nil || len(result.StorageEvents) != 1 {
		t.Fatalf("invalid response: %s (%v)", out, err)
	}
	snapshot := result.StorageEvents[0]
	if snapshot.Number == nil || *snapshot.Number != 1 || len(snapshot.Logs) != 2 {
		t.Fatalf("bad mapping: %s", out)
	}
	sys, ntfs := snapshot.Logs[0], snapshot.Logs[1]
	if sys.Status != "ok" || len(sys.Events) != 2 || sys.Events[0].Relation != "root" || sys.Events[1].Relation != "unknown" || len(ntfs.Events) != 1 || ntfs.Events[0].Relation != "root" || strings.Contains(string(out), "secret") {
		t.Fatalf("bad event attribution or privacy: %s", out)
	}
	c := collector{ctx: ctx, h: storageTestHost{snapshot: snapshot}, root: t.TempDir(), stage: t.TempDir()}
	if err := c.diskEvents(); err != nil {
		t.Fatal(err)
	}
	summary := strings.Join(c.lines, "\n")
	for _, want := range []string{"USB", "磁盘 1", "disk 153（实例根所在盘）：1 次", "UASPStor 129（归属未知）：1 次", "147（实例根所在盘）：1 次"} {
		if !strings.Contains(summary, want) {
			t.Fatalf("missing %s in %s", want, summary)
		}
	}
	timeline, err := os.ReadFile(filepath.Join(c.stage, "storage-events.tsv"))
	if err != nil || strings.Count(string(timeline), "\n") != 4 || strings.Contains(string(timeline), "secret") {
		t.Fatalf("timeline: %s (%v)", timeline, err)
	}
}

type storageTestHost struct {
	Host
	snapshot storageSnapshot
}

func (h storageTestHost) StorageEvents(context.Context, string) (storageSnapshot, error) {
	return h.snapshot, nil
}
