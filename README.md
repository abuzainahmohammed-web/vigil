# VIGIL by Pixora

Vendor-neutral monitoring and control for AV, control rooms, security and smart buildings.
Cloud (UAE and KSA regions), hybrid, or fully offline on-prem.

Product and architecture spec: see the shared "AV Fleet Monitoring Platform — Product &
Architecture Spec" document.

## Repository layout

| Folder | What it is | Status (v0.1) |
| --- | --- | --- |
| `contracts/` | Driver schema, capability model, VIGIL Controller Protocol (VCP v1) | Done, v0.1 |
| `edge/` | VIGIL Edge / Agent runtime (Go, one binary for ARM64, x86, Windows) | Core working and tested |
| `drivers/` | Declarative device drivers, one folder per vendor | PJLink (beta), Samsung MDC (draft) |
| `controller-agents/crestron/` | Crestron 4-Series agent (C#, .NET 6) | Written, needs build and test on a processor |
| `tools/agent-sim/` | Simulated controller agent for testing edges without hardware | Working |
| `platform/` | Cloud / on-prem services | Next |
| `web/`, `mobile/` | Web app and mobile app | Next (UI prototype exists as a design canvas) |

## Quick start (edge on a laptop, no hardware)

```bash
cd edge && go test ./... && go build -o vigil-edge ./cmd/vigil-edge
./vigil-edge -config config.example.json          # local UI on http://127.0.0.1:8080
node ../tools/agent-sim/agent-sim.mjs --agent cp4-sim --secret change-me
curl -s 127.0.0.1:8080/api/status
curl -s -X POST -H 'Authorization: Bearer change-me-local' \
     127.0.0.1:8080/api/devices/cp4-sim/display -d '{"action":"power.on"}'
```

Cross-compile for the Pixora edge box: `GOOS=linux GOARCH=arm64 go build ./cmd/vigil-edge`.

## Engineering rules

- Contracts first: change `contracts/` before code that depends on it.
- Drivers are written only from published protocol documents, partner SDKs, or captures of
  equipment the client owns. No decompiling of vendor or competitor software.
- Every driver and agent is versioned and must pass its tests before it is marked certified.
