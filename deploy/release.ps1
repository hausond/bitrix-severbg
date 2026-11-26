<#
.SYNOPSIS
  Deploy stack to reference (bitrix-auto-ref) by git tag; rollback — run with previous tag or without -Prod.
.DESCRIPTION
  On remote machine, under user profile in reference folder:
    1. git fetch --tags --force origin;
    2. checkout detached tag;
    3. verify required local files from deploy/local-files.txt and UIS settings when requested;
    4. docker compose up -d --build --wait for bitrix-auto-ref with the selected overlays and profile;
    5. container table and GET /v1/status video-access.
  Tag format: ref-YYYYMMDD-N or ref-YYYYMMDD-prod-N or 40-char commit hash.
  -Prod: apply production overlay compose.prod.yaml (only allowed if deploy-role is reference).
  -Billing: enable the billing profile (requires services/billing/.env).
  -UisSnapshot: requires -Billing; append compose.uis-snapshot.yaml after the mode overlays.
.EXAMPLE
  powershell -ExecutionPolicy Bypass -File deploy/release.ps1 ref-20261103-prod-1 -Prod
.EXAMPLE
  powershell -ExecutionPolicy Bypass -File deploy/release.ps1 ref-20261123-prod-1 -Prod -Billing
#>
param(
    [Parameter(Mandatory, Position = 0)] [string] $Ref,
    [switch] $Prod,
    [string] $RemoteHost,
    [string] $RepoUrl = 'ssh://github.com/hausond/bitrix-severbg.git',
    [switch] $Billing,
    [switch] $UisSnapshot
)
if ($UisSnapshot -and -not $Billing) { throw '-UisSnapshot requires -Billing' }
. (Join-Path $PSScriptRoot 'remote.ps1')
if (-not $RemoteHost) { $RemoteHost = $DefaultRemoteHost }
if ($Ref -notmatch '^ref-\d{8}-\d+$' -and $Ref -notmatch '^ref-\d{8}-prod-\d+$' -and $Ref -notmatch '^[0-9a-f]{40}$') {
    throw "expected tag ref-YYYYMMDD-N, ref-YYYYMMDD-prod-N or commit hash: $Ref"
}
$folder = ConvertTo-PsLiteral $RemoteFolders['ref']

# Remote steps prelude: reference directory and git with deploy ssh key.
$prologue = @"
`$base = Join-Path `$env:USERPROFILE $folder
`$pd = (Join-Path `$env:ProgramData 'bitrix-auto') -replace '\\', '/'
`$git = "`$pd/mingit/cmd/git.exe"
`$env:GIT_SSH_COMMAND = "`$pd/mingit/usr/bin/ssh.exe -i `$pd/ssh/github_deploy_ed25519 -o IdentitiesOnly=yes -o User=git -o UserKnownHostsFile=`$pd/ssh/known_hosts -o StrictHostKeyChecking=yes -o BatchMode=yes"
"@

