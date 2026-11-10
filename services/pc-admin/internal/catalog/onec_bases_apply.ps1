# catalog:onec_bases_apply
# ЗАПИСЬ: общий список баз 1С на машине. Только Windows PowerShell 5.1. Пишет ТОЛЬКО:
#   1) файл общего списка по пути $P.list_path (временный файл рядом, затем замена) и его резервную копию
#      ibases.v8i.prev в каталоге backup\ рядом с ним (одна копия предыдущего файла);
#   2) строку CommonInfoBases в 1cestart.cfg общей папки C:\ProgramData\1C\1CEStart (её читает окно запуска): правится только эта строка,
#      остальное содержимое, кодировка, BOM и переводы строк сохраняются байт в байт; оригинал файла один раз
#      копируется в backup\ (1cestart.<arch>.cfg.orig), файл, созданный нами, помечается 1cestart.<arch>.created.
# Наша строка из прежнего места (conf платформы) убирается, чужое там не трогается.
# Чужой CommonInfoBases не перезаписывается (common_list_conflict). Профили пользователей не читаются и не меняются.
# Значения баз проходят повторную проверку здесь; параметры приходят JSON-ом, в текст скрипта не подставляются.
# Файл списка скрипт строит сам из проверенных значений и сверяет sha256 с ожидаемым от сервиса (content_mismatch).
# Результат - один JSON: status, list_sha256, list_changed, cfg_changed, cfg_ok, confs, users_can_read, verified.
param($P)
$ErrorActionPreference = 'Stop'

$ConfDirs = @(@{ arch = 'common'; dir = 'C:\ProgramData\1C\1CEStart' })
# Прежнее (ошибочное) место: строку CommonInfoBases в conf платформы окно запуска не читает; наша строка оттуда убирается.
$LegacyDirs = @(@{ arch = 'x64'; dir = 'C:\Program Files\1cv8\conf' }, @{ arch = 'x86'; dir = 'C:\Program Files (x86)\1cv8\conf' })

$listPath = [string]$P.list_path
$expected = ([string]$P.expected_sha256).ToLowerInvariant()
$utf8 = New-Object System.Text.UTF8Encoding($false)
$crlf = [string][char]13 + [string][char]10

function Out-Result([string]$Status, $Extra) {
    $r = [ordered]@{ status = $Status; list_sha256 = ''; list_changed = $false; cfg_changed = 0; cfg_ok = 0; confs = 0; users_can_read = $false; verified = $false }
    if ($Extra) { foreach ($k in $Extra.Keys) { $r[$k] = $Extra[$k] } }
    return $r
}

function Get-Sha256([byte[]]$Bytes) {
    $h = [System.Security.Cryptography.SHA256]::Create()
    try { return ([System.BitConverter]::ToString($h.ComputeHash($Bytes))).Replace('-', '').ToLowerInvariant() } finally { $h.Dispose() }
}

function Test-Text([string]$V, [int]$Max, [bool]$AllowEmpty) {
    if ($V -eq '') { return $AllowEmpty }
    if ($V.Length -gt $Max -or $V -ne $V.Trim()) { return $false }
    foreach ($ch in $V.ToCharArray()) {
        $c = [int]$ch
        if ($c -lt 32 -or $c -eq 127 -or $ch -eq '"' -or $ch -eq ';' -or $ch -eq '[' -or $ch -eq ']' -or $c -eq 0xA0 -or $c -eq 0x2028 -or $c -eq 0x2029) { return $false }
    }
    return $true
}

function Test-Base($B) {
    if (-not (Test-Text ([string]$B.name) 100 $false)) { return $false }
    if (-not (Test-Text ([string]$B.folder) 100 $true)) { return $false }
    if (([string]$B.srvr) -cnotmatch '^[A-Za-z0-9.-]+(:[0-9]{1,5})?(,[A-Za-z0-9.-]+(:[0-9]{1,5})?)*$' -or ([string]$B.srvr).Length -gt 200) { return $false }
    $ref = [string]$B.ref
    if ($ref -eq '' -or $ref.Length -gt 100 -or $ref -ne $ref.Trim() -or $ref -cnotmatch '^[0-9A-Za-z_. \-\u00C0-\u024F\u0400-\u04FF]+$') { return $false }
    if (([string]$B.guid) -cnotmatch '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$') { return $false }
    $o = 0
    if (-not [int]::TryParse([string]$B.order, [ref]$o) -or $o -lt 0 -or $o -gt 100000) { return $false }
    return $true
}

