$ErrorActionPreference = 'Stop'
Add-Type -TypeDefinition @'
using System;
using System.ComponentModel;
using System.Runtime.InteropServices;

public static class MetricsCpuSets {
    [DllImport("kernel32.dll", SetLastError = true)]
    static extern bool GetSystemCpuSetInformation(byte[] buffer, uint length,
        out uint returned, IntPtr process, uint flags);

    public static byte[] Read() {
        uint size;
        GetSystemCpuSetInformation(null, 0, out size, IntPtr.Zero, 0);
        byte[] data = new byte[size];
        if (!GetSystemCpuSetInformation(data, size, out size, IntPtr.Zero, 0))
            throw new Win32Exception(Marshal.GetLastWin32Error());
        return data;
    }
}
'@

function Get-CpuTopology {
    $data = [MetricsCpuSets]::Read()
    for ($offset = 0; $offset -lt $data.Length; $offset += $size) {
        $size = [BitConverter]::ToUInt32($data, $offset)
        if ($size -lt 8 -or $offset + $size -gt $data.Length) { throw 'Invalid CPU set size' }
        if ([BitConverter]::ToUInt32($data, $offset + 4) -ne 0 -or $size -lt 32) { continue }
        $group = [BitConverter]::ToUInt16($data, $offset + 12)
        [pscustomobject]@{
            Processor = "$group,$($data[$offset + 14])"
            Core = "$group,$($data[$offset + 15])"
            Efficiency = $data[$offset + 18]
            Cache = "$group,$($data[$offset + 16])"
        }
    }
}

function Get-CoreClasses($Topology, $Model) {
    if ($Model -notmatch 'Intel.*Core.*Ultra 7 356H\b' -or $Topology.Count -ne 16) { return }
    $fast = @($Topology | Where-Object Efficiency -eq 1)
    $shared = @($fast.Cache | Sort-Object -Unique)
    if ($fast.Count -ne 4 -or $shared.Count -ne 1 -or ($Topology.Core | Sort-Object -Unique).Count -ne 16) { return }
    $small = @($Topology | Where-Object Efficiency -eq 0)
    $efficient = @($small | Where-Object Cache -eq $shared[0])
    $lowPower = @($small | Where-Object Cache -ne $shared[0])
    if ($efficient.Count -eq 8 -and $lowPower.Count -eq 4) {
        @{ P = $fast.Processor; E = $efficient.Processor; LPE = $lowPower.Processor }
    }
}

function Get-CoreMetrics($Classes, $Counters, $Previous) {
    $logical = @($Counters | Where-Object Name -match '^\d+,\d+$')
    $average = $logical | Measure-Object ProcessorFrequency -Average -Minimum
    if ($average.Count -eq $logical.Count -and $average.Minimum -gt 0) {
        'cpu_frequency avg_frequency_hz=' + ($average.Average * 1e6).ToString([cultureinfo]::InvariantCulture)
    }
    foreach ($name in $Classes.Keys) {
        $members = $Classes[$name]
        $fields = @("cores=$($members.Count)i")
        $rows = @($Counters | Where-Object Name -in $members)
        $last = $Previous[$name]
        $Previous.Remove($name)
        if ($rows.Count -eq $members.Count) {
            $frequency = $rows | Measure-Object ProcessorFrequency -Average -Minimum
            if ($frequency.Count -eq $members.Count -and $frequency.Minimum -gt 0) {
                $fields += 'frequency_avg_hz=' + ($frequency.Average * 1e6).ToString([cultureinfo]::InvariantCulture)
            }
            $times = @{}
            foreach ($property in 'PercentIdleTime', 'PercentPrivilegedTime', 'PercentUserTime') {
                $counter = $rows | Measure-Object -Property $property -Sum
                if ($counter.Count -eq $members.Count) { $times[$property] = $counter.Sum }
            }
            if ($times.Count -eq 3) {
                $Previous[$name] = $times
                if ($last) {
                    $idle = $times.PercentIdleTime - $last.PercentIdleTime
                    $system = $times.PercentPrivilegedTime - $last.PercentPrivilegedTime
                    $user = $times.PercentUserTime - $last.PercentUserTime
                    $total = $idle + $system + $user
                    if ($total -gt 0 -and $idle -ge 0 -and $system -ge 0 -and $user -ge 0) {
                        $fields += 'usage_idle=' + (100 * $idle / $total).ToString('F3', [cultureinfo]::InvariantCulture)
                        $fields += 'usage_system=' + (100 * $system / $total).ToString('F3', [cultureinfo]::InvariantCulture)
                        $fields += 'usage_user=' + (100 * $user / $total).ToString('F3', [cultureinfo]::InvariantCulture)
                    }
                }
            }
        }
        "cpu_core_class,class=$name,source=heuristic " + ($fields -join ',')
    }
}

