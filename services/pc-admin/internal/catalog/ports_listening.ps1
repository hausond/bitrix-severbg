# catalog:ports_listening
# Чтение: слушающие порты - TCP в состоянии Listen и UDP-конечные точки. Только Windows PowerShell 5.1.
# Источник - netstat -ano: по SSH Get-NetTCPConnection отдаёт неполный список, а разбор столбцов netstat не зависит
# от языка системы (слушающий TCP-сокет определяется по чужому адресу 0.0.0.0:0 или [::]:0, а не по тексту
# состояния). Службы процесса берутся из Win32_Service (запрос ограничен тремя секундами; нет прав или сбой WMI -
# службы пустые, остальное работает).
# Не собирает: командные строки, пути процессов, владельца процесса и пользователей, удалённые подключения.
param($P)
$ErrorActionPreference = 'Stop'
$limit = 5001

# Службы по PID одним запросом.
$services = @{}
try {
    foreach ($s in @(Get-CimInstance -ClassName Win32_Service -Filter 'ProcessId > 0' -OperationTimeoutSec 3 -ErrorAction Stop)) {
        $k = [int]$s.ProcessId
        if (-not $services.ContainsKey($k)) { $services[$k] = New-Object System.Collections.ArrayList }
        [void]$services[$k].Add([string]$s.Name)
    }
} catch { $services = @{} }

# Имена процессов по PID: только имя, без пути.
$names = @{}
foreach ($p in @(Get-Process -ErrorAction SilentlyContinue)) { $names[[int]$p.Id] = [string]$p.ProcessName }

$items = New-Object System.Collections.ArrayList
$rx = '^\s*(TCP|UDP)\s+(\S+)\s+(\S+)\s+(?:(\S+)\s+)?(\d+)\s*$'
foreach ($line in @(& netstat.exe -ano)) {
    if ($items.Count -ge $limit) { break }
    $m = [regex]::Match([string]$line, $rx)
    if (-not $m.Success) { continue }
    $proto = $m.Groups[1].Value.ToLowerInvariant()
    $local = $m.Groups[2].Value
    $foreign = $m.Groups[3].Value
    $procId = [int]$m.Groups[5].Value
    if ($proto -eq 'tcp') {
        if (-not $m.Groups[4].Success) { continue }
        if ($foreign -ne '0.0.0.0:0' -and $foreign -ne '[::]:0') { continue }
    }
    $i = $local.LastIndexOf(':')
    if ($i -lt 1) { continue }
    $port = 0
    if (-not [int]::TryParse($local.Substring($i + 1), [ref]$port)) { continue }
    $addr = $local.Substring(0, $i).Trim('[', ']')
    if (-not $names.ContainsKey($procId)) { continue }
    $svc = @()
    if ($services.ContainsKey($procId)) { $svc = @($services[$procId] | Sort-Object -Unique) }
    [void]$items.Add([ordered]@{ proto = $proto; address = $addr; port = $port; pid = $procId; process = $names[$procId]; services = $svc })
}

[ordered]@{ items = $items.ToArray() }
