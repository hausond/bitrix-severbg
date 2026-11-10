# catalog:onec_bases_remove
# ЗАПИСЬ (откат): убирает с машины ТОЛЬКО наш общий список баз 1С. Только Windows PowerShell 5.1.
#   1) из строки CommonInfoBases в 1cestart.cfg общей папки C:\ProgramData\1C\1CEStart (и в прежнем месте - conf платформы) убирается наш путь $P.list_path; чужие пути остаются. Строка без
#      остатка удаляется; файл, который создали мы (отметка 1cestart.<arch>.created в backup\) и в котором ничего больше
#      нет, удаляется целиком. Остальное содержимое, кодировка, BOM и переводы строк сохраняются байт в байт;
#   2) удаляется наш файл списка (его копия остаётся в backup\ibases.v8i.last).
# Профили пользователей и личные списки не читаются и не меняются. Результат - один JSON (как у onec_bases_apply).
param($P)
$ErrorActionPreference = 'Stop'

$ConfDirs = @(@{ arch = 'common'; dir = 'C:\ProgramData\1C\1CEStart' })
# Прежнее (ошибочное) место: строку CommonInfoBases в conf платформы окно запуска не читает; наша строка оттуда убирается.
$LegacyDirs = @(@{ arch = 'x64'; dir = 'C:\Program Files\1cv8\conf' }, @{ arch = 'x86'; dir = 'C:\Program Files (x86)\1cv8\conf' })

$listPath = [string]$P.list_path
$utf8 = New-Object System.Text.UTF8Encoding($false)

function Out-Result([string]$Status, $Extra) {
    $r = [ordered]@{ status = $Status; list_sha256 = ''; list_changed = $false; cfg_changed = 0; cfg_ok = 0; confs = 0; users_can_read = $false; verified = $false }
    if ($Extra) { foreach ($k in $Extra.Keys) { $r[$k] = $Extra[$k] } }
    return $r
}

function Get-Sha256([byte[]]$Bytes) {
    $h = [System.Security.Cryptography.SHA256]::Create()
    try { return ([System.BitConverter]::ToString($h.ComputeHash($Bytes))).Replace('-', '').ToLowerInvariant() } finally { $h.Dispose() }
}

function Test-ListPath([string]$Path) {
    if ($Path -cnotmatch '^[A-Za-z]:\\[^"<>|?*;\x00-\x1f]+$' -or $Path.Length -gt 200 -or $Path.Contains('..') -or -not $Path.EndsWith('.v8i', [System.StringComparison]::OrdinalIgnoreCase)) { return $false }
    return $true
}

function Read-Plain([string]$Path) {
    if (-not [System.IO.File]::Exists($Path)) { return $null }
    $fi = New-Object System.IO.FileInfo($Path)
    if ($fi.Length -gt 1048576 -or ($fi.Attributes -band [System.IO.FileAttributes]::ReparsePoint) -ne 0) { throw 'cfg_unreadable' }
    return , [System.IO.File]::ReadAllBytes($Path)
}

function Write-Atomic([string]$Path, [byte[]]$Bytes) {
    $tmp = $Path + '.tmp-' + [guid]::NewGuid().ToString('N')
    try {
        [System.IO.File]::WriteAllBytes($tmp, $Bytes)
        if ([System.IO.File]::Exists($Path)) { [System.IO.File]::Replace($tmp, $Path, [NullString]::Value) } else { [System.IO.File]::Move($tmp, $Path) }
    } finally { if ([System.IO.File]::Exists($tmp)) { [System.IO.File]::Delete($tmp) } }
}

function Split-Paths([string]$Value) {
    $out = @()
    foreach ($raw in ($Value -split ';')) { $v = $raw.Trim().Trim('"'); if ($v -ne '') { $out += $v } }
    return $out
}

