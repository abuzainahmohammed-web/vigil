<#
  VIGIL one-PC online lab: platform + public HTTPS link (Cloudflare quick tunnel) + edge.
  Run by VIGIL-Lab-Setup.cmd (which asks Windows for administrator rights).
  Safe to run again: keeps existing data, tokens and secrets.
#>
$ErrorActionPreference = "Stop"
[Net.ServicePointManager]::SecurityProtocol = [Net.SecurityProtocolType]::Tls12
$ProgressPreference = "SilentlyContinue"

$kit   = Split-Path -Parent $PSScriptRoot          # ...\VIGIL-lab-kit
$root  = "C:\ProgramData\Pixora\Vigil"
$log   = "$root\setup.log"
New-Item -ItemType Directory -Force -Path $root, "$root\bin", "$root\edge", "$root\edge\data", "$root\edge\cert", "$root\platform-data" | Out-Null
Start-Transcript -Path $log -Append | Out-Null
function Step($m) { Write-Host ""; Write-Host "== $m" -ForegroundColor Cyan }

try {
  # 0. Stop a running lab first: Windows locks the files of running programs
  Step "Stopping the running lab (if any)"
  Stop-ScheduledTask -TaskName "VIGIL Lab" -ErrorAction SilentlyContinue
  Get-Process vigil-edge, cloudflared -ErrorAction SilentlyContinue | Stop-Process -Force
  Get-CimInstance Win32_Process -Filter "Name='node.exe'" | Where-Object { $_.ExecutablePath -like "$root*" } | ForEach-Object { Stop-Process -Id $_.ProcessId -Force }
  Start-Sleep -Seconds 2

  # 1. Node.js (portable, private to VIGIL; does not change any other software)
  Step "Node.js"
  $node = "$root\node\node.exe"
  if (-not (Test-Path $node)) {
    $sums = (Invoke-WebRequest -UseBasicParsing "https://nodejs.org/dist/latest-v22.x/SHASUMS256.txt").Content
    $line = ($sums -split "`n") | Where-Object { $_ -match "node-v22\.[0-9.]+-win-x64\.zip$" } | Select-Object -First 1
    $file = ($line -split "\s+")[1]; $hash = ($line -split "\s+")[0]
    Write-Host "Downloading $file"
    Invoke-WebRequest -UseBasicParsing "https://nodejs.org/dist/latest-v22.x/$file" -OutFile "$root\node.zip"
    if ((Get-FileHash "$root\node.zip" -Algorithm SHA256).Hash.ToLower() -ne $hash.ToLower()) { throw "Node.js download checksum mismatch" }
    Expand-Archive -Force "$root\node.zip" "$root\node-tmp"
    Move-Item (Get-ChildItem "$root\node-tmp" -Directory | Select-Object -First 1).FullName "$root\node"
    Remove-Item -Recurse -Force "$root\node-tmp", "$root\node.zip"
  }
  Write-Host "Node.js $(& $node -v)"

  # 2. Cloudflare tunnel client
  Step "Cloudflare tunnel client"
  $cf = "$root\bin\cloudflared.exe"
  if (-not (Test-Path $cf)) {
    Invoke-WebRequest -UseBasicParsing "https://github.com/cloudflare/cloudflared/releases/latest/download/cloudflared-windows-amd64.exe" -OutFile $cf
  }
  Write-Host (& $cf --version)

  # 3. Platform files and first-time enrolment
  Step "Platform"
  Copy-Item -Recurse -Force "$kit\platform" "$root\"
  $pdata = "$root\platform-data"
  $edgeTokenFile = "$pdata\edge-lab-01.token"
  if (-not (Test-Path "$pdata\vigil.db")) {
    Push-Location "$root\platform"
    & $node --no-warnings src/main.ts add-site ips-lab "IPS Lab" control-room --data $pdata
    $out = & $node --no-warnings src/main.ts add-edge edge-lab-01 ips-lab --data $pdata
    Pop-Location
    ($out | Select-Object -Last 1).Trim() | Set-Content -Encoding ascii $edgeTokenFile
  }
  if (-not (Test-Path "$pdata\admin-token.txt")) {
    $b = New-Object byte[] 24; [Security.Cryptography.RandomNumberGenerator]::Create().GetBytes($b)
    ([Convert]::ToBase64String($b) -replace '[+/=]', 'x') | Set-Content -Encoding ascii "$pdata\admin-token.txt"
  }

  # 4. Edge files, certificate and config
  Step "Edge"
  Copy-Item -Force "$kit\vigil-edge-windows-amd64.exe" "$root\bin\vigil-edge.exe"
  Copy-Item -Recurse -Force "$kit\drivers" "$root\edge\"
  $ip = (Get-NetIPAddress -AddressFamily IPv4 | Where-Object { $_.IPAddress -notlike "127.*" -and $_.IPAddress -notlike "169.254.*" -and $_.PrefixOrigin -ne "WellKnown" } |
         Sort-Object -Property InterfaceMetric | Select-Object -First 1).IPAddress
  if (-not (Test-Path "$root\edge\cert\edge-cert.pem")) {
    & "$root\bin\vigil-edge.exe" -gen-cert "$root\edge\cert" -cert-host $ip | Tee-Object -FilePath "$root\edge\cert\fingerprint.txt"
  }
  $pin = (Get-Content "$root\edge\cert\fingerprint.txt" | Select-Object -Last 1).Trim()

  $cfgPath = "$root\edge\edge.json"
  if (-not (Test-Path $cfgPath)) {
    $r = New-Object byte[] 24; [Security.Cryptography.RandomNumberGenerator]::Create().GetBytes($r)
    $secret = [Convert]::ToBase64String($r) -replace '[+/=]', 'x'
    $r2 = New-Object byte[] 18; [Security.Cryptography.RandomNumberGenerator]::Create().GetBytes($r2)
    $local = [Convert]::ToBase64String($r2) -replace '[+/=]', 'x'
    $cfg = [ordered]@{
      edgeId = "edge-lab-01"; dataDir = "$root\edge\data"; retentionDays = 30; driversDir = "$root\edge\drivers"
      httpListen = "0.0.0.0:8080"; localToken = $local
      uplink = [ordered]@{ url = "http://127.0.0.1:8443"; token = (Get-Content $edgeTokenFile).Trim() }
      controllers = [ordered]@{ listen = "0.0.0.0:47800"; certFile = "$root\edge\cert\edge-cert.pem"; keyFile = "$root\edge\cert\edge-key.pem"; heartbeat = 30; agents = @{ "rmc4-lab" = $secret } }
      devices = @()
    }
    $cfg | ConvertTo-Json -Depth 6 | Set-Content -Encoding ascii $cfgPath
    # RMC4 agent settings file, ready to copy to /user/vigil/agent.json on the processor
    [ordered]@{ EdgeHost = $ip; EdgePort = 47800; AgentId = "rmc4-lab"; Secret = $secret; UseTls = $true; PinnedCertSha256 = $pin; Model = "RMC4"; SeqFile = "/user/vigil/seq.txt" } |
      ConvertTo-Json | Set-Content -Encoding ascii "$root\rmc4-agent.json"
  }

  # LAN-only token listener for the RMC4's SIMPL+ agent (cannot do TLS/HMAC); only from the RMC4's IP
  $rmc4Ip = "192.168.1.102"
  $j = Get-Content $cfgPath -Raw | ConvertFrom-Json
  if (-not $j.controllers.plainListen) {
    $j.controllers | Add-Member -Force -NotePropertyName plainListen -NotePropertyValue "0.0.0.0:47801"
    $j.controllers | Add-Member -Force -NotePropertyName plainAgents -NotePropertyValue ([pscustomobject]@{ "rmc4-lab" = $rmc4Ip })
    $j | ConvertTo-Json -Depth 8 | Set-Content -Encoding ascii $cfgPath
    Write-Host "RMC4 token listener enabled on 47801 for $rmc4Ip"
  }
  New-NetFirewallRule -DisplayName "VIGIL RMC4 agent (TCP 47801, RMC4 only)" -Direction Inbound -Protocol TCP -LocalPort 47801 -RemoteAddress $rmc4Ip -Action Allow -Profile Any -ErrorAction SilentlyContinue | Out-Null

  # Device list shipped with the kit (lab\devices.json) replaces the edge's list
  if (Test-Path "$PSScriptRoot\devices.json") {
    $j = Get-Content $cfgPath -Raw | ConvertFrom-Json
    $list = Get-Content "$PSScriptRoot\devices.json" -Raw | ConvertFrom-Json
    $j.devices = @($list | ForEach-Object { $_ })
    $j | ConvertTo-Json -Depth 8 | Set-Content -Encoding ascii $cfgPath
    Write-Host "Device list applied: $($j.devices.Count) device(s)"
  }

  # 5. Firewall (LAN only) and the background runner
  Step "Firewall and startup task"
  New-NetFirewallRule -DisplayName "VIGIL controller agents (TCP 47800)" -Direction Inbound -Protocol TCP -LocalPort 47800 -Action Allow -Profile Domain,Private -ErrorAction SilentlyContinue | Out-Null
  New-NetFirewallRule -DisplayName "VIGIL edge local page (TCP 8080)" -Direction Inbound -Protocol TCP -LocalPort 8080 -Action Allow -Profile Domain,Private -ErrorAction SilentlyContinue | Out-Null
  Copy-Item -Force "$PSScriptRoot\lab-run.ps1" "$root\lab-run.ps1"
  $action = New-ScheduledTaskAction -Execute "powershell.exe" -Argument "-NoProfile -ExecutionPolicy Bypass -WindowStyle Hidden -File `"$root\lab-run.ps1`""
  $settings = New-ScheduledTaskSettingsSet -RestartCount 999 -RestartInterval (New-TimeSpan -Minutes 1) -ExecutionTimeLimit ([TimeSpan]::Zero) -StartWhenAvailable -AllowStartIfOnBatteries -DontStopIfGoingOnBatteries
  Register-ScheduledTask -TaskName "VIGIL Lab" -Action $action -Trigger (New-ScheduledTaskTrigger -AtStartup) -Settings $settings -User "SYSTEM" -RunLevel Highest -Force | Out-Null
  Start-ScheduledTask -TaskName "VIGIL Lab"

  Step "Waiting for the public link (up to 90 s)"
  $urlFile = "$root\PUBLIC-URL.txt"
  Remove-Item $urlFile -ErrorAction SilentlyContinue
  for ($i = 0; $i -lt 45 -and -not (Test-Path $urlFile); $i++) { Start-Sleep 2 }
  $url = if (Test-Path $urlFile) { (Get-Content $urlFile).Trim() } else { "(not ready yet: see $root\lab.log)" }

  $summary = @"
VIGIL lab is running.

Dashboard (online):   $url
Admin token (sign in): $((Get-Content "$pdata\admin-token.txt").Trim())
Edge local page (LAN): http://${ip}:8080
RMC4 settings file:    $root\rmc4-agent.json   (copy to /user/vigil/agent.json on the RMC4)
Edge config:           $cfgPath   (add devices here, then restart: Restart-ScheduledTask 'VIGIL Lab')

The online link changes when this PC restarts; the current one is always in
$urlFile and on the Public Desktop (VIGIL-LINK.txt).
"@
  $summary | Set-Content -Encoding utf8 "$root\LAB-SUMMARY.txt"
  Copy-Item -Force "$root\LAB-SUMMARY.txt" "$kit\LAB-SUMMARY.txt"
  Write-Host ""; Write-Host $summary -ForegroundColor Green
}
catch {
  Write-Host ""; Write-Host "SETUP FAILED: $($_.Exception.Message)" -ForegroundColor Red
  "SETUP FAILED: $($_.Exception.Message)`n$($_.ScriptStackTrace)" | Set-Content -Encoding utf8 "$kit\LAB-SETUP-ERROR.txt"
}
finally {
  Stop-Transcript | Out-Null
  Copy-Item -Force $log "$kit\setup.log" -ErrorAction SilentlyContinue
}
