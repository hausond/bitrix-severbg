# catalog:onec_bases_verify
# Чтение: факты об общем списке баз 1С на машине. Только Windows PowerShell 5.1; ничего не пишет и не меняет.
# Читает ТОЛЬКО:
#   1) папки conf платформы (две папки установки 1С) и общая папка C:\ProgramData\1C\1CEStart: есть ли папка и файл 1cestart.cfg, его размер, sha256,
#      кодировку по BOM, переводы строк, ИМЕНА ключей и значение ключа CommonInfoBases как есть (значения других
#      ключей не выводятся);
#   2) названия подпапок C:\Program Files\1cv8 и C:\Program Files (x86)\1cv8 (версии платформы, имена как есть);
#   3) наш файл общего списка по пути $P.list_path: есть ли, размер, sha256, кодировка по BOM, читается ли группе Users.
# Профили пользователей не открываются и не перечисляются.
param($P)
$ErrorActionPreference = 'Stop'

$Roots = @(
    [ordered]@{ arch = 'x64'; root = 'C:\Program Files\1cv8'; conf = 'C:\Program Files\1cv8\conf'; versions = $true },
    [ordered]@{ arch = 'x86'; root = 'C:\Program Files (x86)\1cv8'; conf = 'C:\Program Files (x86)\1cv8\conf'; versions = $true },
    # Общая папка, которую читает окно запуска: сюда пишется строка CommonInfoBases.
    [ordered]@{ arch = 'common'; root = 'C:\ProgramData\1C\1CEStart'; conf = 'C:\ProgramData\1C\1CEStart'; versions = $false }
)
$MaxBytes = 1048576
$listPath = [string]$P.list_path

function Get-Sha256([byte[]]$Bytes) {
    $h = [System.Security.Cryptography.SHA256]::Create()
    try { return ([System.BitConverter]::ToString($h.ComputeHash($Bytes))).Replace('-', '').ToLowerInvariant() } finally { $h.Dispose() }
}

function Get-Encoding([byte[]]$Bytes) {
    if ($Bytes.Length -ge 2 -and $Bytes[0] -eq 0xFF -and $Bytes[1] -eq 0xFE) { return 'utf16le_bom' }
    if ($Bytes.Length -ge 2 -and $Bytes[0] -eq 0xFE -and $Bytes[1] -eq 0xFF) { return 'utf16be_bom' }
    if ($Bytes.Length -ge 3 -and $Bytes[0] -eq 0xEF -and $Bytes[1] -eq 0xBB -and $Bytes[2] -eq 0xBF) { return 'utf8_bom' }
    return 'no_bom'
}

function Get-Text([byte[]]$Bytes) {
    switch (Get-Encoding $Bytes) {
        'utf16le_bom' { return [System.Text.Encoding]::Unicode.GetString($Bytes, 2, $Bytes.Length - 2) }
        'utf16be_bom' { return [System.Text.Encoding]::BigEndianUnicode.GetString($Bytes, 2, $Bytes.Length - 2) }
        'utf8_bom' { return [System.Text.Encoding]::UTF8.GetString($Bytes, 3, $Bytes.Length - 3) }
        default { return [System.Text.Encoding]::UTF8.GetString($Bytes) }
    }
}

# Обычный файл не больше предела (ссылки не читаются): байты или $null.
function Read-Plain([string]$Path) {
    try {
        if (-not [System.IO.File]::Exists($Path)) { return $null }
        $fi = New-Object System.IO.FileInfo($Path)
        if ($fi.Length -gt $MaxBytes) { return $null }
        if (($fi.Attributes -band [System.IO.FileAttributes]::ReparsePoint) -ne 0) { return $null }
        return , [System.IO.File]::ReadAllBytes($Path)
    } catch { return $null }
}

function Get-Eol([string]$Text) {
    $crlf = [regex]::Matches($Text, "\r\n").Count
    $lf = [regex]::Matches($Text, "(?<!\r)\n").Count
    if ($crlf -eq 0 -and $lf -eq 0) { return 'none' }
    if ($lf -eq 0) { return 'crlf' }
    if ($crlf -eq 0) { return 'lf' }
    return 'mixed'
}

