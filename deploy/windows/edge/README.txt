VIGIL Edge for Windows
======================

Install
  1. Copy this folder to the PC that will watch the site (Windows 10/11 or Server 2016+,
     wired to the AV/IT network).
  2. Double-click VIGIL-Edge-Setup.cmd and click Yes when Windows asks for permission.
  3. The console opens at http://localhost:8080. Create the console password.
  4. Cloud link: enter the VIGIL dashboard address and the pairing code from
     Edges & controllers > Add edge. Skip this for an on-prem-only site.
  5. Network scan > Scan now, then Add the devices you want monitored.

What it installs
  Program:   C:\Program Files\Pixora\VIGIL Edge\vigil-edge.exe
  Settings:  C:\ProgramData\Pixora\VIGIL Edge\  (edge.json, history, drivers, logs)
             Only SYSTEM and Administrators can read this folder.
  Runs as:   the "VIGIL Edge" scheduled task (SYSTEM) at startup, checked every 5 minutes.
  Firewall:  inbound on private/domain networks only: 8080 (console), 47800 (control
             systems), 47801 (Crestron SIMPL+ agents, from their IP only), UDP discovery replies.
  To the cloud it only makes outgoing HTTPS requests.

Remove
  Settings > Apps > VIGIL Edge > Uninstall, or VIGIL-Edge-Uninstall.cmd.
