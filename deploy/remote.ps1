# Общие функции скриптов deploy/*.ps1 (подключается через dot-source). Windows PowerShell 5.1+.
#
# Команды на удалённой Windows-машине выполняются через ssh в powershell -EncodedCommand: скрипт,
# переданный через stdin, OpenSSH для Windows иногда не дочитывает, а файл на машине не нужен.
# Оболочка OpenSSH там по умолчанию — cmd, поэтому команда ограничена 8191 символом: скрипт до ~2,5 КБ.

$ErrorActionPreference = 'Stop'

$DefaultRemoteHost = 'KIPSAN-IT@11.100.0.171'
# Папки под профилем пользователя на удалённой машине.
$RemoteFolders = @{ ref = 'bitrix-auto'; stage = 'bitrix-auto-stage' }

function Invoke-Remote {
    param(
        [Parameter(Mandatory)] [string] $RemoteHost,
        [Parameter(Mandatory)] [string] $Script,
        [switch] $AllowFailure
    )
    $full = "`$ProgressPreference = 'SilentlyContinue'`n`$ErrorActionPreference = 'Stop'`n" + $Script
    $b64 = [Convert]::ToBase64String([Text.Encoding]::Unicode.GetBytes($full))
    if ($b64.Length -gt 8000) { throw "удалённый скрипт слишком длинный ($($b64.Length) символов в base64)" }
    & ssh -o BatchMode=yes -o LogLevel=ERROR $RemoteHost "powershell -NoProfile -NonInteractive -ExecutionPolicy Bypass -EncodedCommand $b64"
    if ($LASTEXITCODE -ne 0 -and -not $AllowFailure) { throw "удалённая команда завершилась с кодом $LASTEXITCODE" }
}

# Строка для вставки в удалённый скрипт как литерал PowerShell в одинарных кавычках.
function ConvertTo-PsLiteral([string] $Value) { "'" + ($Value -replace "'", "''") + "'" }

function Get-RepoRoot { (Resolve-Path (Join-Path $PSScriptRoot '..')).Path }

# deploy/local-files.txt: путь от корня репозитория, необязательный — с «?» в начале; после «#» — пояснение.
function Read-LocalFileList([string] $Root) {
    $list = @()
    foreach ($line in Get-Content -Encoding UTF8 (Join-Path $Root 'deploy/local-files.txt')) {
        $path = ($line -replace '#.*$', '').Trim()
        if ($path -eq '') { continue }
        $optional = $path.StartsWith('?')
        if ($optional) { $path = $path.Substring(1).Trim() }
        $list += [pscustomobject]@{ Path = $path.Replace('\', '/'); Optional = $optional }
    }
    $list
}
