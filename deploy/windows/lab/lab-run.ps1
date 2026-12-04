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

Log "runner starting"
$p = Start-Platform; Log "platform pid $($p.Id)"
Start-Sleep 3
$t = Start-Tunnel; Log "tunnel pid $($t.Id)"
$url = $null
$e = $null

while ($true) {
  if ($p.HasExited) { Log "platform exited ($($p.ExitCode)), restarting"; $p = Start-Platform }
  if ($t.HasExited) { Log "tunnel exited, restarting"; $url = $null; $t = Start-Tunnel }

  if (-not $url -and (Test-Path "$root\tunnel.log")) {
    $m = Select-String -Path "$root\tunnel.log" -Pattern "https://[a-z0-9-]+\.trycloudflare\.com" | Select-Object -Last 1
    if ($m) {
      $url = $m.Matches[0].Value
      Log "public link $url"
      $url | Set-Content -Encoding ascii "$root\PUBLIC-URL.txt"
      "VIGIL dashboard: $url`r`nAdmin token is in $root\platform-data\admin-token.txt" |
        Set-Content -Encoding ascii "C:\Users\Public\Desktop\VIGIL-LINK.txt" -ErrorAction SilentlyContinue
      if ((Set-EdgeUplink $url) -and $e -and -not $e.HasExited) { Log "uplink changed, restarting edge"; Stop-Process -Id $e.Id -Force; $e = $null }
    }
  }
  # Start the edge once the link is known (or after 60 s fall back to the local platform address)
  if ((-not $e -or $e.HasExited) -and ($url -or ((Get-Date) - (Get-Process -Id $PID).StartTime).TotalSeconds -gt 60)) {
    if (-not $url) { Set-EdgeUplink "http://127.0.0.1:8443" | Out-Null; Log "no public link yet, edge uses the local address" }
    if ($e) { Log "edge exited ($($e.ExitCode)), restarting" }
    $e = Start-Edge; Log "edge pid $($e.Id)"
  }
  Start-Sleep 5
}