function Invoke-Main {
    if (-not (Test-ListPath $listPath)) { return Out-Result 'invalid_params' $null }
    $confs = @()
    foreach ($c in (@($ConfDirs) + @($LegacyDirs))) { if ([System.IO.Directory]::Exists($c.dir)) { $confs += $c } }
    if ($confs.Count -eq 0) { return Out-Result 'no_platform' $null }
    $backup = Join-Path ([System.IO.Path]::GetDirectoryName($listPath)) 'backup'

    # Планируем правки всех cfg заранее: UTF-16 не поддерживается - отказ без изменений.
    $plans = @()
    foreach ($c in $confs) {
        $cfg = Join-Path $c.dir '1cestart.cfg'
        $bytes = Read-Plain $cfg
        if ($null -eq $bytes) { continue }
        if ($bytes.Length -ge 2 -and $bytes[0] -eq 0xFE -and $bytes[1] -eq 0xFF) { return Out-Result 'cfg_unsupported_encoding' @{ confs = $confs.Count } }
        $start = 0
        $bom = @()
        if ($bytes.Length -ge 3 -and $bytes[0] -eq 0xEF -and $bytes[1] -eq 0xBB -and $bytes[2] -eq 0xBF) { $start = 3; $bom = [byte[]]@(0xEF, 0xBB, 0xBF) }
        $enc = $utf8
        if ($bytes.Length -ge 2 -and $bytes[0] -eq 0xFF -and $bytes[1] -eq 0xFE) { $start = 2; $bom = [byte[]]@(0xFF, 0xFE); $enc = [System.Text.Encoding]::Unicode }
        $text = $enc.GetString($bytes, $start, $bytes.Length - $start)
        $out = New-Object System.Text.StringBuilder
        $changed = $false
        $pos = 0
        $kept = 0
        while ($pos -lt $text.Length) {
            $nl = $text.IndexOf([char]10, $pos)
            if ($nl -lt 0) { $end = $text.Length } else { $end = $nl + 1 }
            $raw = $text.Substring($pos, $end - $pos)
            $pos = $end
            $body = $raw.TrimEnd([char]13, [char]10)
            if ($body.Trim([char]0xFEFF) -match '^\s*CommonInfoBases\s*=') {
                $paths = Split-Paths ($body.Substring($body.IndexOf('=') + 1))
                $rest = @($paths | Where-Object { $_ -ine $listPath })
                if ($rest.Count -ne $paths.Count) {
                    $changed = $true
                    if ($rest.Count -gt 0) {
                        $eol = $raw.Substring($body.Length)
                        [void]$out.Append($body.Substring(0, $body.IndexOf('=') + 1) + ($rest -join ';') + $eol)
                        $kept++
                    }
                    continue
                }
            }
            [void]$out.Append($raw)
            if ($body.Trim() -ne '') { $kept++ }
        }
        $created = [System.IO.File]::Exists((Join-Path $backup ('1cestart.' + $c.arch + '.created')))
        $plans += @{ arch = $c.arch; cfg = $cfg; changed = $changed; bom = $bom; enc = $enc; text = $out.ToString(); delete = ($changed -and $created -and $kept -eq 0) }
    }

    $cfgChanged = 0
    foreach ($p in $plans) {
        if (-not $p.changed) { continue }
        if ($p.delete) {
            [System.IO.File]::Delete($p.cfg)
            $marker = Join-Path $backup ('1cestart.' + $p.arch + '.created')
            if ([System.IO.File]::Exists($marker)) { [System.IO.File]::Delete($marker) }
        } else {
            Write-Atomic $p.cfg ([byte[]]($p.bom + [byte[]]$p.enc.GetBytes($p.text)))
        }
        $cfgChanged++
    }

    $listChanged = $false
    $old = Read-Plain $listPath
    if ($null -ne $old) {
        [void][System.IO.Directory]::CreateDirectory($backup)
        Write-Atomic (Join-Path $backup 'ibases.v8i.last') $old
        [System.IO.File]::Delete($listPath)
        $listChanged = $true
    }

    # Самопроверка: нашего пути в cfg и нашего файла больше нет.
    $left = 0
    foreach ($c in $confs) {
        $b = Read-Plain (Join-Path $c.dir '1cestart.cfg')
        if ($null -eq $b) { continue }
        $dec = $utf8
        if ($b.Length -ge 2 -and $b[0] -eq 0xFF -and $b[1] -eq 0xFE) { $dec = [System.Text.Encoding]::Unicode }
        foreach ($line in ($dec.GetString($b) -split "\r?\n")) {
            if ($line.Trim([char]0xFEFF) -match '^\s*CommonInfoBases\s*=' -and @((Split-Paths ($line.Substring($line.IndexOf('=') + 1))) | Where-Object { $_ -ieq $listPath }).Count -gt 0) { $left++ }
        }
    }
    $verified = ($left -eq 0 -and -not [System.IO.File]::Exists($listPath))
    $st = 'ok'
    if (-not $verified) { $st = 'write_failed' }
    elseif (-not $listChanged -and $cfgChanged -eq 0) { $st = 'not_applied' }
    return Out-Result $st @{ list_changed = $listChanged; cfg_changed = $cfgChanged; cfg_ok = $confs.Count - $left; confs = $confs.Count; verified = $verified }
}

Invoke-Main