# Путь файла списка: абсолютный локальный, без «..», «;», кавычек и управляющих, расширение .v8i.
function Test-ListPath([string]$Path) {
    if ($Path -cnotmatch '^[A-Za-z]:\\[^"<>|?*;\x00-\x1f]+$' -or $Path.Length -gt 200 -or $Path.Contains('..') -or -not $Path.EndsWith('.v8i', [System.StringComparison]::OrdinalIgnoreCase)) { return $false }
    return $true
}

function Get-Bom([byte[]]$B) {
    if ($B.Length -ge 2 -and $B[0] -eq 0xFF -and $B[1] -eq 0xFE) { return 'utf16le' }
    if ($B.Length -ge 2 -and $B[0] -eq 0xFE -and $B[1] -eq 0xFF) { return 'utf16be' }
    if ($B.Length -ge 3 -and $B[0] -eq 0xEF -and $B[1] -eq 0xBB -and $B[2] -eq 0xBF) { return 'utf8_bom' }
    return 'none'
}

function Read-Plain([string]$Path) {
    if (-not [System.IO.File]::Exists($Path)) { return $null }
    $fi = New-Object System.IO.FileInfo($Path)
    if ($fi.Length -gt 1048576 -or ($fi.Attributes -band [System.IO.FileAttributes]::ReparsePoint) -ne 0) { throw 'cfg_unreadable' }
    return , [System.IO.File]::ReadAllBytes($Path)
}

# Атомарная запись: временный файл рядом, затем замена (или перемещение, если файла нет).
function Write-Atomic([string]$Path, [byte[]]$Bytes) {
    $tmp = $Path + '.tmp-' + [guid]::NewGuid().ToString('N')
    try {
        [System.IO.File]::WriteAllBytes($tmp, $Bytes)
        if ([System.IO.File]::Exists($Path)) { [System.IO.File]::Replace($tmp, $Path, [NullString]::Value) } else { [System.IO.File]::Move($tmp, $Path) }
    } finally { if ([System.IO.File]::Exists($tmp)) { [System.IO.File]::Delete($tmp) } }
}

# Разбор 1cestart.cfg по байтам: индексы строк CommonInfoBases. Кодировка UTF-8 (с BOM или без) и UTF-16 LE с BOM (так пишет сама 1С); UTF-16 BE не поддерживается.
function Get-CfgInfo([byte[]]$Bytes) {
    $bom = Get-Bom $Bytes
    $start = 0
    if ($bom -eq 'utf8_bom') { $start = 3 }
    $enc = $utf8
    if ($bom -eq 'utf16le' -or $bom -eq 'utf16be') {
        $start = 2
        $enc = New-Object System.Text.UnicodeEncoding(($bom -eq 'utf16be'), $false)
    }
    $text = $enc.GetString($Bytes, $start, $Bytes.Length - $start)
    $lines = New-Object System.Collections.ArrayList
    $pos = 0
    while ($pos -lt $text.Length) {
        $nl = $text.IndexOf([char]10, $pos)
        if ($nl -lt 0) { $end = $text.Length; $next = $text.Length } else { $end = $nl + 1; $next = $nl + 1 }
        $raw = $text.Substring($pos, $end - $pos)
        $body = $raw.TrimEnd([char]13, [char]10)
        [void]$lines.Add(@{ raw = $raw; body = $body; common = ($body.Trim([char]0xFEFF) -match '^\s*CommonInfoBases\s*=') })
        $pos = $next
    }
    return @{ bom = $bom; start = $start; text = $text; lines = $lines; enc = $enc }
}

function Split-Paths([string]$Value) {
    $out = @()
    foreach ($raw in ($Value -split ';')) { $v = $raw.Trim().Trim('"'); if ($v -ne '') { $out += $v } }
    return $out
}

function Get-Eol($Info) {
    foreach ($l in $Info.lines) { if ($l.raw.EndsWith("`r`n")) { return "`r`n" } elseif ($l.raw.EndsWith("`n")) { return "`n" } }
    return $crlf
}

function Test-UsersRead([string]$Path) {
    try {
        $usersSid = New-Object System.Security.Principal.SecurityIdentifier('S-1-5-32-545')
        $everyone = New-Object System.Security.Principal.SecurityIdentifier('S-1-1-0')
        foreach ($rule in (Get-Acl -LiteralPath $Path).GetAccessRules($true, $true, [System.Security.Principal.SecurityIdentifier])) {
            if ($rule.AccessControlType -eq 'Allow' -and (($rule.FileSystemRights -band [System.Security.AccessControl.FileSystemRights]::ReadData) -ne 0) -and ($rule.IdentityReference -eq $usersSid -or $rule.IdentityReference -eq $everyone)) { return $true }
        }
    } catch { return $false }
    return $false
}

