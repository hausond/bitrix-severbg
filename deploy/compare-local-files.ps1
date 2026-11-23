<#
.SYNOPSIS
  Сравнивает файлы из deploy/local-files.txt (секреты и конфиги вне git) на этом ПК и на эталоне. Только чтение.
.DESCRIPTION
  Для каждого файла из local-files.txt печатает: путь, sha256 «как есть» и «нормализованный» (локально и на эталоне),
  размеры, время изменения и вердикт:
    same                          — байт в байт одинаковы;
    differs_only_in_line_endings  — отличаются только переводами строк (CRLF и LF), текст тот же;
    differs                       — содержимое разное (на эталоне могли поправить файл руками);
    missing_local / missing_ref   — файла нет здесь / на эталоне; missing_both — необязательного файла нет нигде.
  «Нормализованный» хеш — для текстовых файлов (в первых 8000 байтах нет нулевого байта) после замены CRLF на LF;
  у бинарных он равен хешу «как есть». Хеш считается по байтам файла, строчными шестнадцатеричными цифрами.

  На эталоне скрипт только читает файлы и считает хеши (powershell -EncodedCommand по ssh, как remote.ps1): ничего не
  пишет, не копирует и не запускает служб. Содержимое файлов не открывается и не выводится — только пути, размеры,
  время и хеши. Файл на эталоне с вердиктом differs — правка людей на эталоне: не затирайте её, а разберите (по
  одному файлу, с владельцем).
.EXAMPLE
  powershell -ExecutionPolicy Bypass -File deploy/compare-local-files.ps1
  powershell -ExecutionPolicy Bypass -File deploy/compare-local-files.ps1 -Full      # полные хеши
#>
param(
    [string] $RemoteHost,
    [switch] $Full
)
. (Join-Path $PSScriptRoot 'remote.ps1')
if (-not $RemoteHost) { $RemoteHost = $DefaultRemoteHost }

$root = Get-RepoRoot
$items = @(Read-LocalFileList $root)

# Один и тот же способ хеширования локально и на эталоне: байты файла → sha256 (строчные цифры); для текста — ещё и
# после замены CRLF на LF (через однобайтовую кодировку, чтобы не трогать остальные байты).
function Get-FileFacts([string] $Path) {
    $latin = [Text.Encoding]::GetEncoding(28591)
    $sha = [Security.Cryptography.SHA256]::Create()
    $bytes = [IO.File]::ReadAllBytes($Path)
    $raw = [BitConverter]::ToString($sha.ComputeHash($bytes)).Replace('-', '').ToLower()
    $text = [Array]::IndexOf($bytes, [byte]0, 0, [Math]::Min(8000, $bytes.Length)) -lt 0
    $norm = $raw
    if ($text) {
        $lf = $latin.GetBytes($latin.GetString($bytes).Replace("`r`n", "`n"))
        $norm = [BitConverter]::ToString($sha.ComputeHash($lf)).Replace('-', '').ToLower()
    }
    $item = Get-Item -LiteralPath $Path
    [pscustomobject]@{ Size = $bytes.Length; Modified = $item.LastWriteTimeUtc; Raw = $raw; Norm = $norm; Text = $text }
}

