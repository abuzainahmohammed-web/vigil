# VIGIL v0.1 site test plan (IPS lab: Windows PCs + Crestron RMC4)

Goal: prove, on real hardware, that VIGIL monitors and controls devices directly and through
a Crestron RMC4, keeps working when the platform or internet is down, and catches up after.

## Set-up

```
 PC-A  VIGIL platform (Node.js 22)  ── http://PC-A:8443 (dashboard)
   ▲  edge sends data and asks for commands (outbound only)
 PC-B  VIGIL Edge (Windows)  ── http://PC-B:8080 (local view, works offline)
   ▲  TCP 47800 (TLS)                  │ TCP / RS-232 (USB adapter)
 RMC4 + VIGIL Crestron agent          IP devices: PJLink projectors/displays, Samsung MDC displays
   │ COM / IR / relay
 serial-only devices driven by the RMC4 room program
```

All on one test LAN/VLAN. PC-C, PC-D… can run more edges for load tests.

## Install

1. **PC-A (platform):** install Node.js 22 LTS. Copy the repository, then in an elevated
   PowerShell: `cd deploy\windows; .\install-platform.ps1 -SiteId ips-lab -SiteName "IPS Lab" -SiteKind control-room -EdgeIds edge-lab-01`.
   Note the admin token and the edge token it prints.
2. **PC-B (edge):** copy `vigil-edge-windows-amd64.exe`, the `drivers` folder and
   `deploy\windows\install-edge.ps1`. Run:
   `.\install-edge.ps1 -EdgeId edge-lab-01 -PlatformUrl http://<PC-A-IP>:8443 -EdgeToken <token>`.
   Note the local token, the RMC4 agent secret and the certificate SHA-256 it prints.
3. **Add devices on PC-B:** edit `C:\ProgramData\Pixora\Vigil\edge\edge.json`, `devices` list.
   Examples (see `edge/config.example.json`):
   - PJLink projector or display: `{"id":"proj-hall","name":"Hall projector","room":"Hall","driver":"generic.pjlink.class1","host":"<ip>","params":{"password":""}}`
   - Samsung display: `{"id":"disp-rec","name":"Reception","room":"Reception","driver":"samsung.mdc.display","host":"<ip>","params":{"displayId":1}}`
   - Serial device on a USB adapter: `"serialPath":"COM3","baud":9600` instead of host.
   Then `Restart-ScheduledTask "VIGIL Edge"` (or stop and start it).
4. **RMC4:** IPS's Crestron programmer builds the agent (see `controller-agents/crestron/README.md`),
   adds it to the room program as in `ExampleControlSystem.cs`, and copies
   `agent.json` (from `agent.example.json`) to `/user/vigil/` with PC-B's IP, the secret and the
   certificate SHA-256.

## Tests and pass criteria

| # | Test | Pass when |
| --- | --- | --- |
| 1 | Open `http://PC-A:8443`, sign in with the admin token | Dashboard loads; edge-lab-01 shows "Edges reporting 1 of 1" |
| 2 | IP devices in `edge.json` | Each appears with name, room and data (power, input, lamp hours) within 60 s |
| 3 | Unplug one IP device | "Device is not responding" warning within ~60 s, header turns amber; after 15 min it becomes critical and, on this control-room site, the header flashes red |
| 4 | Plug it back | Alert resolves by itself; header returns to green if nothing else is open |
| 5 | On / Off buttons for an IP device | Device switches; toast says "done" |
| 6 | RMC4 agent connects | "Control processors 1 of 1", health fields update every 30 s |
| 7 | Serial devices behind the RMC4 | They appear with the state the program publishes; On / Off from the dashboard works through the room program |
| 8 | Unsupported action on the RMC4 (e.g. via the edge API) | Refused with "unsupported"; nothing happens on the device |
| 9 | Unplug PC-B from the network for 10 min, change device states by hand | PC-A raises "No data from edge" (critical) after 5 min; PC-B's local page still shows live state |
| 10 | Reconnect PC-B | Every change made during the outage appears on PC-A; edge alert resolves |
| 11 | Stop the platform on PC-A for 10 min, then start it | No data lost; history for each device is continuous (`/api/devices/<id>/history`) |
| 12 | Reboot the RMC4 | Agent reconnects by itself; no duplicate events |
| 13 | Reboot PC-B | Edge starts at boot (scheduled task) and resumes |
| 14 | Wrong agent secret on the RMC4 | Edge refuses it; warning "controller agent failed authentication" |

Record results in a copy of this table (pass / fail / notes, date, firmware versions).

## Known limits of v0.1

- Network discovery, stream checks and the mobile app are not built yet: devices are added
  in `edge.json` by hand.
- One admin login for the dashboard; user levels (client admin, NOC, technician, room user)
  come with the next platform release.
- The platform test server uses SQLite and plain HTTP on the LAN; production uses PostgreSQL,
  HTTPS and the UAE / KSA cloud regions.
- Windows serial support is new and untested on hardware: test 2 with a USB RS-232 adapter
  before relying on it.
- The Samsung MDC driver is a draft: confirm command codes against Samsung's MDC document
  for your display models.

## What to send back after testing

1. This table filled in.
2. A list of every device model on the test site (brand, model, firmware, how it connects:
   IP / RS-232 / RS-485 / via RMC4), so the next drivers match your real hardware.
3. Edge logs if anything failed: `C:\ProgramData\Pixora\Vigil\edge\data\records\` and the
   scheduled task history.
