# catalog:install_service_key
# Запись: добавляет публичный ключ сервиса в authorized_keys. Идемпотентно (дубль не добавляется).
# Только Windows PowerShell 5.1.
# Пользователь SSH в группе Администраторов - C:\ProgramData\ssh\administrators_authorized_keys,
# иначе - <профиль>\.ssh\authorized_keys. Права: только SYSTEM, Администраторы (и сам пользователь для своего файла).
param($P)
$ErrorActionPreference = 'Stop'

$key = [string]$P.public_key
if ($key -notmatch '^ssh-ed25519 [A-Za-z0-9+/]{60,100}={0,2}( [A-Za-z0-9_.@-]{1,64})?$') { throw 'bad key' }
$blob = ($key -split ' ')[1]

$identity = [Security.Principal.WindowsIdentity]::GetCurrent()
$isAdmin = $false
foreach ($g in $identity.Groups) { if ($g.Value -eq 'S-1-5-32-544') { $isAdmin = $true } }

if ($isAdmin) {
    $kind = 'administrators'
    $dir = Join-Path $env:ProgramData 'ssh'
    $path = Join-Path $dir 'administrators_authorized_keys'
} else {
    $kind = 'user'
    $dir = Join-Path $env:USERPROFILE '.ssh'
    $path = Join-Path $dir 'authorized_keys'
}
if (-not (Test-Path -LiteralPath $dir)) { New-Item -ItemType Directory -Path $dir | Out-Null }

$existing = ''
if (Test-Path -LiteralPath $path) { $existing = [IO.File]::ReadAllText($path) }
$added = $false
if ($existing.IndexOf($blob, [StringComparison]::Ordinal) -lt 0) {
    $prefix = ''
    if ($existing.Length -gt 0 -and -not $existing.EndsWith("`n")) { $prefix = "`n" }
    [IO.File]::AppendAllText($path, $prefix + $key + "`n", (New-Object System.Text.UTF8Encoding($false)))
    $added = $true
}

# Права: без наследования; SYSTEM и Администраторы - полный доступ (для файла пользователя - ещё и он сам).
$grants = @('*S-1-5-18:F', '*S-1-5-32-544:F')
if (-not $isAdmin) { $grants += ($identity.User.Value -replace '^', '*') + ':F' }
$aclArgs = @($path, '/inheritance:r')
foreach ($g in $grants) { $aclArgs += '/grant:r'; $aclArgs += $g }
& icacls.exe @aclArgs | Out-Null
if ($LASTEXITCODE -ne 0) { throw 'icacls failed' }

[ordered]@{ path_kind = $kind; added = $added }
