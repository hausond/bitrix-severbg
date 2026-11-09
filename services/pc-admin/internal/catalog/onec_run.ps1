# catalog:onec_run
# Wrapper of one 1C platform install job. pc-admin copies this file to <staging_dir>\jobs\<job_id>\run.ps1 and
# starts it detached from the SSH session (see onec_install_start). ASCII only: the file is read by Windows PowerShell 5.1.
# Writes status.json (state running|done|failed, pid, exit_code); the installer log goes to params.json "log".
# The installer is msiexec with a fixed argument set and the Russian transform; no reboot is ever started (/norestart).
$ErrorActionPreference = 'Stop'
$jobDir = Split-Path -Parent $MyInvocation.MyCommand.Path
$statusPath = Join-Path $jobDir 'status.json'
$startedAt = (Get-Date).ToUniversalTime().ToString('o')

function Save-Status([string] $state, [string] $phase, $exitCode, [string] $err) {
    $o = [ordered]@{ state = $state; phase = $phase; pid = $PID; exit_code = $exitCode; error = $err
        started_at = $startedAt; updated_at = (Get-Date).ToUniversalTime().ToString('o') }
    $tmp = $statusPath + '.tmp'
    [IO.File]::WriteAllText($tmp, (ConvertTo-Json -InputObject $o -Compress), (New-Object System.Text.UTF8Encoding($false)))
    Move-Item -LiteralPath $tmp -Destination $statusPath -Force
}

try {
    $p = Get-Content -LiteralPath (Join-Path $jobDir 'params.json') -Raw -Encoding UTF8 | ConvertFrom-Json
    Save-Status 'running' 'install' $null ''
    $msi = [string]$p.msi
    $transform = [string]$p.transform
    $log = [string]$p.log
    if (-not (Test-Path -LiteralPath $msi -PathType Leaf) -or -not (Test-Path -LiteralPath $transform -PathType Leaf)) {
        Save-Status 'failed' 'finished' -1 'not_staged'
        exit 1
    }
    $msiArgs = '/i "' + $msi + '" /qn /norestart /L*v "' + $log + '" TRANSFORMS="' + $transform + '"'
    $proc = Start-Process -FilePath (Join-Path $env:SystemRoot 'System32\msiexec.exe') -ArgumentList $msiArgs -Wait -PassThru -WindowStyle Hidden
    $code = [int]$proc.ExitCode
    if ($code -eq 0 -or $code -eq 3010 -or $code -eq 1641) {
        Save-Status 'done' 'finished' $code ''
    } else {
        Save-Status 'failed' 'finished' $code ''
    }
} catch {
    Save-Status 'failed' 'exception' -1 'run_exception'
    exit 1
}