function Get-ZoneMetrics {
    foreach ($zone in Get-CimInstance -Namespace root/wmi -ClassName MSAcpi_ThermalZoneTemperature -ErrorAction Stop) {
        if (!$zone.Active -or $zone.InstanceName -notmatch '\\([A-Za-z0-9_]+)$') { continue }
        $raw = $zone.CurrentTemperature
        if ($raw -gt 0 -and $raw -lt 65535) {
            'thermal_zone,zone={0} temperature_c={1}' -f $Matches[1], (($raw - 2731.5) / 10).ToString('F2', [cultureinfo]::InvariantCulture)
        }
    }
}

function Open-IntelAdapter($Class, $DeviceId) {
    $devices = @(Get-PnpDevice -PresentOnly | Where-Object {
        $_.Class -eq $Class -and $_.Status -eq 'OK' -and $_.InstanceId -like "PCI\VEN_8086&DEV_$DeviceId&*"
    })
    if ($devices.Count -ne 1) { return }
    $bus = ($devices[0] | Get-PnpDeviceProperty -KeyName DEVPKEY_Device_BusNumber).Data
    $address = ($devices[0] | Get-PnpDeviceProperty -KeyName DEVPKEY_Device_Address).Data
    if ($null -eq $bus -or $null -eq $address) { return }
    if (!('WddmAdapter' -as [type])) { Add-Type -Path (Join-Path $PSScriptRoot 'WddmAdapter.cs') }
    $adapter = [WddmAdapter]::Open($bus, ($address -shr 16), ($address -band 65535))
    if ($adapter) {
        $adapter | Add-Member -NotePropertyName InstanceId -NotePropertyValue $devices[0].InstanceId
        return $adapter
    }
}

function Open-IntelNpu {
    $adapter = Open-IntelAdapter 'ComputeAccelerator' 'B03E'
    if (!$adapter) { return }
    $verified = $false
    try {
        $engines = @(Get-CimInstance Win32_PerfRawData_GPUPerformanceCounters_GPUEngine -Filter "Name LIKE '%$($adapter.Luid)%'" |
            ForEach-Object { $_.Name -replace '^pid_\d+_', '' } | Sort-Object -Unique)
        if ($engines.Count -eq 1 -and $engines[0] -eq "$($adapter.Luid)_phys_0_eng_0_engtype_Neural") {
            $verified = $true
            return $adapter
        }
    } finally {
        if (!$verified) { $adapter.Dispose() }
    }
}

function Get-ProcessTag($Name) {
    $Name -replace '#\d+$', '' -replace '[\r\n]', '_' -replace '([\\ ,=])', '\$1'
}

