# catalog:onec_bases_collect
# Чтение: списки баз 1С, прописанные на машине. Только Windows PowerShell 5.1; ничего не пишет и не меняет.
# Читает ТОЛЬКО:
#   1) общий список: строки CommonInfoBases в 1cestart.cfg (C:\ProgramData\1C\1CEStart и, для прежних записей, две папки conf установки 1С) и указанные там локальные
#      файлы .v8i (сетевые и относительные пути пропускаются: в результат попадает только их число);
#   2) личный список ibases.v8i строго по пути <профиль>\AppData\Roaming\1C\1CEStart\ibases.v8i для профилей в
#      C:\Users, кроме системных. Больше в профилях ничего не читается, не перечисляется и не открывается.
# Из записей берётся белый список ключей; остальное (в том числе логины и пароли в параметрах подключения)
# отбрасывается здесь же, в результат идёт только число отброшенных. Имена профилей Windows в результат не попадают.
param($P)
$ErrorActionPreference = 'Stop'

# Единственные места, откуда скрипт читает файлы.
$CfgFiles = @('C:\ProgramData\1C\1CEStart\1cestart.cfg', 'C:\Program Files\1cv8\conf\1cestart.cfg', 'C:\Program Files (x86)\1cv8\conf\1cestart.cfg')
$ProfilesRoot = 'C:\Users'
$UserListRelPath = 'AppData\Roaming\1C\1CEStart\ibases.v8i'
$SystemProfiles = @('Default', 'Default User', 'Public', 'All Users', 'defaultuser0', 'WDAGUtilityAccount')

$MaxFileBytes = 1048576
$MaxEntriesPerFile = 500
$MaxEntriesTotal = 6000

$script:dropped = 0
$script:total = 0
$bases = New-Object System.Collections.ArrayList

# Содержимое файла как текст: UTF-8 с BOM и без, UTF-16 LE (по BOM). Нет файла, ссылка, больше предела — $null.
function Read-TextFile([string]$Path) {
    try {
        if (-not [System.IO.File]::Exists($Path)) { return $null }
        $fi = New-Object System.IO.FileInfo($Path)
        if ($fi.Length -gt $MaxFileBytes) { return $null }
        if (($fi.Attributes -band [System.IO.FileAttributes]::ReparsePoint) -ne 0) { return $null }
        $bytes = [System.IO.File]::ReadAllBytes($Path)
    } catch { return $null }
    if ($bytes.Length -ge 2 -and $bytes[0] -eq 0xFF -and $bytes[1] -eq 0xFE) {
        return [System.Text.Encoding]::Unicode.GetString($bytes, 2, $bytes.Length - 2)
    }
    if ($bytes.Length -ge 3 -and $bytes[0] -eq 0xEF -and $bytes[1] -eq 0xBB -and $bytes[2] -eq 0xBF) {
        return [System.Text.Encoding]::UTF8.GetString($bytes, 3, $bytes.Length - 3)
    }
    return [System.Text.Encoding]::UTF8.GetString($bytes)
}

# Параметры Connect: остаются только Srvr, Ref, File, ws; прочее отбрасывается, считается только число.
function Read-Connect([string]$Text) {
    $r = @{ srvr = ''; ref = ''; file = ''; ws = '' }
    $pairs = [regex]::Matches($Text, '(?<k>[A-Za-z][A-Za-z0-9_]*)\s*=\s*(?:"(?<v>(?:[^"]|"")*)"|(?<v2>[^;]*))\s*;?')
    foreach ($m in $pairs) {
        $key = $m.Groups['k'].Value.ToLowerInvariant()
        $val = if ($m.Groups['v'].Success) { $m.Groups['v'].Value.Replace('""', '"') } else { $m.Groups['v2'].Value.Trim() }
        if ($r.ContainsKey($key)) { $r[$key] = $val } else { $script:dropped++ }
    }
    return $r
}

function Add-Entry($Entry, [string]$Source, [ref]$Count) {
    if ($null -eq $Entry -or $Count.Value -ge $MaxEntriesPerFile -or $script:total -ge $MaxEntriesTotal) { return }
    $c = Read-Connect $Entry.connect
    if ($Entry.name -eq '' -and $c.srvr -eq '' -and $c.ref -eq '' -and $c.file -eq '' -and $c.ws -eq '') { return }
    $order = 0
    [void][int]::TryParse($Entry.order, [ref]$order)
    [void]$bases.Add([ordered]@{
        source = $Source; name = $Entry.name; srvr = $c.srvr; ref = $c.ref; file = $c.file; ws = $c.ws
        folder = $Entry.folder; guid = $Entry.guid; order_in_list = $order; app = $Entry.app; version = $Entry.version
    })
    $Count.Value++
    $script:total++
}

