<#
.SYNOPSIS
  Копирует рабочую копию в черновик (bitrix-auto-stage) на удалённой машине.
.DESCRIPTION
  Берёт файлы git ls-files -co --exclude-standard (отслеживаемые и новые неигнорируемые), без .git и
  каталогов out/, data/, bin/ на любом уровне, упаковывает в tar и переносит по scp. На удалённой машине
  распаковывает поверх черновика и удаляет файлы прошлой синхронизации, которых больше нет в списке.
  Файлы из deploy/local-files.txt (секреты, конфиги) этим скриптом не переносятся и не удаляются —
  для них deploy/sync-local-files.ps1 -Target stage.
.EXAMPLE
  powershell -ExecutionPolicy Bypass -File deploy/sync-stage.ps1
#>
param([string] $RemoteHost)
. (Join-Path $PSScriptRoot 'remote.ps1')
if (-not $RemoteHost) { $RemoteHost = $DefaultRemoteHost }

$root = Get-RepoRoot
$folder = $RemoteFolders['stage']

Push-Location $root
try {
    $raw = & git -c core.quotepath=false ls-files -co --exclude-standard -z
    if ($LASTEXITCODE -ne 0) { throw 'git ls-files не удался' }
} finally { Pop-Location }
$files = @(($raw -join '') -split "`0" | Where-Object { $_ -ne '' -and $_ -notmatch '(^|/)(\.git|out|data|bin)/' -and (Test-Path -LiteralPath (Join-Path $root $_) -PathType Leaf) } | Sort-Object -Unique)
Write-Host ("файлов: {0}" -f $files.Count)

$tmp = Join-Path ([IO.Path]::GetTempPath()) ("bitrix-auto-stage-" + [guid]::NewGuid().ToString('N'))
New-Item -ItemType Directory -Path $tmp | Out-Null
try {
    $list = Join-Path $tmp 'manifest.txt'
    $tar = Join-Path $tmp 'stage.tar'
    [IO.File]::WriteAllText($list, ($files -join "`n") + "`n", (New-Object Text.UTF8Encoding($false)))
    & "$env:SystemRoot\System32\tar.exe" -c -f $tar -C $root -T $list
    if ($LASTEXITCODE -ne 0) { throw 'tar не удался' }
    Write-Host ("архив: {0:N1} МБ" -f ((Get-Item $tar).Length / 1MB))

    Invoke-Remote -RemoteHost $RemoteHost -Script @"
`$base = Join-Path `$env:USERPROFILE $(ConvertTo-PsLiteral $folder)
New-Item -ItemType Directory -Force -Path (Join-Path `$base '.sync\incoming') | Out-Null
"@
    foreach ($f in @($tar, $list)) {
        & scp -q -o BatchMode=yes -o LogLevel=ERROR $f ("{0}:{1}/.sync/incoming/" -f $RemoteHost, $folder)
        if ($LASTEXITCODE -ne 0) { throw "scp не удался: $f" }
    }

    Invoke-Remote -RemoteHost $RemoteHost -Script @"
`$base = Join-Path `$env:USERPROFILE $(ConvertTo-PsLiteral $folder)
`$sync = Join-Path `$base '.sync'
`$in = Join-Path `$sync 'incoming'
& "`$env:SystemRoot\System32\tar.exe" -x -f (Join-Path `$in 'stage.tar') -C `$base
if (`$LASTEXITCODE -ne 0) { throw 'tar -x не удался' }
`$new = Get-Content -Encoding UTF8 (Join-Path `$in 'manifest.txt') | Where-Object { `$_ -ne '' }
`$oldFile = Join-Path `$sync 'manifest.txt'
`$removed = 0
if (Test-Path `$oldFile) {
    `$keep = @{}; foreach (`$p in `$new) { `$keep[`$p] = 1 }
    foreach (`$p in Get-Content -Encoding UTF8 `$oldFile) {
        if (`$p -ne '' -and -not `$keep.ContainsKey(`$p)) {
            `$full = Join-Path `$base `$p
            if (Test-Path -LiteralPath `$full -PathType Leaf) { Remove-Item -LiteralPath `$full -Force; `$removed++ }
        }
    }
}
Move-Item -Force (Join-Path `$in 'manifest.txt') `$oldFile
Remove-Item -Force (Join-Path `$in 'stage.tar')
"распаковано: {0}, удалено устаревших: {1}" -f `$new.Count, `$removed
"@
} finally {
    Remove-Item -Recurse -Force $tmp
}
