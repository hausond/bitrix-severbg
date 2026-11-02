<#
.SYNOPSIS
  Переносит файлы из deploy/local-files.txt (секреты и конфиги вне git) на удалённую машину.
.DESCRIPTION
  Копирует по scp в папку эталона (ref) или черновика (stage) под профилем пользователя удалённой
  машины, затем оставляет на каждом файле права только у этого пользователя. Содержимое файлов не
  читается и не выводится: печатаются только пути и размеры.
.EXAMPLE
  powershell -ExecutionPolicy Bypass -File deploy/sync-local-files.ps1 -Target stage
#>
param(
    [Parameter(Mandatory)] [ValidateSet('ref', 'stage')] [string] $Target,
    [string] $RemoteHost
)
. (Join-Path $PSScriptRoot 'remote.ps1')
if (-not $RemoteHost) { $RemoteHost = $DefaultRemoteHost }

$root = Get-RepoRoot
$folder = $RemoteFolders[$Target]
$files = @()
$missing = @()
foreach ($item in Read-LocalFileList $root) {
    $local = Join-Path $root $item.Path
    if (Test-Path -LiteralPath $local -PathType Leaf) {
        $files += [pscustomobject]@{ Path = $item.Path; Size = (Get-Item -LiteralPath $local).Length }
    } elseif ($item.Optional) {
        Write-Host ("пропуск (необязательный, нет локально): {0}" -f $item.Path)
    } else {
        $missing += $item.Path
    }
}
if ($missing.Count -gt 0) { throw ("нет обязательных файлов: " + ($missing -join ', ')) }

# Каталоги назначения: папку цели создаёт только этот скрипт или sync-stage.ps1/release.ps1.
$dirs = ($files | ForEach-Object { Split-Path $_.Path -Parent } | Sort-Object -Unique | ForEach-Object { ConvertTo-PsLiteral $_ }) -join ','
Invoke-Remote -RemoteHost $RemoteHost -Script @"
`$base = Join-Path `$env:USERPROFILE $(ConvertTo-PsLiteral $folder)
if (-not (Test-Path `$base)) { throw "нет папки `$base" }
foreach (`$d in @($dirs)) { New-Item -ItemType Directory -Force -Path (Join-Path `$base `$d) | Out-Null }
"@

foreach ($f in $files) {
    & scp -q -o BatchMode=yes -o LogLevel=ERROR (Join-Path $root $f.Path) ("{0}:{1}/{2}" -f $RemoteHost, $folder, $f.Path)
    if ($LASTEXITCODE -ne 0) { throw "scp не удался: $($f.Path)" }
    Write-Host ("{0,-40} {1,8} байт -> {2}:{3}" -f $f.Path, $f.Size, $Target, $folder)
}

# Права: наследование снято, полный доступ только у пользователя, он же владелец.
$paths = ($files | ForEach-Object { ConvertTo-PsLiteral $_.Path }) -join ','
Invoke-Remote -RemoteHost $RemoteHost -Script @"
`$base = Join-Path `$env:USERPROFILE $(ConvertTo-PsLiteral $folder)
`$user = "`$env:COMPUTERNAME\`$env:USERNAME"
foreach (`$p in @($paths)) {
    `$full = Join-Path `$base `$p
    icacls `$full /inheritance:r /grant:r "`${user}:F" | Out-Null
    if (`$LASTEXITCODE -ne 0) { throw "icacls: `$p" }
    icacls `$full /setowner `$user | Out-Null
    `$acl = (Get-Acl `$full).Access | ForEach-Object { `$_.IdentityReference.Value }
    "права {0}: {1}" -f `$p, (`$acl -join ', ')
}
"@
