<#
  VIGIL one-PC online lab: platform + public HTTPS link (Cloudflare quick tunnel) + the VIGIL Edge program.
  Run by VIGIL-Lab-Setup.cmd (which asks Windows for administrator rights).
  Safe to run again: keeps existing data, tokens and secrets.
#>
$ErrorActionPreference = "Stop"
[Net.ServicePointManager]::SecurityProtocol = [Net.SecurityProtocolType]::Tls12
$ProgressPreference = "SilentlyContinue"

$kit   = Split-Path -Parent $PSScriptRoot          # ...\VIGIL-lab-kit
$root  = "C:\ProgramData\Pixora\Vigil"
$log   = "$root\setup.log"
New-Item -ItemType Directory -Force -Path $root, "$root\bin", "$root\edge", "$root\platform-data" | Out-Null
Start-Transcript -Path $log -Append | Out-Null
function Step($m) { Write-Host ""; Write-Host "== $m" -ForegroundColor Cyan }

try {
  # 0. Stop a running lab first: Windows locks the files of running programs
  Step "Stopping the running lab (if any)"
  Stop-ScheduledTask -TaskName "VIGIL Lab" -ErrorAction SilentlyContinue
  Stop-ScheduledTask -TaskName "VIGIL Edge" -ErrorAction SilentlyContinue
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

  # 4. Lab runner: platform + public link (the edge is a separate program since v0.5)
  Step "Lab runner (platform and public link)"
  Copy-Item -Force "$PSScriptRoot\lab-run.ps1" "$root\lab-run.ps1"
  $action = New-ScheduledTaskAction -Execute "powershell.exe" -Argument "-NoProfile -ExecutionPolicy Bypass -WindowStyle Hidden -File `"$root\lab-run.ps1`""
  $settings = New-ScheduledTaskSettingsSet -RestartCount 999 -RestartInterval (New-TimeSpan -Minutes 1) -ExecutionTimeLimit ([TimeSpan]::Zero) -StartWhenAvailable -AllowStartIfOnBatteries -DontStopIfGoingOnBatteries
  Register-ScheduledTask -TaskName "VIGIL Lab" -Action $action -Trigger (New-ScheduledTaskTrigger -AtStartup) -Settings $settings -User "SYSTEM" -RunLevel Highest -Force | Out-Null
  Start-ScheduledTask -TaskName "VIGIL Lab"

  # 5. VIGIL Edge (the real Windows edge program), linked to this platform
  Step "VIGIL Edge"
  $old = "$root\edge\edge.json"
  if (-not (Test-Path $old)) {
    # First lab on this PC: give the edge the identity the platform enrolled above.
    $r = New-Object byte[] 24; [Security.Cryptography.RandomNumberGenerator]::Create().GetBytes($r)
    $secret = [Convert]::ToBase64String($r) -replace '[+/=]', 'x'
    [ordered]@{ edgeId = "edge-lab-01"; uplink = [ordered]@{ url = "http://127.0.0.1:8443"; token = (Get-Content $edgeTokenFile).Trim() }
      controllers = [ordered]@{ agents = @{ "rmc4-lab" = $secret }; plainAgents = @{ "rmc4-lab" = "192.168.1.102" } }; devices = @() } |
      ConvertTo-Json -Depth 6 | Set-Content -Encoding ascii $old
  }
  if (Test-Path "$PSScriptRoot\devices.json") {
    $j = Get-Content $old -Raw | ConvertFrom-Json
    if (-not $j.devices -or $j.devices.Count -eq 0) {
      $j.devices = @(Get-Content "$PSScriptRoot\devices.json" -Raw | ConvertFrom-Json | ForEach-Object { $_ })
      $j | ConvertTo-Json -Depth 8 | Set-Content -Encoding ascii $old
    }
  }
  & "$kit\vigil-edge-windows-amd64.exe" install -import $old -quiet
  if ($LASTEXITCODE -ne 0) { throw "VIGIL Edge installation failed (see above)" }
  $ip = (Get-NetIPAddress -AddressFamily IPv4 | Where-Object { $_.IPAddress -notlike "127.*" -and $_.IPAddress -notlike "169.254.*" -and $_.PrefixOrigin -ne "WellKnown" } |
         Sort-Object -Property InterfaceMetric | Select-Object -First 1).IPAddress

  Step "Waiting for the public link (up to 90 s)"
  $urlFile = "$root\PUBLIC-URL.txt"
  Remove-Item $urlFile -ErrorAction SilentlyContinue
  for ($i = 0; $i -lt 45 -and -not (Test-Path $urlFile); $i++) { Start-Sleep 2 }
  $url = if (Test-Path $urlFile) { (Get-Content $urlFile).Trim() } else { "(not ready yet: see $root\lab.log)" }

  $summary = @"
VIGIL lab is running.

Dashboard (online):   $url
Admin token (sign in): $((Get-Content "$pdata\admin-token.txt").Trim())
Edge console (this PC): http://localhost:8080   (from the network: http://${ip}:8080)
Edge settings:          C:\ProgramData\Pixora\VIGIL Edge\edge.json   (change devices in the console instead)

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
