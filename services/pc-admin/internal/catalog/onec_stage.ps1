# catalog:onec_stage
# Запись: скопировать дистрибутив платформы 1С с обменки в каталог подготовки на машине и сверить sha256 каждого файла.
# Только Windows PowerShell 5.1. Параметры приходят отдельно (аргумент $P), в текст скрипта не подставляются.
# Учётная запись обменки (только чтение) подключается на время копирования командлетом New-SmbMapping с
# -Persistent $false и снимается в finally; в вывод и ошибки она не попадает - скрипт отдаёт только код статуса.
# Копируются только файлы из списка (манифест сервиса); повтор безопасен: файл с совпавшими размером и хэшем
# пропускается. Результат - {status, detail, copied, skipped}: staged | hash_mismatch | smb_auth_failed |
# smb_credentials_conflict | smb_unreachable | unsupported_os | disk_space | failed.
param($P)
$ErrorActionPreference = 'Stop'

function Result([string] $status, [string] $detail = '', [int] $copied = 0, [int] $skipped = 0) {
    return [ordered]@{ status = $status; detail = $detail; copied = $copied; skipped = $skipped }
}

# Код системной ошибки Windows из ошибки New-SmbMapping: сначала FullyQualifiedErrorId («Windows System Error N»),
# затем HRESULT вида 0x8007NNNN. 0 - не удалось определить.
function Get-Win32Code($err) {
    $m = [regex]::Match([string]$err.FullyQualifiedErrorId, 'Windows System Error (\d+)')
    if ($m.Success) { return [int]$m.Groups[1].Value }
    $ex = $err.Exception
    while ($null -ne $ex) {
        $hr = [int64]$ex.HResult -band 0xFFFFFFFF
        if (($hr -shr 16) -eq 0x8007) { return [int]($hr -band 0xFFFF) }
        $ex = $ex.InnerException
    }
    return 0
}

function Get-SmbFailStatus($err) {
    $code = Get-Win32Code $err
    if ($code -eq 1219) { return 'smb_credentials_conflict' }
    if (@(5, 86, 1326, 1327, 1328, 1329, 1330, 1331, 1385, 1909) -contains $code) { return 'smb_auth_failed' }
    if (@(53, 64, 67, 121, 1225, 1231, 1232) -contains $code) { return 'smb_unreachable' }
    return 'stage_failed'
}

# --- проверка параметров (повтор проверки сервиса) ---
$segRe = '^[\p{L}\p{N}][\p{L}\p{N} _.()+,=\-]{0,118}$'
$version = [string]$P.version
if ($version -notmatch '^8\.\d{1,5}\.\d{1,5}\.\d{1,5}$') { throw 'bad version' }
$root = [string]$P.staging_dir
if ($root -notmatch '^[A-Za-z]:\\[^<>:"/|?*\x00-\x1f]+$' -or $root -match '\.\.') { throw 'bad staging dir' }
$srvHost = [string]$P.host
if ($srvHost -notmatch '^[A-Za-z0-9._-]{1,253}$') { throw 'bad host' }
$share = [string]$P.share
if ($share -notmatch '^[^\\/:*?"<>|\x00-\x1f]{1,80}$') { throw 'bad share' }
$srcPath = [string]$P.path
foreach ($seg in @($srcPath -split '/')) {
    if ($seg -notmatch $segRe -or $seg -match '\.\.' -or $seg.EndsWith('.') -or $seg.EndsWith(' ')) { throw 'bad path' }
}
$files = @($P.files)
if ($files.Count -lt 1 -or $files.Count -gt 5000) { throw 'bad files' }
$total = [int64]0
foreach ($f in $files) {
    $rel = [string]$f.path
    $parts = @($rel -split '/')
    if ($parts.Count -gt 4) { throw 'bad file path' }
    foreach ($seg in $parts) {
        if ($seg -notmatch $segRe -or $seg -match '\.\.' -or $seg.EndsWith('.') -or $seg.EndsWith(' ')) { throw 'bad file path' }
    }
    if ([string]$f.sha256 -notmatch '^[0-9a-f]{64}$') { throw 'bad hash' }
    if ([int64]$f.size -lt 0) { throw 'bad size' }
    $total += [int64]$f.size
}

if (-not (Get-Command -Name New-SmbMapping -ErrorAction SilentlyContinue)) { return Result 'unsupported_os' }

$dstBase = Join-Path $root $version
$drive = $root.Substring(0, 1)
$disk = Get-CimInstance -ClassName Win32_LogicalDisk -Filter ("DeviceID='" + $drive + ":'")
if ($null -eq $disk -or $null -eq $disk.FreeSpace -or [int64]$disk.FreeSpace -lt ($total + 268435456)) { return Result 'disk_space' }
New-Item -ItemType Directory -Force -Path $dstBase | Out-Null

$remote = '\\' + $srvHost + '\' + $share
$user = [string]$P.user
$domainName = [string]$P.domain
$userName = $user
if ($domainName -ne '') { $userName = $domainName + '\' + $user }
$pw = [string]$P.password
$P.password = $null
$srcBase = $remote + '\' + ($srcPath -replace '/', '\')
$mapped = $false
$copied = 0
$skipped = 0
try {
    try {
        New-SmbMapping -RemotePath $remote -UserName $userName -Password $pw -Persistent $false -ErrorAction Stop | Out-Null
        $mapped = $true
    } catch {
        return (Result (Get-SmbFailStatus $_))
    } finally {
        $pw = $null
    }
    foreach ($f in $files) {
        $rel = ([string]$f.path) -replace '/', '\'
        $sha = [string]$f.sha256
        $size = [int64]$f.size
        $dst = Join-Path $dstBase $rel
        if (Test-Path -LiteralPath $dst -PathType Leaf) {
            $existing = Get-Item -LiteralPath $dst
            if ($existing.Length -eq $size -and (Get-FileHash -LiteralPath $dst -Algorithm SHA256).Hash.ToLowerInvariant() -eq $sha) {
                $skipped++
                continue
            }
        }
        $dir = Split-Path -Parent $dst
        New-Item -ItemType Directory -Force -Path $dir | Out-Null
        $tmp = $dst + '.part'
        try {
            Copy-Item -LiteralPath (Join-Path $srcBase $rel) -Destination $tmp -Force
        } catch {
            Remove-Item -LiteralPath $tmp -Force -ErrorAction SilentlyContinue
            return (Result 'stage_failed' 'copy' $copied $skipped)
        }
        $actual = (Get-FileHash -LiteralPath $tmp -Algorithm SHA256).Hash.ToLowerInvariant()
        if ($actual -ne $sha) {
            # Копия с неверным хэшем не остаётся: удаляется весь каталог версии на машине.
            Remove-Item -LiteralPath $tmp -Force -ErrorAction SilentlyContinue
            Remove-Item -LiteralPath $dstBase -Recurse -Force -ErrorAction SilentlyContinue
            return (Result 'hash_mismatch' '' $copied $skipped)
        }
        Move-Item -LiteralPath $tmp -Destination $dst -Force
        $copied++
    }
} finally {
    if ($mapped) { Remove-SmbMapping -RemotePath $remote -Force -UpdateProfile -ErrorAction SilentlyContinue | Out-Null }
}
Result 'staged' '' $copied $skipped
