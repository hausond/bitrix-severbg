<#
.SYNOPSIS
  Выкат стека на эталон (bitrix-auto-ref) по git-тегу; откат — тот же скрипт с предыдущим тегом или без -Prod.
.DESCRIPTION
  На удалённой машине, в папке эталона под профилем пользователя:
    1. git fetch --tags (клон при первом запуске) — MinGit из %ProgramData%\bitrix-auto\mingit и ключ
       только для чтения из %ProgramData%\bitrix-auto\ssh (через GIT_SSH_COMMAND, без git config);
    2. проверка, что рабочее дерево не правили руками (git status пуст), checkout тега (detached);
    3. проверка файлов из deploy/local-files.txt (переносит deploy/sync-local-files.ps1 -Target ref);
    4. docker compose -p bitrix-auto-ref -f deploy/compose.yaml -f deploy/compose.ref.yaml [-f deploy/compose.prod.yaml] up -d --build --wait;
    5. таблица контейнеров и GET /v1/status video-access (режим и роль машины).
  Каждый выкат дописывается в %ProgramData%\bitrix-auto\releases.log (время, было, стало).
  Тег — ref-ГГГГММДД-N или ref-ГГГГММДД-prod-N. Коммит (40 hex) — только для проверки выката до появления тега.
  -Prod: применить боевой оверлей compose.prod.yaml (только если роль машины = reference).
.EXAMPLE
  powershell -ExecutionPolicy Bypass -File deploy/release.ps1 ref-20261103-prod-1 -Prod
#>
param(
    [Parameter(Mandatory, Position = 0)] [string] $Ref,
    [switch] $Prod,
    [string] $RemoteHost,
    [string] $RepoUrl = 'ssh://github.com/hausond/bitrix-severbg.git'
)
. (Join-Path $PSScriptRoot 'remote.ps1')
if (-not $RemoteHost) { $RemoteHost = $DefaultRemoteHost }
if ($Ref -notmatch '^ref-\d{8}-\d+$' -and $Ref -notmatch '^ref-\d{8}-prod-\d+$' -and $Ref -notmatch '^[0-9a-f]{40}$') {
    throw "ожидается тег ref-ГГГГММДД-N, ref-ГГГГММДД-prod-N или полный хеш коммита: $Ref"
}
$folder = ConvertTo-PsLiteral $RemoteFolders['ref']

# Общее начало удалённых шагов: папка эталона и git с ключом развёртывания.
$prologue = @"
`$base = Join-Path `$env:USERPROFILE $folder
`$pd = (Join-Path `$env:ProgramData 'bitrix-auto') -replace '\\', '/'
`$git = "`$pd/mingit/cmd/git.exe"
# ssh — из MinGit: с ssh.exe Windows (OpenSSH 9.5) git в неинтерактивной ssh-сессии зависает после входа.
`$env:GIT_SSH_COMMAND = "`$pd/mingit/usr/bin/ssh.exe -i `$pd/ssh/github_deploy_ed25519 -o IdentitiesOnly=yes -o User=git -o UserKnownHostsFile=`$pd/ssh/known_hosts -o StrictHostKeyChecking=yes -o BatchMode=yes"
"@

