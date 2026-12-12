# Copyright 2026 Ji Mao Cai
# SPDX-License-Identifier: AGPL-3.0-or-later

# Runs in Windows PowerShell 5.1, on stdin like cim.ps1. Only emit disk identity by
# number/bus, timestamps and event kinds. Event XML can contain filenames and serials.
$ErrorActionPreference = 'Stop'
$ProgressPreference = 'SilentlyContinue'
[Console]::OutputEncoding = New-Object Text.UTF8Encoding $false

function DiskRelation($eventXml, $diskNumber, $volumePaths) {
    if ($null -eq $diskNumber) { return 'unknown' }
    foreach ($field in $eventXml.SelectNodes("/*[local-name()='Event']/*[local-name()='EventData']/*[local-name()='Data']")) {
        $value = [string]$field.InnerText
        $name = [string]$field.GetAttribute('Name')
        if ($name -eq 'DiskNumber' -and $value -match '^\d+$') {
            if ([int64]$value -eq $diskNumber) { return 'root' }
            return 'other'
        }
        if (($name -in '', 'DeviceName', 'Device') -and $value -match '^\\Device\\Harddisk(\d+)\\(?:DR|Partition)\d+$') {
            if ([int64]$Matches[1] -eq $diskNumber) { return 'root' }
            return 'other'
        }
        if (($name -in 'VolumeName', 'DriveName', 'VolumeId', '') -and $value) {
            if ($volumePaths -contains $value.TrimEnd('\')) { return 'root' }
            if ($value -match '^[A-Za-z]:\\?$') { return 'other' }
        }
    }
    return 'unknown'
}

function ReadLog($channel, $predicate, $diskNumber, $volumePaths) {
    $rows = New-Object System.Collections.ArrayList
    $status = 'ok'
    $filter = "*[System[TimeCreated[timediff(@SystemTime) <= 259200000] and ($predicate)]]"
    try {
        if (!(Get-WinEvent -ListLog $channel).IsEnabled) { throw 'disabled' }
        $events = @(Get-WinEvent -LogName $channel -FilterXPath $filter -MaxEvents 1001 -ErrorAction Stop)
        if ($events.Count -gt 1000) { $status = 'limited' }
        foreach ($e in ($events | Select-Object -First 1000)) {
            $relation = DiskRelation ([xml]$e.ToXml()) $diskNumber $volumePaths
            if ($relation -eq 'other') { continue }
            [void]$rows.Add(@{ relation = $relation; time = $e.TimeCreated.ToUniversalTime().ToString('yyyy-MM-ddTHH:mm:ss.fffZ'); provider = $e.ProviderName; id = $e.Id })
        }
    } catch {
        if ($_.FullyQualifiedErrorId -notlike 'NoMatchingEventsFound,*') { $status = 'unavailable' }
    }
    @{ channel = $channel; status = $status; events = $rows }
}

$diskNumber = $null
$bus = ''
$volumePaths = @()
try {
    $volume = Get-Volume -FilePath $env:MODAVD_STORAGE_PATH
    $disk = @($volume | Get-Partition | Get-Disk)
    if ($disk.Count -eq 1 -and $null -ne $disk[0].Number) {
        $paths = @(Get-Partition -DiskNumber $disk[0].Number | ForEach-Object { $_.AccessPaths } | Where-Object { $_ } | ForEach-Object { $_.TrimEnd('\') })
        $diskNumber = [int]$disk[0].Number
        $bus = [string]$disk[0].BusType
        $volumePaths = $paths
    }
} catch {}

$system = "(Provider[@Name='disk'] and (EventID=7 or EventID=51 or EventID=153)) or ((Provider[@Name='UASPStor'] or Provider[@Name='storahci'] or Provider[@Name='stornvme'] or Provider[@Name='iaStorA'] or Provider[@Name='iaStorAC']) and EventID=129) or ((Provider[@Name='Ntfs'] or Provider[@Name='Microsoft-Windows-Ntfs']) and (EventID=50 or EventID=55 or EventID=57 or EventID=137 or EventID=140))"
$logs = @(
    ReadLog 'System' $system $diskNumber $volumePaths
    ReadLog 'Microsoft-Windows-Ntfs/Operational' "Provider[@Name='Microsoft-Windows-Ntfs'] and EventID=147" $diskNumber $volumePaths
)
@{ storageEvents = @(@{ number = $diskNumber; bus = $bus; logs = $logs }) } | ConvertTo-Json -Compress -Depth 7