function Get-GpuClients($Adapter, $Nodes, $Previous, $Tags, $Processes) {
    $prefix = "$($Adapter.Luid)_phys_0"
    $current = @{}
    $usage = @{}
    $memory = @{}
    $engines = Get-CimInstance Win32_PerfRawData_GPUPerformanceCounters_GPUEngine -Filter "Name LIKE '%${prefix}_eng_%'" -Property Name,RunningTime,Timestamp_Sys100NS
    foreach ($counter in $engines) {
        if ($counter.Name -notmatch "^pid_(\d+)_${prefix}_eng_(\d+)_engtype_([a-zA-Z0-9]*)$") { continue }
        $processId = [uint32]$Matches[1]
        $id = [int]$Matches[2]
        $type = $Matches[3]
        if (!$type) { $type = 'node' }
        $nodes[$id] = "$type-$id"
        if (!$Processes -or !$Processes[$processId] -or $null -eq $counter.RunningTime) { continue }
        $start = $Processes[$processId].ElapsedTime
        $current[$counter.Name] = @{ Start = $start; Time = $counter.Timestamp_Sys100NS; Running = $counter.RunningTime }
        if (!$Previous.Clients) { continue }
        $last = $Previous.Clients[$counter.Name]
        if (!$last -or $last.Start -ne $start -or $counter.Timestamp_Sys100NS -le $last.Time -or $counter.RunningTime -lt $last.Running) { continue }
        $percent = 100.0 * ($counter.RunningTime - $last.Running) / ($counter.Timestamp_Sys100NS - $last.Time)
        if ($percent -le 100 -and ($null -eq $usage[$processId] -or $percent -gt $usage[$processId])) {
            $usage[$processId] = $percent
        }
    }
    $Previous.Clients = $current
    if (!$Processes) { return }
    foreach ($counter in Get-CimInstance Win32_PerfRawData_GPUPerformanceCounters_GPUProcessMemory -Filter "Name LIKE '%${prefix}'" -Property Name,SharedUsage,DedicatedUsage) {
        if ($counter.Name -notmatch "^pid_(\d+)_${prefix}$") { continue }
        $processId = [uint32]$Matches[1]
        if ($null -ne $counter.SharedUsage -and $null -ne $counter.DedicatedUsage) {
            $memory[$processId] = "smem_used_bytes=$($counter.SharedUsage)i,vram_used_bytes=$($counter.DedicatedUsage)i"
        }
    }
    foreach ($processId in @($usage.Keys) + @($memory.Keys) | Sort-Object -Unique) {
        if (!$Processes[$processId]) { continue }
        $name = Get-ProcessTag $Processes[$processId].Name
        $fields = @()
        if ($null -ne $usage[$processId]) { $fields += 'engine_busiest=' + $usage[$processId].ToString('F3', [cultureinfo]::InvariantCulture) }
        if ($memory[$processId]) { $fields += $memory[$processId] }
        "gpu_client,$Tags,pid=$processId,comm=$name " + ($fields -join ',')
    }
}

function Get-GpuMetrics($Adapter, $Nodes, $Previous, $Tags) {
    $now = [Diagnostics.Stopwatch]::GetTimestamp()
    $elapsed = ($now - $Previous.Time) * 1e7 / [Diagnostics.Stopwatch]::Frequency
    $Previous.Time = $now
    foreach ($id in $Nodes.Keys) {
        $running = $Adapter.NodeRunningTime($id)
        $last = $Previous[$id]
        $Previous[$id] = $running
        if ($null -eq $running -or $null -eq $last -or $running -lt $last -or $elapsed -le 0) { continue }
        $usage = 100.0 * ($running - $last) / $elapsed
        if ($usage -gt 100) { continue }
        "gpu_engine_usage,$Tags,engine=$($Nodes[$id]) usage=" + $usage.ToString('F3', [cultureinfo]::InvariantCulture)
    }

    $clock = $Adapter.GpuClock()
    $fields = @()
    if ($Adapter.MinMHz -gt 0) { $fields += "min_freq_hz=$([long]($Adapter.MinMHz * 1e6))i" }
    if ($Adapter.MaxMHz -gt 0) { $fields += "max_freq_hz=$([long]($Adapter.MaxMHz * 1e6))i" }
    if ($clock.ActualMHz -gt 0) { $fields += "act_freq_hz=$([long]($clock.ActualMHz * 1e6))i" }
    if ($clock.RequestedMHz -gt 0) { $fields += "cur_freq_hz=$([long]($clock.RequestedMHz * 1e6))i" }
    if ($fields.Count) { "gpu_frequency,$Tags,tile=gt0 " + ($fields -join ',') }

    try {
        $memory = Get-CimInstance Win32_PerfRawData_GPUPerformanceCounters_GPUAdapterMemory -Filter "Name='$($Adapter.Luid)_phys_0'" -Property SharedUsage
        $fields = @()
        if ($null -ne $memory.SharedUsage) { $fields += "smem_used_bytes=$($memory.SharedUsage)i" }
        if ($Previous.SharedTotal -gt 0) { $fields += "smem_total_bytes=$($Previous.SharedTotal)i" }
        if ($fields.Count) { "gpu_memory,$Tags " + ($fields -join ',') }
    } catch { [Console]::Error.WriteLine("GPU memory: $_") }
    try {
        $meter = Get-CimInstance Win32_PerfRawData_PowerMeterCounter_EnergyMeter -Filter "Name='RAPL_Package0_PP1'" -Property Energy,Time
        $last = $Previous.Meter
        $Previous.Meter = $meter
        if ($meter -and $last -and $meter.Time -gt $last.Time -and $meter.Energy -ge $last.Energy) {
            $watts = ($meter.Energy - $last.Energy) * 3.6e-6 / ($meter.Time - $last.Time)
            "gpu_power,$Tags,type=gpu_cur_power power_w=" + $watts.ToString('F4', [cultureinfo]::InvariantCulture)
        }
    } catch { [Console]::Error.WriteLine("GPU power: $_") }
}