$confs = New-Object System.Collections.ArrayList
foreach ($r in $Roots) {
    $conf = $r.conf
    $cfg = Join-Path $conf '1cestart.cfg'
    $versions = @()
    try {
        if ($r.versions -and [System.IO.Directory]::Exists($r.root)) {
            foreach ($d in [System.IO.Directory]::GetDirectories($r.root)) {
                $leaf = [System.IO.Path]::GetFileName($d)
                if ($leaf -match '^\d+(\.\d+){2,3}$') { $versions += $leaf }
            }
        }
    } catch { $versions = @() }
    $item = [ordered]@{
        arch = $r.arch; root_exists = [System.IO.Directory]::Exists($r.root); conf_exists = [System.IO.Directory]::Exists($conf)
        platform_versions = @($versions); cfg_exists = $false; cfg_readable = $false; cfg_size = 0; cfg_sha256 = ''
        cfg_encoding = ''; cfg_eol = ''; cfg_keys = @(); common_info_bases = @(); common_info_bases_lines = 0
    }
    if ([System.IO.File]::Exists($cfg)) {
        $item.cfg_exists = $true
        $bytes = Read-Plain $cfg
        if ($null -ne $bytes) {
            $item.cfg_readable = $true
            $item.cfg_size = $bytes.Length
            $item.cfg_sha256 = Get-Sha256 $bytes
            $item.cfg_encoding = Get-Encoding $bytes
            $text = Get-Text $bytes
            $item.cfg_eol = Get-Eol $text
            $keys = New-Object System.Collections.ArrayList
            $values = New-Object System.Collections.ArrayList
            $lines = 0
            foreach ($line in ($text -split "\r?\n")) {
                $t = $line.Trim([char]0xFEFF).Trim()
                $i = $t.IndexOf('=')
                if ($t -eq '' -or $t.StartsWith(';') -or $i -lt 1) { continue }
                $k = $t.Substring(0, $i).Trim()
                if ($k -notmatch '^[A-Za-z][A-Za-z0-9_.]*$') { continue }
                if (-not ($keys | Where-Object { $_ -ieq $k })) { [void]$keys.Add($k) }
                if ($k -ieq 'CommonInfoBases') {
                    $lines++
                    [void]$values.Add($t.Substring($i + 1).Trim())
                }
            }
            $item.cfg_keys = @($keys.ToArray())
            $item.common_info_bases = @($values.ToArray())
            $item.common_info_bases_lines = $lines
        }
    }
    [void]$confs.Add($item)
}

$list = [ordered]@{ exists = $false; readable = $false; size = 0; sha256 = ''; encoding = ''; users_can_read = $false }
if ($listPath -match '^[A-Za-z]:\\' -and [System.IO.File]::Exists($listPath)) {
    $list.exists = $true
    $bytes = Read-Plain $listPath
    if ($null -ne $bytes) {
        $list.readable = $true
        $list.size = $bytes.Length
        $list.sha256 = Get-Sha256 $bytes
        $list.encoding = Get-Encoding $bytes
    }
    try {
        $usersSid = New-Object System.Security.Principal.SecurityIdentifier('S-1-5-32-545')
        $everyone = New-Object System.Security.Principal.SecurityIdentifier('S-1-1-0')
        $auth = New-Object System.Security.Principal.SecurityIdentifier('S-1-5-11')
        foreach ($rule in (Get-Acl -LiteralPath $listPath).GetAccessRules($true, $true, [System.Security.Principal.SecurityIdentifier])) {
            $sid = $rule.IdentityReference
            if ($rule.AccessControlType -eq 'Allow' -and (($rule.FileSystemRights -band [System.Security.AccessControl.FileSystemRights]::ReadData) -ne 0) -and
                ($sid -eq $usersSid -or $sid -eq $everyone -or $sid -eq $auth)) { $list.users_can_read = $true }
        }
    } catch { $list.users_can_read = $false }
}

[ordered]@{ confs = $confs.ToArray(); list = $list }
