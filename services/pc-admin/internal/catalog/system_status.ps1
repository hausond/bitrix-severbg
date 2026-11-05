# catalog:system_status
# Чтение: характеристики и состояние машины. Только Windows PowerShell 5.1.
# Не собирает: вошедших пользователей, процессы, файлы, переменные окружения.
param($P)
$ErrorActionPreference = 'Stop'

$os = Get-CimInstance -ClassName Win32_OperatingSystem
$cs = Get-CimInstance -ClassName Win32_ComputerSystem
$bios = Get-CimInstance -ClassName Win32_BIOS
$cpus = @(Get-CimInstance -ClassName Win32_Processor)
$disks = @(Get-CimInstance -ClassName Win32_LogicalDisk -Filter 'DriveType=3')
$nics = @(Get-CimInstance -ClassName Win32_NetworkAdapterConfiguration -Filter 'IPEnabled=true')

$cores = 0
$threads = 0
$loads = @()
foreach ($c in $cpus) {
    $cores += [int]$c.NumberOfCores
    $threads += [int]$c.NumberOfLogicalProcessors
    if ($null -ne $c.LoadPercentage) { $loads += [int]$c.LoadPercentage }
}
$load = $null
if ($loads.Count -gt 0) { $load = [int][math]::Round(($loads | Measure-Object -Average).Average) }

$bootUtc = $os.LastBootUpTime.ToUniversalTime()
$uptime = [int64][math]::Floor(((Get-Date).ToUniversalTime() - $bootUtc).TotalSeconds)
if ($uptime -lt 0) { $uptime = 0 }

$diskList = @()
foreach ($d in $disks) {
    $item = [ordered]@{ letter = [string]$d.DeviceID; size_bytes = [int64]$d.Size; free_bytes = [int64]$d.FreeSpace }
    if (-not [string]::IsNullOrWhiteSpace([string]$d.VolumeName)) { $item['label'] = [string]$d.VolumeName }
    $diskList += , $item
}

$netList = @()
foreach ($n in $nics) {
    $v4 = @($n.IPAddress | Where-Object { $_ -match '^\d{1,3}(\.\d{1,3}){3}$' })
    if ($v4.Count -eq 0) { continue }
    $netList += , ([ordered]@{ ipv4 = $v4; mac = [string]$n.MACAddress })
}

$cpuModel = ''
if ($cpus.Count -gt 0) { $cpuModel = ([string]$cpus[0].Name).Trim() }

[ordered]@{
    hostname       = [string]$cs.Name
    os             = [ordered]@{ name = [string]$os.Caption; version = [string]$os.Version; build = [string]$os.BuildNumber }
    hardware       = [ordered]@{ manufacturer = [string]$cs.Manufacturer; model = [string]$cs.Model; bios_serial = [string]$bios.SerialNumber }
    cpu            = [ordered]@{ model = $cpuModel; cores = $cores; threads = $threads; load_percent = $load }
    memory         = [ordered]@{ total_mb = [int64]([int64]$os.TotalVisibleMemorySize / 1024); free_mb = [int64]([int64]$os.FreePhysicalMemory / 1024) }
    disks          = $diskList
    boot_time      = $bootUtc.ToString('yyyy-MM-ddTHH:mm:ssZ')
    uptime_seconds = $uptime
    network        = $netList
}