function Get-PmtMetrics($Sensor, $Previous, $HasNpu, $GpuTags) {
    $coreMax = $Sensor.CoreMaximaC() | Where-Object { $_ -gt 0 -and $_ -lt 127 } | Measure-Object -Maximum
    if ($coreMax.Count) { "cpu_core_temperature max_c=$($coreMax.Maximum)i" }
    if ($GpuTags) {
        $temperature = $Sensor.GpuTemperatureC()
        if ($temperature -gt 0 -and $temperature -lt 127) { "gpu_temperature,$GpuTags temperature_c=${temperature}i" }
    }
    $fields = @()
    if ($HasNpu) {
        $temperature = $Sensor.NpuTemperatureC()
        if ($temperature -gt 0 -and $temperature -lt 127) { $fields += "temperature_c=${temperature}i" }
        try { $fields += "tile_config=$($Sensor.NpuTileConfigRaw())i" }
        catch { [Console]::Error.WriteLine("NPU tile config: $_") }
    }
    $sample = @{
        Time = [Diagnostics.Stopwatch]::GetTimestamp()
        Package = $Sensor.PackageEnergyTicks()
        Npu = $Sensor.NpuEnergyTicks()
        Transfers = $Sensor.NpuTransferTicks()
    }
    $last = $Previous.Sample
    $Previous.Sample = $sample
    if ($last -and $sample.Time -gt $last.Time) {
        $seconds = ($sample.Time - $last.Time) / [Diagnostics.Stopwatch]::Frequency
        if ($sample.Package -ge $last.Package) {
            $watts = ($sample.Package - $last.Package) / 16384.0 / $seconds
            'powerstat_package current_power_consumption_watts=' + $watts.ToString('F3', [cultureinfo]::InvariantCulture)
            if ($GpuTags) { "gpu_power,$GpuTags,type=pkg_cur_power power_w=" + $watts.ToString('F3', [cultureinfo]::InvariantCulture) }
        }
        if ($HasNpu) {
            if ($sample.Npu -ge $last.Npu) {
                $watts = ($sample.Npu - $last.Npu) / 16384.0 / $seconds
                $fields += 'power_w=' + $watts.ToString('F3', [cultureinfo]::InvariantCulture)
            }
            $ticks = ([long]$sample.Transfers - [long]$last.Transfers) -band 4294967295L
            $bytesPerSecond = $ticks * 1024.0 / $seconds
            $fields += 'bandwidth_bytes_per_second=' + $bytesPerSecond.ToString('F0', [cultureinfo]::InvariantCulture)
        }
    }
    if ($fields.Count) { 'npu ' + ($fields -join ',') }
}

function Get-NpuPowerState($InstanceId) {
    $data = (Get-PnpDeviceProperty -InstanceId $InstanceId -KeyName DEVPKEY_Device_PowerData -ErrorAction Stop).Data
    if ($data.Length -lt 8 -or [BitConverter]::ToUInt32($data, 0) -ne $data.Length) { return }
    $state = [BitConverter]::ToUInt32($data, 4)
    if ($state -ge 1 -and $state -le 4) { return ($state - 1) }
}

