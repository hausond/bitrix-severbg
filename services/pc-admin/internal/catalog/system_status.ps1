# catalog:system_status
# Чтение: характеристики и состояние машины. Только Windows PowerShell 5.1.
# Не собирает: вошедших пользователей, процессы, файлы, переменные окружения.
param($P)
$ErrorActionPreference = 'Stop'

# Каждый запрос к WMI независим: сбой одного класса (повреждённый репозиторий WMI, отказ провайдера на
# отдельной машине) не должен ронять весь опрос. Недоступное поле остаётся пустым, а не обрывает скрипт.
$script:wmiDown = $false
function Get-Wmi([string] $Class, [string] $Filter) {
    if ($script:wmiDown) { return @() }
    try {
        if ($Filter) { return @(Get-CimInstance -ClassName $Class -Filter $Filter -OperationTimeoutSec 3 -ErrorAction Stop) }
        return @(Get-CimInstance -ClassName $Class -OperationTimeoutSec 3 -ErrorAction Stop)
    } catch {
        # Отказ в доступе (вход по SSH без прав администратора) или сбой провайдера: каждая попытка
        # занимает секунды, поэтому после первой остальные запросы к WMI пропускаются.
        $script:wmiDown = $true
        return @()
    }
}

# Значение из реестра: нет ключа или значения — ''.
function Get-Reg([string] $Path, [string] $Name) {
    try {
        $v = (Get-ItemProperty -LiteralPath $Path -Name $Name -ErrorAction Stop).$Name
        if ($null -eq $v) { return '' }
        return ([string]$v).Trim()
    } catch {
        return ''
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

# Запасные источники без WMI: реестр и .NET (доступны обычному пользователю в SSH-сессии).
$ntKey = 'HKLM:\SOFTWARE\Microsoft\Windows NT\CurrentVersion'
$osName = ''
$osVersion = ''
$osBuild = ''
if ($null -ne $os) {
    $osName = [string]$os.Caption
    $osVersion = [string]$os.Version
    $osBuild = [string]$os.BuildNumber
} else {
    $osName = Get-Reg $ntKey 'ProductName'
    $osBuild = Get-Reg $ntKey 'CurrentBuildNumber'
    $osVersion = (Get-Reg $ntKey 'CurrentMajorVersionNumber') + '.' + (Get-Reg $ntKey 'CurrentMinorVersionNumber') + '.' + $osBuild
}
$hwMaker = ''
$hwModel = ''
$hwSerial = ''
if ($null -ne $cs) { $hwMaker = [string]$cs.Manufacturer; $hwModel = [string]$cs.Model } else {
    $biosKey = 'HKLM:\HARDWARE\DESCRIPTION\System\BIOS'
    $hwMaker = Get-Reg $biosKey 'SystemManufacturer'
    $hwModel = Get-Reg $biosKey 'SystemProductName'
}
if ($null -ne $bios) { $hwSerial = [string]$bios.SerialNumber }

$memTotalMb = [int64]0
$memFreeMb = [int64]0
if ($null -ne $os) {
    $memTotalMb = [int64]([int64]$os.TotalVisibleMemorySize / 1024)
    $memFreeMb = [int64]([int64]$os.FreePhysicalMemory / 1024)
} else {
    try {
        Add-Type -AssemblyName Microsoft.VisualBasic
        $ci = New-Object Microsoft.VisualBasic.Devices.ComputerInfo
        $memTotalMb = [int64]([uint64]$ci.TotalPhysicalMemory / 1MB)
        $memFreeMb = [int64]([uint64]$ci.AvailablePhysicalMemory / 1MB)
    } catch { }
}

$cores = 0
$threads = 0
$loads = @()
foreach ($c in $cpus) {
    $cores += [int]$c.NumberOfCores
    $threads += [int]$c.NumberOfLogicalProcessors
    if ($null -ne $c.LoadPercentage) { $loads += [int]$c.LoadPercentage }
}
if ($cpus.Count -eq 0) { $threads = [int][Environment]::ProcessorCount }
$load = $null
if ($loads.Count -gt 0) { $load = [int][math]::Round(($loads | Measure-Object -Average).Average) }

$nowUtc = (Get-Date).ToUniversalTime()
$bootUtc = $nowUtc
$uptime = [int64]0
if ($null -ne $os -and $null -ne $os.LastBootUpTime) {
    $bootUtc = ([datetime]$os.LastBootUpTime).ToUniversalTime()
    $uptime = [int64][math]::Floor(($nowUtc - $bootUtc).TotalSeconds)
} else {
    # GetTickCount64 из kernel32: не зависит ни от WMI, ни от языка счётчиков производительности.
    try {
        Add-Type -Namespace PcAdmin -Name Tick -MemberDefinition '[DllImport("kernel32.dll")] public static extern ulong GetTickCount64();'
        $uptime = [int64][math]::Floor([PcAdmin.Tick]::GetTickCount64() / 1000)
        $bootUtc = $nowUtc.AddSeconds(-$uptime)
    } catch { }
}
if ($uptime -lt 0) { $uptime = 0 }

$diskList = @()
foreach ($d in $disks) {
    $item = [ordered]@{ letter = [string]$d.DeviceID; size_bytes = [int64]$d.Size; free_bytes = [int64]$d.FreeSpace }
    if (-not [string]::IsNullOrWhiteSpace([string]$d.VolumeName)) { $item['label'] = [string]$d.VolumeName }
    $diskList += , $item
}

if ($script:wmiDown -and $disks.Count -eq 0) {
    foreach ($d in [IO.DriveInfo]::GetDrives()) {
        if ($d.DriveType -ne 'Fixed' -or -not $d.IsReady) { continue }
        $item = [ordered]@{ letter = ([string]$d.Name).Substring(0, 2); size_bytes = [int64]$d.TotalSize; free_bytes = [int64]$d.AvailableFreeSpace }
        if (-not [string]::IsNullOrWhiteSpace([string]$d.VolumeLabel)) { $item['label'] = [string]$d.VolumeLabel }
        $diskList += , $item
    }
}

$netList = @()
if ($script:wmiDown -and $nics.Count -eq 0) {
    foreach ($ni in [Net.NetworkInformation.NetworkInterface]::GetAllNetworkInterfaces()) {
        if ($ni.OperationalStatus -ne 'Up' -or $ni.NetworkInterfaceType -eq 'Loopback') { continue }
        $v4 = @($ni.GetIPProperties().UnicastAddresses | Where-Object { $_.Address.AddressFamily -eq 'InterNetwork' } | ForEach-Object { $_.Address.ToString() })
        if ($v4.Count -eq 0) { continue }
        $mac = ($ni.GetPhysicalAddress().GetAddressBytes() | ForEach-Object { $_.ToString('X2') }) -join ':'
        $netList += , ([ordered]@{ ipv4 = $v4; mac = $mac })
    }
}
foreach ($n in $nics) {
    $v4 = @($n.IPAddress | Where-Object { $_ -match '^\d{1,3}(\.\d{1,3}){3}$' })
    if ($v4.Count -eq 0) { continue }
    $netList += , ([ordered]@{ ipv4 = $v4; mac = [string]$n.MACAddress })
}

$cpuModel = ''
if ($cpus.Count -gt 0) { $cpuModel = ([string]$cpus[0].Name).Trim() } else { $cpuModel = Get-Reg 'HKLM:\HARDWARE\DESCRIPTION\System\CentralProcessor\0' 'ProcessorNameString' }

$hostName = ''
if ($null -ne $cs) { $hostName = [string]$cs.Name }
if ([string]::IsNullOrWhiteSpace($hostName)) { $hostName = [Environment]::MachineName }

[ordered]@{
    hostname       = $hostName
    os             = [ordered]@{ name = $osName; version = $osVersion; build = $osBuild }
    hardware       = [ordered]@{ manufacturer = $hwMaker; model = $hwModel; bios_serial = $hwSerial }
    cpu            = [ordered]@{ model = $cpuModel; cores = $cores; threads = $threads; load_percent = $load }
    memory         = [ordered]@{ total_mb = $memTotalMb; free_mb = $memFreeMb }
    disks          = $diskList
    boot_time      = $bootUtc.ToString('yyyy-MM-ddTHH:mm:ssZ')
    uptime_seconds = $uptime
    network        = $netList
}
