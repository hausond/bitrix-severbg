# catalog:onec_preflight
# Чтение: факты о машине перед обновлением платформы 1С. Ничего не меняет. Только Windows PowerShell 5.1.
# Результат - один JSON: os_build, os64, smb_mapping, free_bytes (системный диск, -1 - не прочитано), client_running,
# server_running, reboot_pending, msi_busy. Имён процессов и путей в результате нет: решение принимает сервис.
param($P)
$ErrorActionPreference = 'Stop'

$build = 0
[void][int]::TryParse([string](Get-CimInstance -ClassName Win32_OperatingSystem).BuildNumber, [ref]$build)
$os64 = [Environment]::Is64BitOperatingSystem
$smb = [bool](Get-Command -Name New-SmbMapping -ErrorAction SilentlyContinue)

$free = -1
try {
    $drive = ([string]$env:SystemDrive).TrimEnd(':')
    if ($drive -match '^[A-Za-z]$') {
        $disk = Get-CimInstance -ClassName Win32_LogicalDisk -Filter ("DeviceID='" + $drive + ":'")
        if ($null -ne $disk -and $null -ne $disk.FreeSpace) { $free = [int64]$disk.FreeSpace }
    }
} catch { $free = -1 }

# Процессы 1С: клиентские мешают замене файлов, серверные (ragent, rphost, rmngr) сервис не трогает совсем.
$running = @{}
foreach ($proc in @(Get-Process -ErrorAction SilentlyContinue)) { $running[$proc.ProcessName.ToLowerInvariant()] = $true }
$client = $false
foreach ($n in @('1cv8', '1cv8c', '1cv8s', '1cv8ctl')) { if ($running.ContainsKey($n)) { $client = $true } }
$server = $false
foreach ($n in @('ragent', 'rphost', 'rmngr')) { if ($running.ContainsKey($n)) { $server = $true } }

# Ожидающая перезагрузка: CBS, Windows Update, отложенные операции с файлами.
$reboot = $false
if (Test-Path -LiteralPath 'HKLM:\SOFTWARE\Microsoft\Windows\CurrentVersion\Component Based Servicing\RebootPending') { $reboot = $true }
if (Test-Path -LiteralPath 'HKLM:\SOFTWARE\Microsoft\Windows\CurrentVersion\WindowsUpdate\Auto Update\RebootRequired') { $reboot = $true }
$pfro = (Get-ItemProperty -LiteralPath 'HKLM:\SYSTEM\CurrentControlSet\Control\Session Manager' -Name PendingFileRenameOperations -ErrorAction SilentlyContinue).PendingFileRenameOperations
if (@($pfro | Where-Object { $_ }).Count -gt 0) { $reboot = $true }

# Другая установка MSI: движок держит мьютекс Global\_MSIExecute. Не открылся по другой причине - считаем занятым.
$msiBusy = $false
$mutex = $null
try {
    $mutex = [System.Threading.Mutex]::OpenExisting('Global\_MSIExecute')
    $msiBusy = $true
} catch [System.Threading.WaitHandleCannotBeOpenedException] {
    $msiBusy = $false
} catch {
    $msiBusy = $true
} finally {
    if ($null -ne $mutex) { $mutex.Dispose() }
}

[ordered]@{
    os_build = $build; os64 = $os64; smb_mapping = $smb; free_bytes = $free
    client_running = $client; server_running = $server; reboot_pending = $reboot; msi_busy = $msiBusy
}
