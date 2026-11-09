# catalog:onec_cleanup
# Запись: удалить каталог подготовки версии и файлы задачи обновления 1С после успеха; заодно чистит каталоги других
# версий и задач старше stale_days суток (остатки неудачных попыток), но не работающие. Логи установщика
# (<staging_dir>\logs) не трогает. Только Windows PowerShell 5.1. Параметры приходят отдельно (аргумент $P).
# Удаляются только вложенные каталоги <staging_dir> без точек повторной обработки; результат - {status, detail}: cleaned | failed.
param($P)
$ErrorActionPreference = 'Stop'

function Result([string] $status, [string] $detail = '') { return [ordered]@{ status = $status; detail = $detail } }

$jobId = [string]$P.job_id
if ($jobId -notmatch '^[0-9a-f]{32}$') { throw 'bad job id' }
$version = [string]$P.version
if ($version -notmatch '^8\.\d{1,5}\.\d{1,5}\.\d{1,5}$') { throw 'bad version' }
$root = [string]$P.staging_dir
if ($root -notmatch '^[A-Za-z]:\\[^<>:"/|?*\x00-\x1f]+$' -or $root -match '\.\.') { throw 'bad staging dir' }
$staleDays = [int]$P.stale_days
if ($staleDays -lt 1 -or $staleDays -gt 365) { throw 'bad stale days' }
$rootFull = [IO.Path]::GetFullPath($root).TrimEnd('\') + '\'

function Remove-Inside([string] $path) {
    if (-not (Test-Path -LiteralPath $path -PathType Container)) { return }
    $full = [IO.Path]::GetFullPath($path)
    if (-not $full.StartsWith($rootFull, [StringComparison]::OrdinalIgnoreCase) -or $full.Length -le $rootFull.Length) { return }
    $item = Get-Item -LiteralPath $full -Force
    if (($item.Attributes -band [IO.FileAttributes]::ReparsePoint) -ne 0) { return }
    Remove-Item -LiteralPath $full -Recurse -Force -ErrorAction SilentlyContinue
}

function Test-Running([string] $dir) {
    $sp = Join-Path $dir 'status.json'
    if (-not (Test-Path -LiteralPath $sp -PathType Leaf)) { return $false }
    try { $s = Get-Content -LiteralPath $sp -Raw -Encoding UTF8 | ConvertFrom-Json } catch { return $true }
    if ([string]$s.state -ne 'running') { return $false }
    $age = (Get-Date).ToUniversalTime() - ([datetime]$s.updated_at).ToUniversalTime()
    return ($age.TotalHours -lt 3)
}

$jobsRoot = Join-Path $root 'jobs'
Remove-Inside (Join-Path $root $version)
Remove-Inside (Join-Path $jobsRoot $jobId)

$limit = (Get-Date).AddDays(-$staleDays)
if (Test-Path -LiteralPath $root -PathType Container) {
    foreach ($d in @(Get-ChildItem -LiteralPath $root -Directory -ErrorAction SilentlyContinue)) {
        if ($d.Name -match '^8\.\d{1,5}\.\d{1,5}\.\d{1,5}$' -and $d.LastWriteTime -lt $limit) { Remove-Inside $d.FullName }
    }
}
if (Test-Path -LiteralPath $jobsRoot -PathType Container) {
    foreach ($d in @(Get-ChildItem -LiteralPath $jobsRoot -Directory -ErrorAction SilentlyContinue)) {
        if ($d.Name -match '^[0-9a-f]{32}$' -and $d.LastWriteTime -lt $limit -and -not (Test-Running $d.FullName)) { Remove-Inside $d.FullName }
    }
}
Result 'cleaned'
