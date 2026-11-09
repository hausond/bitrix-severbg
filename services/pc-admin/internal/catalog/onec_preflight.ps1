# catalog:onec_preflight
# Чтение: факты о машине перед обновлением платформы 1С. Ничего не меняет. Только Windows PowerShell 5.1.
# Результат - один JSON: os_build, os64, smb_mapping, free_bytes (системный диск, -1 - не прочитано), client_running,
# server_running, msi_busy, onec_present. Имён процессов и путей в результате нет: решение принимает сервис.
# Параметр $P.kind = 'install' (установка с нуля): дополнительно ищется платформа 1С на самом ПК (onec_present) - только
# наличие каталога 1cv8 (Program Files, Program Files (x86), профили пользователей) и записи об удалении в HKLM.
# Содержимое каталогов и профилей не перечисляется и не читается.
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

# Поиск уже установленной платформы 1С (только для kind=install). Ошибка поиска не скрывается: считаем, что 1С есть.
$present = $false
if ($null -ne $P -and [string]$P.kind -eq 'install') {
    try {
        $dirs = @()
        foreach ($pf in @($env:ProgramFiles, ${env:ProgramFiles(x86)})) {
            if ($pf) { $dirs += (Join-Path $pf '1cv8') }
        }
        $usersRoot = Join-Path ([string]$env:SystemDrive + '\') 'Users'
        if (Test-Path -LiteralPath $usersRoot -PathType Container) {
            foreach ($u in @(Get-ChildItem -LiteralPath $usersRoot -Directory -Force -ErrorAction Stop)) {
                $dirs += (Join-Path $u.FullName 'AppData\Local\Programs\1cv8')
                $dirs += (Join-Path $u.FullName 'AppData\Local\Programs\Program Files\1cv8')
                $dirs += (Join-Path $u.FullName 'Program Files\1cv8')
            }
        }
        foreach ($d in $dirs) { if (Test-Path -LiteralPath $d -PathType Container) { $present = $true } }
        # Названия записей: 1C:Enterprise / 1С:Предприятие (латинская C или кириллическая С), не Development Tools.
        $nameRe = '(?i)^\s*1\s*[cс]\s*[:：]?\s*(enterprise|предприятие)'
        $keys = @('HKLM:\SOFTWARE\Microsoft\Windows\CurrentVersion\Uninstall', 'HKLM:\SOFTWARE\WOW6432Node\Microsoft\Windows\CurrentVersion\Uninstall')
        foreach ($key in $keys) {
            if (-not (Test-Path -LiteralPath $key)) { continue }
            foreach ($sub in @(Get-ChildItem -LiteralPath $key -ErrorAction Stop)) {
                $dn = [string]((Get-ItemProperty -LiteralPath $sub.PSPath -ErrorAction SilentlyContinue).DisplayName)
                if ($dn -match $nameRe -and $dn -notmatch '(?i)development tools') { $present = $true }
            }
        }
    } catch { $present = $true }
}

[ordered]@{
    os_build = $build; os64 = $os64; smb_mapping = $smb; free_bytes = $free
    client_running = $client; server_running = $server; msi_busy = $msiBusy; onec_present = $present
}