# Файл списка баз (.v8i): секции [Название], ключи — по белому списку. Остальные ключи игнорируются.
function Read-InfoBaseList([string]$Text, [string]$Source) {
    $known = @('connect', 'id', 'folder', 'orderinlist', 'orderintree', 'external', 'app', 'version', 'apparch', 'clientconnectionspeed', 'wa', 'wsa')
    $count = 0
    $cur = $null
    foreach ($line in ($Text -split "\r?\n")) {
        $t = $line.Trim([char]0xFEFF).Trim()
        if ($t -eq '') { continue }
        if ($t -match '^\[(.*)\]$') {
            Add-Entry $cur $Source ([ref]$count)
            $cur = @{ name = $Matches[1].Trim(); connect = ''; guid = ''; folder = ''; order = ''; app = ''; version = '' }
            continue
        }
        if ($t.StartsWith('[')) {
            # Битый заголовок секции: запись до него завершается, строки после него никому не принадлежат.
            Add-Entry $cur $Source ([ref]$count)
            $cur = $null
            continue
        }
        if ($null -eq $cur) { continue }
        $i = $t.IndexOf('=')
        if ($i -lt 1) { continue }
        $key = $t.Substring(0, $i).Trim().ToLowerInvariant()
        $val = $t.Substring($i + 1).Trim()
        switch ($key) {
            'connect' { $cur.connect = $val }
            'id' { $cur.guid = $val }
            'folder' { $cur.folder = $val }
            'orderinlist' { $cur.order = $val }
            'app' { $cur.app = $val }
            'version' { $cur.version = $val }
            default {
                if ($known -notcontains $key -and $key -match 'usr|pwd|pass|login|user|secret|token|hash') { $script:dropped++ }
            }
        }
    }
    Add-Entry $cur $Source ([ref]$count)
}

$commonPaths = New-Object System.Collections.ArrayList
$unsupported = 0
foreach ($cfg in $CfgFiles) {
    $text = Read-TextFile $cfg
    if ($null -eq $text) { continue }
    foreach ($line in ($text -split "\r?\n")) {
        if ($line.Trim([char]0xFEFF).Trim() -notmatch '^CommonInfoBases\s*=\s*(.*)$') { continue }
        foreach ($raw in ($Matches[1] -split ';')) {
            $v = $raw.Trim().Trim('"')
            if ($v -eq '') { continue }
            if ($v -match '^[A-Za-z]:\\' -and $v.EndsWith('.v8i', [System.StringComparison]::OrdinalIgnoreCase)) {
                if (-not ($commonPaths | Where-Object { $_ -ieq $v })) { [void]$commonPaths.Add($v) }
            } else { $unsupported++ }
        }
    }
}

$commonFound = 0
foreach ($path in $commonPaths) {
    $text = Read-TextFile $path
    if ($null -eq $text) { continue }
    $commonFound++
    Read-InfoBaseList $text 'common'
}

$profilesWithList = 0
$dirs = @()
try { $dirs = [System.IO.Directory]::GetDirectories($ProfilesRoot) } catch { $dirs = @() }
foreach ($d in $dirs) {
    $leaf = [System.IO.Path]::GetFileName($d)
    if ($SystemProfiles -contains $leaf -or $leaf.EndsWith('$')) { continue }
    $di = New-Object System.IO.DirectoryInfo($d)
    if (($di.Attributes -band [System.IO.FileAttributes]::ReparsePoint) -ne 0) { continue }
    $text = Read-TextFile ([System.IO.Path]::Combine($d, $UserListRelPath))
    if ($null -eq $text) { continue }
    $profilesWithList++
    Read-InfoBaseList $text 'user'
}

[ordered]@{
    bases = $bases.ToArray()
    user_profiles_with_list = $profilesWithList
    common_lists_found = $commonFound
    unsupported_common_paths = $unsupported
    dropped_sensitive_keys = $script:dropped
}
