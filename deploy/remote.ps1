# Общие функции скриптов deploy/*.ps1 (подключается через dot-source). Windows PowerShell 5.1+.
#
# Команды на удалённой Windows-машине выполняются через ssh в powershell -EncodedCommand: скрипт,
# переданный через stdin, OpenSSH для Windows иногда не дочитывает, а файл на машине не нужен.
# Оболочка OpenSSH там по умолчанию — cmd, поэтому команда ограничена 8191 символом: скрипт до ~2,5 КБ.

$ErrorActionPreference = 'Stop'

$DefaultRemoteHost = 'KIPSAN-IT@11.100.0.171'
# Папки под профилем пользователя на удалённой машине.
$RemoteFolders = @{ ref = 'bitrix-auto'; stage = 'bitrix-auto-stage' }

function ConvertFrom-CliXmlString([string] $RawText) {
    if ([string]::IsNullOrWhiteSpace($RawText)) { return '' }
    if ($RawText -match '<Objs Version=|<S S="Error">') {
        $matches = [regex]::Matches($RawText, '<S S="Error">(.*?)</S>', [System.Text.RegularExpressions.RegexOptions]::Singleline)
        if ($matches.Count -gt 0) {
            $lines = @()
            foreach ($m in $matches) {
                $val = $m.Groups[1].Value
                $val = [regex]::Replace($val, '_x([0-9a-fA-F]{4})_', { param($g) [char][Convert]::ToInt32($g.Groups[1].Value, 16) })
                $lines += $val
            }
            $clean = ($lines -join '').Trim()
            if ($clean) { return $clean }
        }
    }
    return $RawText.Trim()
}

function Invoke-Remote {
    param(
        [string] $RemoteHost = $DefaultRemoteHost,
        [Parameter(Mandatory)] [string] $Script,
        [switch] $AllowFailure
    )
    $full = "`$ProgressPreference = 'SilentlyContinue'`n`$ErrorActionPreference = 'Stop'`n" + $Script
    $b64 = [Convert]::ToBase64String([Text.Encoding]::Unicode.GetBytes($full))
    if ($b64.Length -gt 8000) { throw "удалённый скрипт слишком длинный ($($b64.Length) символов в base64)" }

    $pinfo = New-Object System.Diagnostics.ProcessStartInfo
    $pinfo.FileName = "ssh"
    $pinfo.Arguments = "-o BatchMode=yes -o LogLevel=ERROR $RemoteHost ""powershell -NoProfile -NonInteractive -ExecutionPolicy Bypass -EncodedCommand $b64"""
    $pinfo.RedirectStandardOutput = $false
    $pinfo.RedirectStandardError = $true
    $pinfo.UseShellExecute = $false
    $pinfo.StandardErrorEncoding = [System.Text.Encoding]::GetEncoding(866)
    $p = [System.Diagnostics.Process]::Start($pinfo)
    $stderr = $p.StandardError.ReadToEnd()
    $p.WaitForExit()

    if ($p.ExitCode -ne 0 -and -not $AllowFailure) {
        $parsed = ConvertFrom-CliXmlString $stderr
        if ($parsed) {
            Write-Error $parsed -ErrorAction Continue
            throw "удалённая команда завершилась с кодом $($p.ExitCode):`n$parsed"
        }
        throw "удалённая команда завершилась с кодом $($p.ExitCode)"
    }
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

# Как Invoke-Remote, но возвращает то, что скрипт вывел в stdout (строки). Для чтения состояния: скрипт ничего не
# меняет на машине. Ошибка удалённой команды — исключение с текстом stderr.
function Invoke-RemoteOutput {
    param(
        [string] $RemoteHost = $DefaultRemoteHost,
        [Parameter(Mandatory)] [string] $Script
    )
    $full = "`$ProgressPreference = 'SilentlyContinue'`n`$ErrorActionPreference = 'Stop'`n" + $Script
    $b64 = [Convert]::ToBase64String([Text.Encoding]::Unicode.GetBytes($full))
    if ($b64.Length -gt 8000) { throw "удалённый скрипт слишком длинный ($($b64.Length) символов в base64)" }

    $pinfo = New-Object System.Diagnostics.ProcessStartInfo
    $pinfo.FileName = "ssh"
    $pinfo.Arguments = "-o BatchMode=yes -o LogLevel=ERROR $RemoteHost ""powershell -NoProfile -NonInteractive -ExecutionPolicy Bypass -EncodedCommand $b64"""
    $pinfo.RedirectStandardOutput = $true
    $pinfo.RedirectStandardError = $true
    $pinfo.UseShellExecute = $false
    $pinfo.StandardOutputEncoding = [System.Text.Encoding]::UTF8
    $pinfo.StandardErrorEncoding = [System.Text.Encoding]::GetEncoding(866)
    $p = [System.Diagnostics.Process]::Start($pinfo)
    $errTask = $p.StandardError.ReadToEndAsync()
    $stdout = $p.StandardOutput.ReadToEnd()
    $p.WaitForExit()
    if ($p.ExitCode -ne 0) {
        $parsed = ConvertFrom-CliXmlString $errTask.Result
        throw "удалённая команда завершилась с кодом $($p.ExitCode)" + $(if ($parsed) { ":`n$parsed" } else { '' })
    }
    @($stdout -split "`r?`n" | Where-Object { $_ -ne '' })
}