# Убирает наш путь из CommonInfoBases в 1cestart.cfg прежнего места; чужие пути, остальное содержимое и кодировка сохраняются.
# Файл, созданный нами (отметка в backup\) и ставший пустым, удаляется. Любая неудача здесь не мешает основному делу.
function Remove-OurPath([string]$Cfg, [string]$Arch, [string]$Backup) {
    try {
        $bytes = Read-Plain $Cfg
        if ($null -eq $bytes) { return $false }
        $info = Get-CfgInfo $bytes
        if ($info.bom -eq 'utf16be') { return $false }
        $out = New-Object System.Text.StringBuilder
        $changed = $false
        $kept = 0
        foreach ($l in $info.lines) {
            if ($l.common) {
                $paths = Split-Paths ($l.body.Substring($l.body.IndexOf('=') + 1))
                $rest = @($paths | Where-Object { $_ -ine $listPath })
                if ($rest.Count -ne $paths.Count) {
                    $changed = $true
                    if ($rest.Count -gt 0) {
                        [void]$out.Append($l.body.Substring(0, $l.body.IndexOf('=') + 1) + ($rest -join ';') + $l.raw.Substring($l.body.Length))
                        $kept++
                    }
                    continue
                }
            }
            [void]$out.Append($l.raw)
            if ($l.body.Trim() -ne '') { $kept++ }
        }
        if (-not $changed) { return $false }
        $marker = Join-Path $Backup ('1cestart.' + $Arch + '.created')
        if ($kept -eq 0 -and [System.IO.File]::Exists($marker)) {
            [System.IO.File]::Delete($Cfg)
            [System.IO.File]::Delete($marker)
        } else {
            $bom = [byte[]]@()
            if ($info.bom -eq 'utf8_bom') { $bom = [byte[]]@(0xEF, 0xBB, 0xBF) } elseif ($info.bom -eq 'utf16le') { $bom = [byte[]]@(0xFF, 0xFE) }
            Write-Atomic $Cfg ([byte[]]($bom + [byte[]]$info.enc.GetBytes($out.ToString())))
        }
        return $true
    } catch { return $false }
}