Write-Host "== 1-2. git: $Ref"
$refLabel = if ($Prod) { "$Ref (prod)" } else { "$Ref" }
if ($Billing) { $refLabel += ' (billing)' }
if ($UisSnapshot) { $refLabel += ' (uis-snapshot)' }
Invoke-Remote -RemoteHost $RemoteHost -Script ($prologue + "`n" + @"
`$fresh = -not (Test-Path (Join-Path `$base '.git'))
if (`$fresh) {
    `$tmp = Join-Path `$base '.clone-tmp'
    New-Item -ItemType Directory -Force -Path `$base | Out-Null
    & `$git clone --quiet --no-checkout $(ConvertTo-PsLiteral $RepoUrl) `$tmp; if (`$LASTEXITCODE) { throw 'git clone' }
    Move-Item (Join-Path `$tmp '.git') (Join-Path `$base '.git')
    Remove-Item -Recurse -Force `$tmp
}
Set-Location `$base
& `$git fetch --tags --force --prune --quiet origin; if (`$LASTEXITCODE) { throw 'git fetch' }
`$from = ''
if (-not `$fresh) {
    `$dirty = & `$git status --porcelain
    if (`$dirty) { `$dirty; throw 'dirty working tree on reference - aborting' }
    `$from = & `$git rev-parse HEAD
}
`$force = if (`$fresh) { '--force' } else { '--quiet' }
& `$git -c advice.detachedHead=false checkout --quiet `$force --detach $(ConvertTo-PsLiteral $Ref); if (`$LASTEXITCODE) { throw 'git checkout' }
`$to = & `$git rev-parse HEAD
Add-Content -Encoding UTF8 -Path (Join-Path `$pd 'releases.log') -Value ("{0:s} {1} -> {2} ({3})" -f (Get-Date), `$from, `$to, $(ConvertTo-PsLiteral $refLabel))
"HEAD {0} -> {1}" -f `$from, `$to
"@)

Write-Host '== 3. local files'
$requiredPaths = @(Read-LocalFileList (Get-RepoRoot) | Where-Object { -not $_.Optional } | ForEach-Object { $_.Path })
if ($Billing) { $requiredPaths += 'services/billing/.env' }
if ($UisSnapshot) { $requiredPaths += @('deploy/compose.uis-snapshot.yaml', 'deploy/.env') }
$required = ($requiredPaths | ForEach-Object { ConvertTo-PsLiteral $_ }) -join ','
Invoke-Remote -RemoteHost $RemoteHost -Script @"
`$base = Join-Path `$env:USERPROFILE $folder
`$miss = @($required) | Where-Object { -not (Test-Path -LiteralPath (Join-Path `$base `$_) -PathType Leaf) }
if (`$miss) { throw ("missing files (deploy/sync-local-files.ps1 -Target ref): " + (`$miss -join ', ')) }
'all required files present'
"@

if ($UisSnapshot) {
    Write-Host '== 3a. UIS snapshot settings'
    Invoke-Remote -RemoteHost $RemoteHost -Script ('Set-Location (Join-Path $env:USERPROFILE ' + $folder + ')' + "`n" + @'
# Read literal dotenv settings without printing the file or expanding variables.
function Read-UisSetting([string] $File, [string] $Key) {
    $line = Get-Content -LiteralPath $File -Encoding UTF8 |
        Where-Object { $_ -cmatch ('^\s*(?:export\s+)?' + $Key + '\s*(?:[=:]|$)') } |
        Select-Object -Last 1
    if ($line -cmatch '^[^=:]+[=:]\s*''([^'']*)''\s*(?:#.*)?$') { return $Matches[1] }
    if ($line -cmatch '^[^=:]+[=:]\s*"([^"\\$]*)"\s*(?:#.*)?$') { return $Matches[1] }
    if ($line -cmatch '^[^=:]+[=:]\s*([^''"$]*?)(?:\s+#.*)?$') { return $Matches[1].Trim() }
}

$dir = Read-UisSetting 'deploy/.env' 'BILLING_UIS_SNAPSHOT_HOST_DIR'
$account = Read-UisSetting 'services/billing/.env' 'BILLING_UIS_ACCOUNT_ID'
$invalid = @()
if ($dir -notmatch '^[a-z]:[/\\]' -or -not [IO.Directory]::Exists($dir)) {
    $invalid += 'BILLING_UIS_SNAPSHOT_HOST_DIR'
}
[uint64] $id = 0
if ($account -notmatch '^[1-9][0-9]*$' -or -not [uint64]::TryParse($account, [ref] $id)) {
    $invalid += 'BILLING_UIS_ACCOUNT_ID'
}
if ($invalid) { throw ('missing or invalid UIS settings: ' + ($invalid -join ', ')) }
'UIS snapshot settings verified'
'@)
}

$isProdParam = if ($Prod) { '$true' } else { '$false' }
$composeArgs = @('-f', 'deploy/compose.yaml', '-f', 'deploy/compose.ref.yaml')
if ($Prod) { $composeArgs += @('-f', 'deploy/compose.prod.yaml') }
if ($UisSnapshot) { $composeArgs += @('-f', 'deploy/compose.uis-snapshot.yaml', '--env-file', 'deploy/.env') }
if ($Billing) { $composeArgs += @('--profile', 'billing') }
$composeArgsLiteral = ($composeArgs | ForEach-Object { ConvertTo-PsLiteral $_ }) -join ', '
$isUisSnapshotParam = if ($UisSnapshot) { '$true' } else { '$false' }
Write-Host "== 4. docker compose up (prod: $Prod, billing: $Billing, uis-snapshot: $UisSnapshot)"
Invoke-Remote -RemoteHost $RemoteHost -Script @"
`$base = Join-Path `$env:USERPROFILE $folder
Set-Location `$base
`$role = Join-Path `$env:ProgramData 'bitrix-auto\deploy-role'
if (Test-Path -LiteralPath `$role -PathType Container) { throw "`$role is directory, not file" }
`$roleContent = ''
if (Test-Path -LiteralPath `$role -PathType Leaf) {
    `$env:DEPLOY_ROLE_HOST_FILE = `$role
    `$roleContent = (Get-Content -LiteralPath `$role -Raw).Trim()
    'machine role: file ' + `$role + ' (' + `$roleContent + ')'
} else {
    'machine role: no file - dev'
}

