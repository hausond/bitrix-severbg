# catalog:software_inventory
# Чтение: список установленных программ из реестра. Только Windows PowerShell 5.1.
# Источник — ветки Uninstall в HKLM (64-разрядная и WOW6432Node). Записи установщика не запускаются и не
# перенастраиваются: скрипт только читает реестр. Не собирает: пути установки, команды удаления, ключи
# реестра, пользователей, ПО, установленное для одного пользователя, приложения Microsoft Store.
param($P)
$ErrorActionPreference = 'Stop'

$is64 = [Environment]::Is64BitOperatingSystem
$roots = @(
    @{ Path = 'HKLM:\SOFTWARE\Microsoft\Windows\CurrentVersion\Uninstall'; Arch = $(if ($is64) { 64 } else { 32 }) },
    @{ Path = 'HKLM:\SOFTWARE\WOW6432Node\Microsoft\Windows\CurrentVersion\Uninstall'; Arch = 32 }
)
$updateTypes = @('Update', 'Hotfix', 'Security Update', 'Update Rollup', 'Service Pack')

# Значение реестра как строка: пустое и отсутствующее — ''.
function Get-Text($value) {
    if ($null -eq $value) { return '' }
    return ([string]$value).Trim()
}

$items = New-Object System.Collections.ArrayList
foreach ($root in $roots) {
    if (-not (Test-Path -LiteralPath $root.Path)) { continue }
    foreach ($key in @(Get-ChildItem -LiteralPath $root.Path)) {
        $p = Get-ItemProperty -LiteralPath $key.PSPath -ErrorAction SilentlyContinue
        if ($null -eq $p) { continue }
        $name = Get-Text $p.DisplayName
        if ($name -eq '') { continue }
        if ($p.SystemComponent -eq 1) { continue }
        if ((Get-Text $p.ParentKeyName) -ne '') { continue }
        if ($updateTypes -contains (Get-Text $p.ReleaseType)) { continue }

        $item = [ordered]@{ name = $name; version = (Get-Text $p.DisplayVersion); publisher = (Get-Text $p.Publisher); arch = [int]$root.Arch }
        $raw = Get-Text $p.InstallDate
        $parsed = [datetime]::MinValue
        if ($raw -match '^\d{8}$' -and [datetime]::TryParseExact($raw, 'yyyyMMdd', [Globalization.CultureInfo]::InvariantCulture, [Globalization.DateTimeStyles]::None, [ref]$parsed)) {
            $item['install_date'] = $parsed.ToString('yyyy-MM-dd', [Globalization.CultureInfo]::InvariantCulture)
        }
        [void]$items.Add($item)
    }
}

[ordered]@{ items = $items.ToArray() }