Write-Host "== 1-2. git: $Ref"
$refLabel = if ($Prod) { "$Ref (prod)" } else { "$Ref" }
Invoke-Remote -RemoteHost $RemoteHost -Script ($prologue + "`n" + @"
`$fresh = -not (Test-Path (Join-Path `$base '.git'))
if (`$fresh) {
    # Папка может уже содержать перенесённые локальные файлы (services/...): клон без checkout во временный
    # каталог внутри неё, затем .git — в корень папки.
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
    if (`$dirty) { `$dirty; throw 'на эталоне изменены отслеживаемые файлы — выкат остановлен' }
    `$from = & `$git rev-parse HEAD
}
# --force только у свежего клона: индекс после --no-checkout пуст.
`$force = if (`$fresh) { '--force' } else { '--quiet' }
& `$git -c advice.detachedHead=false checkout --quiet `$force --detach $(ConvertTo-PsLiteral $Ref); if (`$LASTEXITCODE) { throw 'git checkout' }
`$to = & `$git rev-parse HEAD
Add-Content -Encoding UTF8 -Path (Join-Path `$pd 'releases.log') -Value ("{0:s} {1} -> {2} ({3})" -f (Get-Date), `$from, `$to, $(ConvertTo-PsLiteral $refLabel))
"HEAD {0} -> {1}" -f `$from, `$to
"@)

Write-Host '== 3. локальные файлы'
$required = (Read-LocalFileList (Get-RepoRoot) | Where-Object { -not $_.Optional } | ForEach-Object { ConvertTo-PsLiteral $_.Path }) -join ','
Invoke-Remote -RemoteHost $RemoteHost -Script @"
`$base = Join-Path `$env:USERPROFILE $folder
`$miss = @($required) | Where-Object { -not (Test-Path -LiteralPath (Join-Path `$base `$_) -PathType Leaf) }
if (`$miss) { throw ("нет файлов (deploy/sync-local-files.ps1 -Target ref): " + (`$miss -join ', ')) }
'все обязательные файлы на месте'
"@

$isProdParam = if ($Prod) { '$true' } else { '$false' }
Write-Host "== 4. docker compose up (prod: $Prod)"
Invoke-Remote -RemoteHost $RemoteHost -Script @"
`$base = Join-Path `$env:USERPROFILE $folder
Set-Location `$base
`$role = Join-Path `$env:ProgramData 'bitrix-auto\deploy-role'
if (Test-Path -LiteralPath `$role -PathType Container) { throw "`$role — каталог, а не файл" }
`$roleContent = ''
if (Test-Path -LiteralPath `$role -PathType Leaf) {
    `$env:DEPLOY_ROLE_HOST_FILE = `$role
    `$roleContent = (Get-Content -LiteralPath `$role -Raw).Trim()
    'роль машины: файл ' + `$role + ' (' + `$roleContent + ')'
} else {
    'роль машины: файла нет — dev'
}

`$composeFiles = @('-f', 'deploy/compose.yaml', '-f', 'deploy/compose.ref.yaml')
if ($isProdParam) {
    if (`$roleContent -ne 'reference') {
        throw "боевой оверлей compose.prod.yaml разрешён только при роли reference (в `$role сейчас '`$roleContent')"
    }
    `$composeFiles += @('-f', 'deploy/compose.prod.yaml')
    'режим: боевой (compose.prod.yaml)'
} else {
    'режим: теневой (без prod-оверлея)'
}

`$policy = Join-Path `$base 'services\bitrix-gateway\policy.yaml'
if (Test-Path -LiteralPath `$policy -PathType Leaf) { `$env:BITRIX_GW_POLICY_HOST_FILE = `$policy; 'политика: policy.yaml' } else { 'политика: policy.example.yaml' }
`$env:BITRIX_AUTO_VERSION = $(ConvertTo-PsLiteral $Ref)
docker compose --progress plain -p bitrix-auto-ref `$composeFiles up -d --build --remove-orphans --wait --wait-timeout 900
if (`$LASTEXITCODE) { throw 'docker compose up: не все контейнеры healthy' }
"@

Write-Host '== 5. состояние'
Invoke-Remote -RemoteHost $RemoteHost -Script @"
Set-Location (Join-Path `$env:USERPROFILE $folder)
`$composeFiles = @('-f', 'deploy/compose.yaml', '-f', 'deploy/compose.ref.yaml')
if ($isProdParam) { `$composeFiles += @('-f', 'deploy/compose.prod.yaml') }
docker compose -p bitrix-auto-ref `$composeFiles ps --format 'table {{.Service}}\t{{.State}}\t{{.Health}}\t{{.Ports}}'
# Токен панели не покидает контейнер: запрос делается изнутри.
docker compose -p bitrix-auto-ref `$composeFiles exec -T video-access sh -c 'wget -qO- --header=Authorization:\ Bearer\ `$VIDEO_ACCESS_TOKEN_PANEL http://127.0.0.1:8082/v1/status'
"@