function Invoke-Main {
    if (-not (Test-ListPath $listPath)) { return Out-Result 'invalid_params' $null }
    if ($expected -cnotmatch '^[0-9a-f]{64}$') { return Out-Result 'invalid_params' $null }
    $bases = @($P.bases)
    if ($bases.Count -lt 1 -or $bases.Count -gt 50) { return Out-Result 'invalid_params' $null }
    foreach ($b in $bases) { if (-not (Test-Base $b)) { return Out-Result 'invalid_params' $null } }

    # Файл строим сами из проверенных значений и сверяем с ожидаемым хэшем сервиса.
    $sb = New-Object System.Text.StringBuilder
    $first = $true
    foreach ($b in $bases) {
        if (-not $first) { [void]$sb.Append($crlf) }
        $first = $false
        [void]$sb.Append('[' + [string]$b.name + ']' + $crlf)
        [void]$sb.Append('Connect=Srvr="' + [string]$b.srvr + '";Ref="' + [string]$b.ref + '";' + $crlf)
        [void]$sb.Append('ID=' + [string]$b.guid + $crlf)
        [void]$sb.Append('OrderInList=' + ([int]$b.order).ToString([System.Globalization.CultureInfo]::InvariantCulture) + $crlf)
        if ([string]$b.folder -ne '') { [void]$sb.Append('Folder=' + [string]$b.folder + $crlf) }
    }
    $content = [byte[]](@(0xEF, 0xBB, 0xBF) + [byte[]]$utf8.GetBytes($sb.ToString()))
    if ((Get-Sha256 $content) -cne $expected) { return Out-Result 'content_mismatch' $null }

    $confs = @()
    foreach ($c in $ConfDirs) { if ([System.IO.Directory]::Exists($c.dir)) { $confs += $c } }
    if ($confs.Count -eq 0) { return Out-Result 'no_platform' $null }

    # Сначала проверяем все cfg (ничего не пишем): конфликт или неподдерживаемая кодировка - отказ без изменений.
    $plans = @()
    foreach ($c in $confs) {
        $cfg = Join-Path $c.dir '1cestart.cfg'
        $bytes = Read-Plain $cfg
        $plan = @{ arch = $c.arch; cfg = $cfg; bytes = $bytes; action = 'none'; new = $null }
        if ($null -eq $bytes) {
            $plan.action = 'create'
        } else {
            $info = Get-CfgInfo $bytes
            if ($info.bom -eq 'utf16be') { return Out-Result 'cfg_unsupported_encoding' @{ confs = $confs.Count } }
            $commons = @($info.lines | Where-Object { $_.common })
            if ($commons.Count -eq 0) {
                $plan.action = 'append'
                $plan.info = $info
            } else {
                $ours = $false
                $foreign = $false
                foreach ($l in $commons) {
                    $val = $l.body.Substring($l.body.IndexOf('=') + 1)
                    $paths = Split-Paths $val
                    if (@($paths | Where-Object { $_ -ieq $listPath }).Count -gt 0) { $ours = $true } else { $foreign = $true }
                }
                if ($ours -and -not $foreign -and $commons.Count -eq 1) { $plan.action = 'none' } else { return Out-Result 'common_list_conflict' @{ confs = $confs.Count } }
            }
        }
        $plans += $plan
    }

    $dir = [System.IO.Path]::GetDirectoryName($listPath)
    $backup = Join-Path $dir 'backup'
    [void][System.IO.Directory]::CreateDirectory($backup)

    # Файл списка: резервная копия предыдущего (если он отличается), затем атомарная запись.
    $listChanged = $false
    $old = Read-Plain $listPath
    if ($null -eq $old -or (Get-Sha256 $old) -cne $expected) {
        if ($null -ne $old) { Write-Atomic (Join-Path $backup 'ibases.v8i.prev') $old }
        Write-Atomic $listPath $content
        $listChanged = $true
    }
    if (-not (Test-UsersRead $listPath)) {
        & icacls.exe $listPath /grant '*S-1-5-32-545:(R)' | Out-Null
    }

    $cfgChanged = 0
    foreach ($plan in $plans) {
        if ($plan.action -eq 'none') { continue }
        $line = 'CommonInfoBases=' + $listPath
        if ($plan.action -eq 'create') {
            $new = [byte[]](@(0xFF, 0xFE) + [byte[]][System.Text.Encoding]::Unicode.GetBytes($line + $crlf))
            [System.IO.File]::WriteAllBytes((Join-Path $backup ('1cestart.' + $plan.arch + '.created')), [byte[]]@())
        } else {
            $orig = Join-Path $backup ('1cestart.' + $plan.arch + '.cfg.orig')
            if (-not [System.IO.File]::Exists($orig)) { [System.IO.File]::WriteAllBytes($orig, $plan.bytes) }
            $eol = Get-Eol $plan.info
            $enc = $plan.info.enc
            $tail = [byte[]]@()
            if ($plan.info.text.Length -gt 0 -and -not $plan.info.text.EndsWith("`n")) { $tail = [byte[]]$enc.GetBytes($eol) }
            $new = [byte[]]($plan.bytes + $tail + [byte[]]$enc.GetBytes($line + $eol))
        }
        Write-Atomic $plan.cfg $new
        $cfgChanged++
    }

    foreach ($c in $LegacyDirs) {
        if ([System.IO.Directory]::Exists($c.dir) -and (Remove-OurPath (Join-Path $c.dir '1cestart.cfg') $c.arch $backup)) { $cfgChanged++ }
    }

    # Самопроверка: хэш файла списка и значение параметра в общей папке 1cestart.cfg.
    $final = Read-Plain $listPath
    $cfgOk = 0
    foreach ($c in $confs) {
        $b = Read-Plain (Join-Path $c.dir '1cestart.cfg')
        if ($null -eq $b) { continue }
        $info = Get-CfgInfo $b
        foreach ($l in @($info.lines | Where-Object { $_.common })) {
            if (@((Split-Paths ($l.body.Substring($l.body.IndexOf('=') + 1))) | Where-Object { $_ -ieq $listPath }).Count -gt 0) { $cfgOk++; break }
        }
    }
    $sha = ''
    if ($null -ne $final) { $sha = Get-Sha256 $final }
    $readable = Test-UsersRead $listPath
    $verified = ($sha -ceq $expected -and $cfgOk -eq $confs.Count -and $readable)
    $st = 'ok'
    if (-not $verified) { $st = 'write_failed' }
    return Out-Result $st @{ list_sha256 = $sha; list_changed = $listChanged; cfg_changed = $cfgChanged; cfg_ok = $cfgOk; confs = $confs.Count; users_can_read = $readable; verified = $verified }
}

Invoke-Main
