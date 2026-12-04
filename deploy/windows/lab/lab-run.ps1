<#
  VIGIL lab runner (started at boot by the "VIGIL Lab" scheduled task, as SYSTEM).
  Keeps three processes alive: platform (Node.js), Cloudflare quick tunnel, edge.
  When the tunnel gets a new public link, the edge config is updated and the edge restarted,
  so the edge always reaches the platform through the internet.
#>
$ErrorActionPreference = "Continue"
$root = "C:\ProgramData\Pixora\Vigil"
$log  = "$root\lab.log"
function Log($m) { "$(Get-Date -Format s)  $m" | Add-Content -Encoding utf8 $log }

$node = "$root\node\node.exe"
$cf   = "$root\bin\cloudflared.exe"
$edge = "$root\bin\vigil-edge.exe"
$cfg  = "$root\edge\edge.json"
$admin = (Get-Content "$root\platform-data\admin-token.txt").Trim()

function Start-Platform {
  $env:VIGIL_ADMIN_TOKEN = $admin
  Start-Process -FilePath $node -ArgumentList "--no-warnings", "src/main.ts", "serve", "--host", "127.0.0.1", "--port", "8443", "--data", "`"$root\platform-data`"" `
    -WorkingDirectory "$root\platform" -WindowStyle Hidden -PassThru `
    -RedirectStandardOutput "$root\platform.out.log" -RedirectStandardError "$root\platform.err.log"
}
function Start-Tunnel {
  Remove-Item "$root\tunnel.log" -ErrorAction SilentlyContinue
  Start-Process -FilePath $cf -ArgumentList "tunnel", "--no-autoupdate", "--url", "http://127.0.0.1:8443", "--logfile", "`"$root\tunnel.log`"" `
    -WindowStyle Hidden -PassThru
}
function Start-Edge {
  Start-Process -FilePath $edge -ArgumentList "-config", "`"$cfg`"" -WorkingDirectory "$root\edge" -WindowStyle Hidden -PassThru `
    -RedirectStandardOutput "$root\edge.out.log" -RedirectStandardError "$root\edge.err.log"
}
function Set-EdgeUplink($url) {
  $j = Get-Content $cfg -Raw | ConvertFrom-Json
  if ($j.uplink.url -ne $url) {
    $j.uplink.url = $url
    $j | ConvertTo-Json -Depth 6 | Set-Content -Encoding ascii $cfg
    return $true
  }
  return $false
}

# Updates dropped by an administrator:
#   update\vigil-edge.exe      new edge build
#   update\drivers\...         new or changed drivers
#   update\devices.json        replaces the edge's device list (JSON array)
#   update\restart-edge.flag   restart the edge (e.g. after editing edge.json)
# The folder keeps ProgramData's default permissions: only administrators can write to it.
$upd = "$root\update"
New-Item -ItemType Directory -Force -Path $upd | Out-Null
function Stop-Edge { if ($script:e -and -not $script:e.HasExited) { Stop-Process -Id $script:e.Id -Force; Start-Sleep 1 }; $script:e = $null }

Log "runner starting"
$p = Start-Platform; Log "platform pid $($p.Id)"
Start-Sleep 3
$t = Start-Tunnel; Log "tunnel pid $($t.Id)"
$url = $null
$script:e = $null
$lastCheck = Get-Date

while ($true) {
  if ($p.HasExited) { Log "platform exited ($($p.ExitCode)), restarting"; $p = Start-Platform }
  if ($t.HasExited) { Log "tunnel exited, restarting"; $url = $null; $t = Start-Tunnel }

  # Free quick tunnels can be dropped by Cloudflare; the client then retries a dead link
  # forever and logs "Tunnel not found". Get a new link when that happens. (No HTTP check
  # from this PC: Windows caches failed lookups of a brand-new link for up to 15 minutes.)
  if ($url -and ((Get-Date) - $lastCheck).TotalSeconds -ge 30) {
    $lastCheck = Get-Date
    if (Select-String -Path "$root\tunnel.log" -Pattern "Tunnel not found" -Quiet) {
      Log "public link lost, starting a new tunnel"
      Stop-Process -Id $t.Id -Force -ErrorAction SilentlyContinue
      $url = $null
      Start-Sleep 2
      $t = Start-Tunnel
    }
  }

  if (-not $url -and (Test-Path "$root\tunnel.log")) {
    $m = Select-String -Path "$root\tunnel.log" -Pattern "https://[a-z0-9-]+\.trycloudflare\.com" | Select-Object -Last 1
    if ($m) {
      $url = $m.Matches[0].Value
      Log "public link $url"
      $url | Set-Content -Encoding ascii "$root\PUBLIC-URL.txt"
      "VIGIL dashboard: $url`r`nAdmin token is in $root\platform-data\admin-token.txt" |
        Set-Content -Encoding ascii "C:\Users\Public\Desktop\VIGIL-LINK.txt" -ErrorAction SilentlyContinue
      # The edge on this PC reaches the platform directly; the public link is for people and remote edges.
    }
  }
  if (Test-Path "$upd\vigil-edge.exe") {
    Log "installing new edge build"; Stop-Edge
    Move-Item -Force "$upd\vigil-edge.exe" $edge
  }
  if (Test-Path "$upd\drivers") {
    Log "installing updated drivers"; Stop-Edge
    Copy-Item -Recurse -Force "$upd\drivers\*" "$root\edge\drivers\"
    Remove-Item -Recurse -Force "$upd\drivers"
  }
  if (Test-Path "$upd\devices.json") {
    Log "applying new device list"; Stop-Edge
    try {
      $j = Get-Content $cfg -Raw | ConvertFrom-Json
      $list = Get-Content "$upd\devices.json" -Raw | ConvertFrom-Json
      $j.devices = @($list | ForEach-Object { $_ })
      $j | ConvertTo-Json -Depth 8 | Set-Content -Encoding ascii $cfg
    } catch { Log "device list rejected: $($_.Exception.Message)" }
    Remove-Item -Force "$upd\devices.json"
  }
  if (Test-Path "$upd\restart-edge.flag") {
    Log "restart requested"; Remove-Item -Force "$upd\restart-edge.flag"; Stop-Edge
  }

  # Start the edge once the link is known (or after 60 s fall back to the local platform address)
  if (-not $e -or $e.HasExited) {
    Set-EdgeUplink "http://127.0.0.1:8443" | Out-Null
    if ($e) { Log "edge exited ($($e.ExitCode)), restarting" }
    $e = Start-Edge; Log "edge pid $($e.Id)"
  }
  Start-Sleep 5
}
