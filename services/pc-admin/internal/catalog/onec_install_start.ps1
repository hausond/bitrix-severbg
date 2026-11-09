# catalog:onec_install_start
# Запись: запустить установку платформы 1С ОТДЕЛЁННО от SSH-сеанса и сразу вернуть управление. Только Windows
# PowerShell 5.1. Параметры приходят отдельно (аргумент $P), в текст скрипта не подставляются; текст run.ps1 приходит
# из репозитория сервиса (параметр run_script_b64), а не от пользователя.
# Способ запуска - Win32_Process.Create через CIM: процесс создаёт провайдер WMI, он не входит в задание (job object)
# SSH-сеанса и переживает его обрыв; на машине не остаётся ни задач планировщика, ни служб - только каталог задачи.
# Каталог задачи: <staging_dir>\jobs\<job_id>\ (run.ps1, params.json, status.json); лог установщика:
# <staging_dir>\logs\<job_id>.log. Результат - {status, detail}: started | already_started | busy | not_staged | failed.
param($P)
$ErrorActionPreference = 'Stop'

function Result([string] $status, [string] $detail = '') { return [ordered]@{ status = $status; detail = $detail } }

function Test-JobAlive($statusPath) {
    if (-not (Test-Path -LiteralPath $statusPath -PathType Leaf)) { return $false }
    $s = Get-Content -LiteralPath $statusPath -Raw -Encoding UTF8 | ConvertFrom-Json
    if ([string]$s.state -ne 'running') { return $false }
    if ([int]$s.pid -gt 0) {
        $proc = Get-Process -Id ([int]$s.pid) -ErrorAction SilentlyContinue
        return ($null -ne $proc -and $proc.ProcessName -ieq 'powershell')
    }
    $age = (Get-Date).ToUniversalTime() - ([datetime]$s.updated_at).ToUniversalTime()
    return ($age.TotalSeconds -lt 120)
}

$segRe = '^[\p{L}\p{N}][\p{L}\p{N} _.()+,=\-]{0,118}$'
$jobId = [string]$P.job_id
if ($jobId -notmatch '^[0-9a-f]{32}$') { throw 'bad job id' }
$version = [string]$P.version
if ($version -notmatch '^8\.\d{1,5}\.\d{1,5}\.\d{1,5}$') { throw 'bad version' }
$root = [string]$P.staging_dir
if ($root -notmatch '^[A-Za-z]:\\[^<>:"/|?*\x00-\x1f]+$' -or $root -match '\.\.') { throw 'bad staging dir' }
$msiName = [string]$P.msi_name
if ($msiName -notmatch $segRe -or $msiName -notmatch '\.msi$' -or $msiName -match '\.\.') { throw 'bad msi name' }
if ([string]$P.transform -ne '1049.mst') { throw 'bad transform' }
$runText = [Text.Encoding]::UTF8.GetString([Convert]::FromBase64String([string]$P.run_script_b64))
if ($runText.Length -lt 50 -or $runText.Length -gt 20000) { throw 'bad run script' }

$verDir = Join-Path $root $version
$msi = Join-Path $verDir $msiName
$transform = Join-Path $verDir '1049.mst'
if (-not (Test-Path -LiteralPath $msi -PathType Leaf) -or -not (Test-Path -LiteralPath $transform -PathType Leaf)) { return Result 'not_staged' }

$jobsRoot = Join-Path $root 'jobs'
$jobDir = Join-Path $jobsRoot $jobId
$statusPath = Join-Path $jobDir 'status.json'
if (Test-Path -LiteralPath $statusPath -PathType Leaf) { return Result 'already_started' }
if (Test-Path -LiteralPath $jobsRoot -PathType Container) {
    foreach ($d in @(Get-ChildItem -LiteralPath $jobsRoot -Directory)) {
        if ($d.Name -ne $jobId -and (Test-JobAlive (Join-Path $d.FullName 'status.json'))) { return Result 'busy' }
    }
}

$logsDir = Join-Path $root 'logs'
New-Item -ItemType Directory -Force -Path $jobDir | Out-Null
New-Item -ItemType Directory -Force -Path $logsDir | Out-Null
$utf8 = New-Object System.Text.UTF8Encoding($false)
$runPath = Join-Path $jobDir 'run.ps1'
[IO.File]::WriteAllText($runPath, $runText, $utf8)
$params = [ordered]@{ version = $version; msi = $msi; transform = $transform; log = (Join-Path $logsDir ($jobId + '.log')) }
[IO.File]::WriteAllText((Join-Path $jobDir 'params.json'), (ConvertTo-Json -InputObject $params -Compress), $utf8)
$initial = [ordered]@{ state = 'running'; phase = 'starting'; pid = 0; exit_code = $null; updated_at = (Get-Date).ToUniversalTime().ToString('o') }
[IO.File]::WriteAllText($statusPath, (ConvertTo-Json -InputObject $initial -Compress), $utf8)

$ps = Join-Path $env:SystemRoot 'System32\WindowsPowerShell\v1.0\powershell.exe'
$cmd = '"' + $ps + '" -NoProfile -NonInteractive -ExecutionPolicy Bypass -File "' + $runPath + '"'
$r = Invoke-CimMethod -ClassName Win32_Process -MethodName Create -Arguments @{ CommandLine = $cmd; CurrentDirectory = $jobDir }
if ($null -eq $r -or [int]$r.ReturnValue -ne 0) { return Result 'failed' 'create_process' }
Result 'started'