function Get-NpuMetrics($Adapter, $Previous, $HasPmt, $Limits) {
    $fields = @()
    if ($Limits.MaxTiles -gt 0) { $fields += "max_tiles=$($Limits.MaxTiles)i" }
    if ($Adapter.InstanceId) {
        try {
            $state = Get-NpuPowerState $Adapter.InstanceId
            if ($null -ne $state) { $fields += "pnp_power_state=${state}i" }
        } catch { [Console]::Error.WriteLine("NPU power state: $_") }
    }
    $running = $Adapter.NodeRunningTime(0)
    $now = [Diagnostics.Stopwatch]::GetTimestamp()
    if ($null -ne $running -and $null -ne $Previous.Running -and $running -ge $Previous.Running -and $now -gt $Previous.Time) {
        $elapsed = ($now - $Previous.Time) * 1e7 / [Diagnostics.Stopwatch]::Frequency
        $percent = 100.0 * ($running - $Previous.Running) / $elapsed
        if ($percent -le 100) { $fields += 'utilization=' + $percent.ToString('F3', [cultureinfo]::InvariantCulture) }
    }
    $Previous.Running = $running
    $Previous.Time = $now
    $clocks = $Adapter.NodeZeroClocksHz()
    if ($clocks) {
        $hz, $maximum = $clocks
        if (!$maximum) { $maximum = $Limits.CoreClockRate }
        if ($maximum -gt 0) { $fields += "frequency_max_hz=${maximum}i" }
        $idleClock = $maximum -gt 0 -and $null -ne $percent -and $percent -eq 0
        if (($hz -gt 0 -or $idleClock) -and (!$maximum -or $hz -le $maximum) -and
            (!$Limits.CoreClockRate -or $hz -le $Limits.CoreClockRate)) { $fields += "frequency_hz=${hz}i" }
    }
    try {
        $memory = Get-CimInstance Win32_PerfRawData_GPUPerformanceCounters_GPUAdapterMemory -Filter "Name='$($Adapter.Luid)_phys_0'" -Property DedicatedUsage,SharedUsage
        if ($null -ne $memory.DedicatedUsage -and $null -ne $memory.SharedUsage) {
            $fields += "memory_bytes=$($memory.DedicatedUsage + $memory.SharedUsage)i"
        }
    } catch { [Console]::Error.WriteLine("NPU memory: $_") }
    if (!$HasPmt) {
        $temperature = $Adapter.TemperatureDeciC()
        if ($temperature -gt 0 -and $temperature -lt 2000) {
            $fields += 'temperature_c=' + ($temperature / 10.0).ToString([cultureinfo]::InvariantCulture)
        }
    }
    if ($fields.Count) { 'npu ' + ($fields -join ',') }
}

function Get-ProcessMetrics($Counters, $State, $Limit = 20) {
    $timestamp = [DateTimeOffset]::UtcNow.ToUnixTimeMilliseconds().ToString() + '000000'
    $previous = $State.Snapshot
    $current = @{}
    $rows = foreach ($counter in $Counters) {
        $processId = $counter.IDProcess
        if (!$processId -or !$counter.ElapsedTime -or !$counter.Timestamp_Sys100NS -or
            $null -eq $counter.PercentProcessorTime -or $null -eq $counter.WorkingSet) { continue }
        $current[$processId] = $counter
        if (!$previous) { continue }
        $last = $previous[$processId]
        if (!$last -or $last.ElapsedTime -ne $counter.ElapsedTime -or
            $counter.Timestamp_Sys100NS -le $last.Timestamp_Sys100NS -or
            $counter.PercentProcessorTime -lt $last.PercentProcessorTime) { continue }
        $elapsed = $counter.Timestamp_Sys100NS - $last.Timestamp_Sys100NS
        $usage = 100.0 * ($counter.PercentProcessorTime - $last.PercentProcessorTime) / $elapsed
        [pscustomobject]@{ Id = $processId; Cpu = $usage; Ram = $counter.WorkingSet }
    }
    $State.Snapshot = $current
    if (!$rows) { return }

    $byCpu = $rows | Sort-Object -Property @{Expression='Cpu';Descending=$true},@{Expression='Ram';Descending=$true},Id | Select-Object -First $Limit
    $byRam = $rows | Sort-Object -Property @{Expression='Ram';Descending=$true},@{Expression='Cpu';Descending=$true},Id | Select-Object -First $Limit
    $seen = @{}
    foreach ($row in @($byCpu) + @($byRam)) {
        if ($seen[$row.Id]) { continue }
        $seen[$row.Id] = $true
        $counter = $current[$row.Id]
        $name = Get-ProcessTag $counter.Name
        $cpu = $row.Cpu.ToString('F3', [cultureinfo]::InvariantCulture)
        $fields = "cpu_percent=$cpu,memory_rss_bytes=$($row.Ram)i"
        if ($null -ne $counter.ThreadCount) { $fields += ",threads=$($counter.ThreadCount)i" }
        "process,pid=$($row.Id),process=$name $fields $timestamp"
    }
}

