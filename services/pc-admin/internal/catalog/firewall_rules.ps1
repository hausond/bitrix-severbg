# catalog:firewall_rules
# Чтение: профили и правила брандмауэра Windows. Только Windows PowerShell 5.1.
# Get-NetFirewallRule вместе с фильтрами на правило в PowerShell 5.1 очень медленный, поэтому фильтры портов и
# приложений читаются пакетно (Get-NetFirewall*Filter без привязки к правилу) и склеиваются с правилами по
# InstanceID (он совпадает с именем правила). Источник - действующая политика (ActiveStore: локальные правила и
# групповые политики). Программа - только имя файла, без пути.
# Не собирает: пути программ, удалённые адреса и подсети, пользователей и компьютеры из правил.
param($P)
$ErrorActionPreference = 'Stop'
$limit = 5001

$profiles = New-Object System.Collections.ArrayList
foreach ($p in @(Get-NetFirewallProfile -PolicyStore ActiveStore)) {
    [void]$profiles.Add([ordered]@{
        profile = [string]$p.Name; enabled = ([string]$p.Enabled -eq 'True')
        default_inbound = [string]$p.DefaultInboundAction; default_outbound = [string]$p.DefaultOutboundAction
    })
}

$ports = @{}
foreach ($f in @(Get-NetFirewallPortFilter -PolicyStore ActiveStore)) { $ports[[string]$f.InstanceID] = $f }
$apps = @{}
foreach ($f in @(Get-NetFirewallApplicationFilter -PolicyStore ActiveStore)) { $apps[[string]$f.InstanceID] = $f }

$rules = New-Object System.Collections.ArrayList
foreach ($r in @(Get-NetFirewallRule -PolicyStore ActiveStore)) {
    if ($rules.Count -ge $limit) { break }
    $id = [string]$r.InstanceID
    $pf = $ports[$id]
    $af = $apps[$id]
    $protocol = 'any'; $local = 'any'; $remote = 'any'; $program = ''
    if ($null -ne $pf) {
        $protocol = [string]$pf.Protocol
        $local = (@($pf.LocalPort) -join ',')
        $remote = (@($pf.RemotePort) -join ',')
    }
    if ($null -ne $af) { $program = ([string]$af.Program) -replace '^.*[\\/]', '' }
    [void]$rules.Add([ordered]@{
        name = [string]$r.Name; display_name = [string]$r.DisplayName
        direction = [string]$r.Direction; action = [string]$r.Action; enabled = ([string]$r.Enabled -eq 'True')
        profile = [string]$r.Profile; protocol = $protocol; local_ports = $local; remote_ports = $remote
        program = $program; group = [string]$r.DisplayGroup
    })
}

[ordered]@{ profiles = $profiles.ToArray(); rules = $rules.ToArray() }
