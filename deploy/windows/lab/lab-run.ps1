<#
  VIGIL lab runner (started at boot by the "VIGIL Lab" scheduled task, as SYSTEM).
  Keeps two processes alive: the platform (Node.js) and the Cloudflare quick tunnel that gives
  it a public HTTPS link. The edge is the separate "VIGIL Edge" program (its own task).
#>
$ErrorActionPreference = "Continue"
$root = "C:\ProgramData\Pixora\Vigil"
$log  = "$root\lab.log"
function Log($m) { "$(Get-Date -Format s)  $m" | Add-Content -Encoding utf8 $log }

$node = "$root\node\node.exe"
$cf   = "$root\bin\cloudflared.exe"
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
Log "runner starting"
$p = Start-Platform; Log "platform pid $($p.Id)"
Start-Sleep 3
$t = Start-Tunnel; Log "tunnel pid $($t.Id)"
$url = $null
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
  Start-Sleep 5
}
