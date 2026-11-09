# catalog:onec_job_status
# Чтение: состояние задачи установки платформы 1С на машине (status.json задачи и жив ли процесс установки).
# Ничего не меняет. Только Windows PowerShell 5.1. Результат - {status: ok|not_found, state, exit_code}:
# state - running | done | failed | lost (файл говорит «выполняется», но процесса уже нет).
param($P)
$ErrorActionPreference = 'Stop'

$jobId = [string]$P.job_id
if ($jobId -notmatch '^[0-9a-f]{32}$') { throw 'bad job id' }
$root = [string]$P.staging_dir
if ($root -notmatch '^[A-Za-z]:\\[^<>:"/|?*\x00-\x1f]+$' -or $root -match '\.\.') { throw 'bad staging dir' }

$statusPath = Join-Path (Join-Path (Join-Path $root 'jobs') $jobId) 'status.json'
if (-not (Test-Path -LiteralPath $statusPath -PathType Leaf)) { return [ordered]@{ status = 'not_found' } }
$s = Get-Content -LiteralPath $statusPath -Raw -Encoding UTF8 | ConvertFrom-Json
$state = [string]$s.state
if ($state -eq 'running') {
    $alive = $false
    if ([int]$s.pid -gt 0) {
        $proc = Get-Process -Id ([int]$s.pid) -ErrorAction SilentlyContinue
        $alive = ($null -ne $proc -and $proc.ProcessName -ieq 'powershell')
    } else {
        # Процесс ещё не успел записать свой PID: даём две минуты.
        $age = (Get-Date).ToUniversalTime() - ([datetime]$s.updated_at).ToUniversalTime()
        $alive = ($age.TotalSeconds -lt 120)
    }
    if (-not $alive) { $state = 'lost' }
}
if (@('running', 'done', 'failed', 'lost') -notcontains $state) { throw 'bad state' }
$code = $null
if ($null -ne $s.exit_code) { $code = [int]$s.exit_code }
[ordered]@{ status = 'ok'; state = $state; exit_code = $code }
