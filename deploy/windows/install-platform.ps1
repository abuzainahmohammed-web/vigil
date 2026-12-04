<#
  Installs the VIGIL platform (test server) on a Windows PC.
  Requires Node.js 22.18 or newer (https://nodejs.org, LTS installer). No other software.

  Run in an elevated PowerShell from the repository root's deploy\windows folder:
    .\install-platform.ps1 -SiteId ips-lab -SiteName "IPS Lab" -SiteKind control-room -EdgeIds edge-lab-01,edge-lab-02
#>
param(
  [string] $SiteId = "ips-lab",
  [string] $SiteName = "IPS Lab",
  [ValidateSet("corporate", "control-room", "sovereign", "education", "residential")] [string] $SiteKind = "control-room",
  [string[]] $EdgeIds = @("edge-lab-01"),
  [int] $Port = 8443
)
$ErrorActionPreference = "Stop"

$node = (Get-Command node -ErrorAction SilentlyContinue).Source
if (-not $node) { throw "Node.js is not installed. Install Node.js 22 LTS from nodejs.org, then run again." }
$ver = (& node -p "process.versions.node").Split(".")
if ([int]$ver[0] -lt 22 -or ([int]$ver[0] -eq 22 -and [int]$ver[1] -lt 18)) { throw "Node.js 22.18 or newer is required (found $($ver -join '.'))." }

$root = "C:\ProgramData\Pixora\Vigil\platform"
New-Item -ItemType Directory -Force -Path $root | Out-Null
Copy-Item -Recurse -Force "..\..\platform\*" $root
$data = "$root\data"

Push-Location $root
try {
  & node --no-warnings src/main.ts add-site $SiteId $SiteName $SiteKind --data $data
  foreach ($e in $EdgeIds) {
    Write-Host ""
    & node --no-warnings src/main.ts add-edge $e $SiteId --data $data
  }
} finally { Pop-Location }

New-NetFirewallRule -DisplayName "VIGIL platform (TCP $Port)" -Direction Inbound -Protocol TCP -LocalPort $Port -Action Allow -Profile Domain,Private -ErrorAction SilentlyContinue | Out-Null

$action = New-ScheduledTaskAction -Execute $node -Argument "--no-warnings src/main.ts serve --port $Port --data `"$data`"" -WorkingDirectory $root
$trigger = New-ScheduledTaskTrigger -AtStartup
$settings = New-ScheduledTaskSettingsSet -RestartCount 999 -RestartInterval (New-TimeSpan -Minutes 1) -ExecutionTimeLimit ([TimeSpan]::Zero) -StartWhenAvailable
Register-ScheduledTask -TaskName "VIGIL Platform" -Action $action -Trigger $trigger -Settings $settings -User "SYSTEM" -RunLevel Highest -Force | Out-Null
Start-ScheduledTask -TaskName "VIGIL Platform"
Start-Sleep -Seconds 3

Write-Host ""
Write-Host "VIGIL platform running on port $Port. Open http://<this-pc-ip>:$Port"
Write-Host "Admin token (sign-in): $(Get-Content "$data\admin-token.txt")"
Write-Host "Copy each edge token printed above into that edge's install command (-EdgeToken)."
