<#
  Installs the VIGIL Edge (Agent) on a Windows test PC.

  Run in an elevated PowerShell, in the folder that holds vigil-edge-windows-amd64.exe:
    .\install-edge.ps1 -EdgeId edge-lab-01 -PlatformUrl http://192.168.1.10:8443 -EdgeToken <token from add-edge>

  What it does:
    - copies the edge to C:\ProgramData\Pixora\Vigil\edge
    - writes edge.json (only if it does not exist yet) and the drivers folder
    - generates a TLS certificate for controller agents and prints the fingerprint to pin
    - opens firewall ports 47800 (controller agents) and 8080 (local UI, LAN only)
    - registers a scheduled task that starts the edge at boot and restarts it if it stops
#>
param(
  [Parameter(Mandatory)] [string] $EdgeId,
  [string] $PlatformUrl = "",
  [string] $EdgeToken = "",
  [string] $ThisPcIp = "",
  [string] $DriversSource = "..\..\drivers"
)
$ErrorActionPreference = "Stop"

$root = "C:\ProgramData\Pixora\Vigil\edge"
New-Item -ItemType Directory -Force -Path $root, "$root\data", "$root\drivers", "$root\cert" | Out-Null
Copy-Item -Force ".\vigil-edge-windows-amd64.exe" "$root\vigil-edge.exe"
if (Test-Path $DriversSource) { Copy-Item -Recurse -Force "$DriversSource\*" "$root\drivers\" }

if (-not $ThisPcIp) {
  $ThisPcIp = (Get-NetIPAddress -AddressFamily IPv4 | Where-Object { $_.IPAddress -notlike "127.*" -and $_.PrefixOrigin -ne "WellKnown" } | Select-Object -First 1).IPAddress
}

if (-not (Test-Path "$root\cert\edge-cert.pem")) {
  & "$root\vigil-edge.exe" -gen-cert "$root\cert" -cert-host $ThisPcIp
}

$cfgPath = "$root\edge.json"
if (-not (Test-Path $cfgPath)) {
  $localToken = [Convert]::ToBase64String((1..24 | ForEach-Object { Get-Random -Maximum 256 }) -as [byte[]])
  $agentSecret = [Convert]::ToBase64String((1..24 | ForEach-Object { Get-Random -Maximum 256 }) -as [byte[]])
  $cfg = [ordered]@{
    edgeId        = $EdgeId
    dataDir       = "$root\data"
    retentionDays = 30
    driversDir    = "$root\drivers"
    httpListen    = "0.0.0.0:8080"
    localToken    = $localToken
    uplink        = @{ url = $PlatformUrl; token = $EdgeToken }
    controllers   = [ordered]@{
      listen    = "0.0.0.0:47800"
      certFile  = "$root\cert\edge-cert.pem"
      keyFile   = "$root\cert\edge-key.pem"
      heartbeat = 30
      agents    = @{ "rmc4-lab" = $agentSecret }
    }
    devices       = @()
  }
  $cfg | ConvertTo-Json -Depth 6 | Set-Content -Encoding UTF8 $cfgPath
  Write-Host "Wrote $cfgPath"
  Write-Host "Local API token: $localToken"
  Write-Host "Secret for agent 'rmc4-lab' (put it in /user/vigil/agent.json on the RMC4): $agentSecret"
}

New-NetFirewallRule -DisplayName "VIGIL controller agents (TCP 47800)" -Direction Inbound -Protocol TCP -LocalPort 47800 -Action Allow -Profile Domain,Private -ErrorAction SilentlyContinue | Out-Null
New-NetFirewallRule -DisplayName "VIGIL edge local UI (TCP 8080)" -Direction Inbound -Protocol TCP -LocalPort 8080 -Action Allow -Profile Domain,Private -ErrorAction SilentlyContinue | Out-Null

$action = New-ScheduledTaskAction -Execute "$root\vigil-edge.exe" -Argument "-config `"$cfgPath`"" -WorkingDirectory $root
$trigger = New-ScheduledTaskTrigger -AtStartup
$settings = New-ScheduledTaskSettingsSet -RestartCount 999 -RestartInterval (New-TimeSpan -Minutes 1) -ExecutionTimeLimit ([TimeSpan]::Zero) -StartWhenAvailable
Register-ScheduledTask -TaskName "VIGIL Edge" -Action $action -Trigger $trigger -Settings $settings -User "SYSTEM" -RunLevel Highest -Force | Out-Null
Start-ScheduledTask -TaskName "VIGIL Edge"

Write-Host ""
Write-Host "VIGIL Edge installed and started. Local view: http://$ThisPcIp`:8080"
Write-Host "Edit $cfgPath to add devices, then: Restart-ScheduledTask 'VIGIL Edge' (or Stop/Start-ScheduledTask)."
