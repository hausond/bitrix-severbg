# catalog:service_start
# Запись: запустить службу по имени (откат закрытия порта). Только Windows PowerShell 5.1.
# Результат - {status, detail}: started | already_running | not_found | protected | failed.
# Защитный список ДУБЛИРУЕТ domain/portguard.go (тест catalog сверяет списки); менять только вместе с ним.
param($P)
$ErrorActionPreference = 'Stop'

$ProtectedServices = @('sshd', 'RpcSs', 'RpcEptMapper', 'DcomLaunch', 'LSM', 'SamSs', 'EventLog', 'Winmgmt', 'BFE', 'mpssvc', 'CryptSvc', 'Dnscache', 'nsi', 'Dhcp', 'Netman', 'NlaSvc', 'lmhosts', 'Power', 'ProfSvc', 'UserManager', 'PlugPlay', 'gpsvc', 'BrokerInfrastructure', 'SystemEventsBroker', 'CoreMessagingRegistrar', 'KeyIso')

function Result([string] $status, [string] $detail = '') { return [ordered]@{ status = $status; detail = $detail } }

$name = [string]$P.service_name
if ($name -notmatch '^[A-Za-z0-9_.$-]{1,80}$') { throw 'bad service name' }
if ($ProtectedServices -contains $name) { return Result 'protected' 'service' }

$svc = Get-Service -Name $name -ErrorAction SilentlyContinue
if ($null -eq $svc) { return Result 'not_found' }
if ($svc.Status -eq 'Running') { return Result 'already_running' }
try {
    Start-Service -Name $name -ErrorAction Stop -WarningAction SilentlyContinue
    $svc.WaitForStatus('Running', [TimeSpan]::FromSeconds(15))
} catch { return Result 'failed' 'start_service' }
Result 'started'