`$keyf = Join-Path `$env:ProgramData 'bitrix-auto\pc-admin\service_key'
if (Test-Path -LiteralPath `$keyf -PathType Leaf) { `$env:PC_ADMIN_KEY_HOST_FILE = `$keyf; 'pc-admin service key: file' } else { 'pc-admin service key: no file' }

`$secf = Join-Path `$env:ProgramData 'bitrix-auto\pc-admin\secret_key'
if (Test-Path -LiteralPath `$secf -PathType Leaf) { `$env:PC_ADMIN_SECRET_HOST_FILE = `$secf; 'pc-admin encryption key: file' } else { 'pc-admin encryption key: no file' }

if ($isProdParam) {
    if (`$roleContent -ne 'reference') {
        throw "prod overlay compose.prod.yaml requires reference role (currently '`$roleContent' in `$role)"
    }
    'mode: prod (compose.prod.yaml)'
} else {
    'mode: shadow (without prod overlay)'
}

`$policy = Join-Path `$base 'services\bitrix-gateway\policy.yaml'
if (Test-Path -LiteralPath `$policy -PathType Leaf) { `$env:BITRIX_GW_POLICY_HOST_FILE = `$policy; 'policy: policy.yaml' } else { 'policy: policy.example.yaml' }
`$env:BITRIX_AUTO_VERSION = $(ConvertTo-PsLiteral $Ref)
`$composeArgs = @($composeArgsLiteral)
if ($isUisSnapshotParam) { Remove-Item Env:BILLING_UIS_SNAPSHOT_HOST_DIR -ErrorAction SilentlyContinue }
docker compose --progress plain -p bitrix-auto-ref @composeArgs up -d --build --remove-orphans --wait --wait-timeout 900
if (`$LASTEXITCODE) { throw 'docker compose up: not all containers healthy' }

'== 5. status'
docker compose -p bitrix-auto-ref @composeArgs ps --format 'table {{.Service}}\t{{.State}}\t{{.Health}}\t{{.Ports}}'
if (`$LASTEXITCODE) { throw 'docker compose ps' }
# Query status internally
docker compose -p bitrix-auto-ref @composeArgs exec -T video-access sh -c 'wget -qO- --header=Authorization:\ Bearer\ `$VIDEO_ACCESS_TOKEN_PANEL http://127.0.0.1:8082/v1/status'
if (`$LASTEXITCODE) { throw 'video-access status' }
"@
