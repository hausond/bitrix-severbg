# catalog:port_close
# Запись: закрыть порт - остановить службу (stop_service) или процесс (stop_process), которые его держат.
# Только Windows PowerShell 5.1. Параметры приходят отдельно (аргумент $P), в текст скрипта не подставляются.
# Скрипт не верит вызывающему: заново находит владельца порта и отказывает, если процесс или служба не те,
# которых ждали. PID не принимается. Остановка без -Force; служба с работающими зависимыми не останавливается.
# Результат - {status, detail}: stopped | owner_changed | not_listening | protected | has_service | failed.
# Защитный список ДУБЛИРУЕТ domain/portguard.go (тест catalog сверяет списки); менять только вместе с ним.
param($P)
$ErrorActionPreference = 'Stop'

$ProtectedServices = @('sshd', 'RpcSs', 'RpcEptMapper', 'DcomLaunch', 'LSM', 'SamSs', 'EventLog', 'Winmgmt', 'BFE', 'mpssvc', 'CryptSvc', 'Dnscache', 'nsi', 'Dhcp', 'Netman', 'NlaSvc', 'lmhosts', 'Power', 'ProfSvc', 'UserManager', 'PlugPlay', 'gpsvc', 'BrokerInfrastructure', 'SystemEventsBroker', 'CoreMessagingRegistrar', 'KeyIso')
$ProtectedProcesses = @('System', 'Idle', 'smss', 'csrss', 'wininit', 'winlogon', 'services', 'lsass', 'svchost', 'explorer', 'sshd')
$ProtectedPIDs = @(0, 4)
$KernelPortServices = @{ 'tcp/445' = 'LanmanServer'; 'tcp/5985' = 'WinRM'; 'tcp/5986' = 'WinRM' }

function Result([string] $status, [string] $detail = '') { return [ordered]@{ status = $status; detail = $detail } }

$proto = ([string]$P.protocol).ToLowerInvariant()
$action = [string]$P.action
$expected = [string]$P.expected_process
$svcName = [string]$P.service_name
$port = 0
if (-not [int]::TryParse([string]$P.port, [ref]$port) -or $port -lt 1 -or $port -gt 65535) { throw 'bad port' }
if ($proto -ne 'tcp' -and $proto -ne 'udp') { throw 'bad protocol' }
if ($expected -notmatch '^[\p{L}\p{N} _.()+-]{1,100}$') { throw 'bad process name' }
if ($action -ne 'stop_service' -and $action -ne 'stop_process') { throw 'bad action' }
if ($action -eq 'stop_service' -and $svcName -notmatch '^[A-Za-z0-9_.$-]{1,80}$') { throw 'bad service name' }
if ($action -eq 'stop_process' -and $svcName -ne '') { throw 'service name not allowed' }
$procNorm = $expected -replace '(?i)\.exe$', ''

# --- защитный список (повтор проверки сервиса) ---
if ($proto -eq 'tcp' -and $port -eq 22) { return Result 'protected' 'port' }
if ($procNorm -ieq 'sshd') { return Result 'protected' 'process' }
if ($action -eq 'stop_service') {
    if ($ProtectedServices -contains $svcName) { return Result 'protected' 'service' }
    if ($procNorm -ieq 'System') {
        $want = $KernelPortServices["$proto/$port"]
        if (-not $want -or $want -ine $svcName) { return Result 'protected' 'kernel_port' }
    } elseif (($ProtectedProcesses -contains $procNorm) -and ($procNorm -ine 'svchost')) {
        return Result 'protected' 'process'
    }
} else {
    if ($ProtectedProcesses -contains $procNorm) { return Result 'protected' 'process' }
}

# --- владелец порта прямо сейчас (netstat -ano: см. ports_listening) ---
$owners = @{}
$rx = '^\s*(TCP|UDP)\s+(\S+)\s+(\S+)\s+(?:(\S+)\s+)?(\d+)\s*$'
foreach ($line in @(& netstat.exe -ano)) {
    $m = [regex]::Match([string]$line, $rx)
    if (-not $m.Success -or $m.Groups[1].Value.ToLowerInvariant() -ne $proto) { continue }
    if ($proto -eq 'tcp') {
        if (-not $m.Groups[4].Success) { continue }
        if ($m.Groups[3].Value -ne '0.0.0.0:0' -and $m.Groups[3].Value -ne '[::]:0') { continue }
    }
    $local = $m.Groups[2].Value
    $i = $local.LastIndexOf(':')
    if ($i -lt 1 -or $local.Substring($i + 1) -ne [string]$port) { continue }
    $owners[[int]$m.Groups[5].Value] = $true
}
if ($owners.Count -eq 0) { return Result 'not_listening' }
if ($owners.Count -gt 1) { return Result 'owner_changed' 'several_owners' }
$ownerPid = [int]@($owners.Keys)[0]
if ($ownerPid -eq 0) { return Result 'protected' 'pid' }
if ($ownerPid -eq 4 -and $action -ne 'stop_service') { return Result 'protected' 'pid' }

$owner = Get-Process -Id $ownerPid -ErrorAction SilentlyContinue
if ($null -eq $owner -or ([string]$owner.ProcessName) -ine $procNorm) { return Result 'owner_changed' 'process' }

# Службы владельца (процесс System ядра служб не имеет: его порты закрывает служба из KernelPortServices).
$ownerServices = @()
if ($ownerPid -ne 4) {
    try {
        $ownerServices = @(Get-CimInstance -ClassName Win32_Service -Filter "ProcessId = $ownerPid" -OperationTimeoutSec 5 -ErrorAction Stop | ForEach-Object { [string]$_.Name })
    } catch { return Result 'failed' 'services_unavailable' }
}

if ($action -eq 'stop_service') {
    if ($ownerPid -ne 4 -and -not ($ownerServices -contains $svcName)) { return Result 'owner_changed' 'service' }
    if (-not (Get-Service -Name $svcName -ErrorAction SilentlyContinue)) { return Result 'owner_changed' 'service' }
    try { Stop-Service -Name $svcName -ErrorAction Stop -WarningAction SilentlyContinue } catch { return Result 'failed' 'stop_service' }
} else {
    if ($ownerServices.Count -gt 0) { return Result 'has_service' }
    try { Stop-Process -Id $ownerPid -ErrorAction Stop } catch { return Result 'failed' 'stop_process' }
    Wait-Process -Id $ownerPid -Timeout 10 -ErrorAction SilentlyContinue
}
Start-Sleep -Milliseconds 700
Result 'stopped'
