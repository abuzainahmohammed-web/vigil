# VIGIL Edge / Agent (v0.1)

One Go binary that runs on the Pixora edge box (Linux ARM64), on a server or VM
(Linux x86, Docker), or as a Windows service. Standard library only.

## What works in v0.1

- **Driver engine:** loads declarative drivers (`../drivers`), polls on each driver's
  schedule, keeps the latest data points, runs commands. ASCII and binary (hex + checksum)
  protocols. PJLink password authentication.
- **Transports:** TCP; serial (RS-232, and RS-485 through ports that switch direction in
  hardware) on Linux and Windows (COM ports, USB adapters; Windows backend not yet hardware-tested).
- **Platform link:** sends stored records to `uplink.url` + `/v1/ingest`, and long-polls
  `/v1/edge/commands` so commands from the dashboard reach devices with outbound-only traffic.
- **TLS certificate tool:** `vigil-edge -gen-cert <dir> -cert-host <ip>` writes a certificate and
  prints the SHA-256 that controller agents pin.
- **Controller gateway:** VCP v1 server for Crestron / Q-SYS / Extron / AMX / Control4 / RTI
  agents: HMAC authentication, optional TLS, de-duplication by sequence number, replay after
  reconnect, commands with acknowledgement.
- **Store and forward:** every state change, event and heartbeat goes to daily JSON-lines
  files (30-day retention). The uplink only advances after the platform confirms receipt.
- **Offline-only mode:** leave `uplink.url` empty (sovereign sites): everything works on
  the LAN and history stays on the edge.
- **Local UI and API (no internet needed):** `GET /` status page, `GET /api/status`,
  `POST /api/devices/<id>` or `/api/devices/<agent>/<device>` with
  `{"action":"power.off"}` and the local bearer token.

## Not yet in v0.1 (next steps)

- MQTT uplink (HTTPS batches and command long-polling are used for now), signed config sync from the platform.
- Network discovery engine (mDNS/DNS-SD, SSDP, SDDP, ONVIF WS-Discovery, NMOS, SAP, SNMP, LLDP).
- Stream probes (RTSP, NDI, Dante/AES67, SRT), rules engine, local SMS/SMTP alerts.
- OTA updates, HA pair, running as a native Windows service (a scheduled task is used for now).

## Test

```bash
go vet ./... && go test -race ./...
```

Tests include a simulated PJLink projector (with password), a simulated Crestron-style
agent (auth, state, commands, reconnect replay), and the store's cursor and retention.