# Тот же расчёт на эталоне: путь от корня репозитория → строка «путь|размер|время|как есть|нормализованный|текст».
$paths = ($items | ForEach-Object { ConvertTo-PsLiteral $_.Path }) -join ','
$remoteScript = @"
`$b = Join-Path `$env:USERPROFILE 'bitrix-auto'
`$l = [Text.Encoding]::GetEncoding(28591)
`$s = [Security.Cryptography.SHA256]::Create()
foreach (`$p in @($paths)) {
    `$f = Join-Path `$b `$p
    if (-not (Test-Path -LiteralPath `$f -PathType Leaf)) { "`$p|missing"; continue }
    `$x = [IO.File]::ReadAllBytes(`$f)
    `$r = [BitConverter]::ToString(`$s.ComputeHash(`$x)).Replace('-', '').ToLower()
    `$t = [Array]::IndexOf(`$x, [byte]0, 0, [Math]::Min(8000, `$x.Length)) -lt 0
    `$n = `$r
    if (`$t) { `$n = [BitConverter]::ToString(`$s.ComputeHash(`$l.GetBytes(`$l.GetString(`$x).Replace("``r``n", "``n")))).Replace('-', '').ToLower() }
    "`$p|`$(`$x.Length)|`$((Get-Item -LiteralPath `$f).LastWriteTimeUtc.ToString('o'))|`$r|`$n|`$([int]`$t)"
}
"@
$remote = @{}
foreach ($line in (Invoke-RemoteOutput -RemoteHost $RemoteHost -Script $remoteScript)) {
    $f = $line.Split('|')
    if ($f.Count -eq 2 -and $f[1] -eq 'missing') { $remote[$f[0]] = $null; continue }
    if ($f.Count -ne 6) { throw "неожиданный ответ эталона: $($f.Count) полей" }
    $remote[$f[0]] = [pscustomobject]@{ Size = [int64]$f[1]; Modified = [datetime]::Parse($f[2]).ToUniversalTime(); Raw = $f[3]; Norm = $f[4]; Text = ($f[5] -eq '1') }
}

function Short([string] $Hash) { if (-not $Hash) { return '-' } if ($Full) { return $Hash } return $Hash.Substring(0, 12) }
function Stamp($Time) { if ($null -eq $Time) { return '-' } return ([datetime]$Time).ToString('yyyy-MM-dd HH:mm:ss') }

$rows = @()
foreach ($it in $items) {
    $localPath = Join-Path $root $it.Path
    $loc = $null
    if (Test-Path -LiteralPath $localPath -PathType Leaf) { $loc = Get-FileFacts $localPath }
    $ref = $remote[$it.Path]
    $verdict =
        if ($null -eq $loc -and $null -eq $ref) { 'missing_both' }
        elseif ($null -eq $loc) { 'missing_local' }
        elseif ($null -eq $ref) { 'missing_ref' }
        elseif ($loc.Raw -eq $ref.Raw) { 'same' }
        elseif ($loc.Text -and $ref.Text -and $loc.Norm -eq $ref.Norm) { 'differs_only_in_line_endings' }
        else { 'differs' }
    $rows += [pscustomobject]@{
        Path = $it.Path; Optional = $it.Optional; Verdict = $verdict
        LocalRaw = if ($loc) { $loc.Raw } else { '' }; LocalNorm = if ($loc) { $loc.Norm } else { '' }
        RefRaw = if ($ref) { $ref.Raw } else { '' }; RefNorm = if ($ref) { $ref.Norm } else { '' }
        LocalSize = if ($loc) { $loc.Size } else { $null }; RefSize = if ($ref) { $ref.Size } else { $null }
        LocalTime = if ($loc) { $loc.Modified } else { $null }; RefTime = if ($ref) { $ref.Modified } else { $null }
    }
}

foreach ($r in $rows) {
    Write-Host ("{0}{1}" -f $r.Path, $(if ($r.Optional) { '  (необязательный)' } else { '' }))
    Write-Host ("    вердикт: {0}" -f $r.Verdict)
    Write-Host ("    здесь:   как есть {0}  норм. {1}  {2} байт  изменён {3} UTC" -f (Short $r.LocalRaw), (Short $r.LocalNorm), $(if ($null -ne $r.LocalSize) { $r.LocalSize } else { '-' }), (Stamp $r.LocalTime))
    Write-Host ("    эталон:  как есть {0}  норм. {1}  {2} байт  изменён {3} UTC" -f (Short $r.RefRaw), (Short $r.RefNorm), $(if ($null -ne $r.RefSize) { $r.RefSize } else { '-' }), (Stamp $r.RefTime))
}
Write-Host ''
$rows | Group-Object Verdict | Sort-Object Name | ForEach-Object { Write-Host ("{0,-30} {1}" -f $_.Name, $_.Count) }
if (@($rows | Where-Object { $_.Verdict -in 'differs', 'differs_only_in_line_endings' }).Count -gt 0) {
    Write-Host ''
    Write-Host 'Есть расхождения: перед sync-local-files.ps1 не заливайте файлы с вердиктом differs без разбора с владельцем.'
}