function Start-HardwareCollector {
    $previous = @{}
    $pmtState = @{}
    $cpuTimes = @{}
    $processState = @{}
    $zonesUnavailable = $false
    try {
        $topology = @(Get-CpuTopology)
        $classes = Get-CoreClasses $topology (Get-CimInstance Win32_Processor).Name
    } catch { [Console]::Error.WriteLine("CPU topology: $_") }
    try { $adapter = Open-IntelNpu } catch { [Console]::Error.WriteLine("NPU: $_") }
    if ($adapter) {
        try { $limits = [WddmAdapter]::ReadLimits() }
        catch { [Console]::Error.WriteLine("Level Zero limits: $_") }
    }
    try { $gpu = Open-IntelAdapter 'Display' 'B0A0' } catch { [Console]::Error.WriteLine("GPU: $_") }
    if ($gpu) {
        $gpuTags = 'gpu_id=0,driver=WDDM'
        $gpuState = @{ SharedTotal = $gpu.SharedMemoryBytes() }
        $nodes = @{}
        try { $gpu.OpenGpuClock() } catch { [Console]::Error.WriteLine("GPU clock: $_") }
    }
    try {
        Add-Type -Path (Join-Path $PSScriptRoot 'PtlTelemetry.cs')
        $pmt = [PtlTelemetry]::Open()
    } catch { [Console]::Error.WriteLine("Intel PMT: $_") }
    try {
        while ($null -ne [Console]::ReadLine()) {
            if ($topology.Count) { "platform logical_cpus=$($topology.Count)i" }
            $processes = $null
            try {
                $counters = Get-CimInstance Win32_PerfRawData_PerfProc_Process -Property Name,IDProcess,ElapsedTime,PercentProcessorTime,Timestamp_Sys100NS,WorkingSet,ThreadCount
                Get-ProcessMetrics $counters $processState
                $processes = $processState.Snapshot
            } catch { [Console]::Error.WriteLine("Process counters: $_") }
            try { Get-CoreMetrics $classes (Get-CimInstance Win32_PerfRawData_Counters_ProcessorInformation) $cpuTimes }
            catch { [Console]::Error.WriteLine("CPU counters: $_") }
            if ($pmt) {
                try { Get-PmtMetrics $pmt $pmtState ([bool]$adapter) $gpuTags }
                catch {
                    [Console]::Error.WriteLine("Intel PMT: $_")
                    $pmt.Dispose()
                    $pmt = $null
                }
            }
            if ($adapter) {
                try { Get-NpuMetrics $adapter $previous ([bool]$pmt) $limits }
                catch { [Console]::Error.WriteLine("NPU counters: $_") }
            }
            if ($gpu) {
                try { Get-GpuClients $gpu $nodes $gpuState $gpuTags $processes }
                catch { [Console]::Error.WriteLine("GPU clients: $_") }
                try { Get-GpuMetrics $gpu $nodes $gpuState $gpuTags }
                catch { [Console]::Error.WriteLine("GPU counters: $_") }
            }
            if (!$zonesUnavailable) {
                try { Get-ZoneMetrics } catch {
                    [Console]::Error.WriteLine("ACPI: $_")
                    $zonesUnavailable = $true
                }
            }
        }
    } finally {
        if ($pmt) { $pmt.Dispose() }
        if ($adapter) { $adapter.Dispose() }
        if ($gpu) { $gpu.Dispose() }
    }
}

if ($MyInvocation.InvocationName -ne '.') { Start-HardwareCollector }