# catalog:system_status
# Чтение: характеристики и состояние машины. Только Windows PowerShell 5.1.
# Не собирает: вошедших пользователей, процессы, файлы, переменные окружения.
param($P)
$ErrorActionPreference = 'Stop'

# Каждый запрос к WMI независим: сбой одного класса (повреждённый репозиторий WMI, отказ провайдера на
# отдельной машине) не должен ронять весь опрос. Недоступное поле остаётся пустым, а не обрывает скрипт.
function Get-Wmi([string] $Class, [string] $Filter) {
    try {
        if ($Filter) { return @(Get-CimInstance -ClassName $Class -Filter $Filter -ErrorAction Stop) }
        return @(Get-CimInstance -ClassName $Class -ErrorAction Stop)
    } catch {
        return @()
    }
}

$os = $null
$osList = Get-Wmi 'Win32_OperatingSystem' ''
if ($osList.Count -gt 0) { $os = $osList[0] }
$cs = $null
$csList = Get-Wmi 'Win32_ComputerSystem' ''
if ($csList.Count -gt 0) { $cs = $csList[0] }
$bios = $null
$biosList = Get-Wmi 'Win32_BIOS' ''
if ($biosList.Count -gt 0) { $bios = $biosList[0] }
$cpus = Get-Wmi 'Win32_Processor' ''
$disks = Get-Wmi 'Win32_LogicalDisk' 'DriveType=3'
$nics = Get-Wmi 'Win32_NetworkAdapterConfiguration' 'IPEnabled=true'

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

$nowUtc = (Get-Date).ToUniversalTime()
$bootUtc = $nowUtc
if ($null -ne $os -and $null -ne $os.LastBootUpTime) { $bootUtc = ([datetime]$os.LastBootUpTime).ToUniversalTime() }
$uptime = [int64][math]::Floor(($nowUtc - $bootUtc).TotalSeconds)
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

$hostName = ''
if ($null -ne $cs) { $hostName = [string]$cs.Name }
if ([string]::IsNullOrWhiteSpace($hostName)) { $hostName = [Environment]::MachineName }

[ordered]@{
    hostname       = $hostName
    os             = [ordered]@{ name = [string]$os.Caption; version = [string]$os.Version; build = [string]$os.BuildNumber }
    hardware       = [ordered]@{ manufacturer = [string]$cs.Manufacturer; model = [string]$cs.Model; bios_serial = [string]$bios.SerialNumber }
    cpu            = [ordered]@{ model = $cpuModel; cores = $cores; threads = $threads; load_percent = $load }
    memory         = [ordered]@{ total_mb = [int64]([int64]$os.TotalVisibleMemorySize / 1024); free_mb = [int64]([int64]$os.FreePhysicalMemory / 1024) }
    disks          = $diskList
    boot_time      = $bootUtc.ToString('yyyy-MM-ddTHH:mm:ssZ')
    uptime_seconds = $uptime
    network        = $netList
}
