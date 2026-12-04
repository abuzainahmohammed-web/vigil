# VIGIL platform v0.1

Node.js 22.18+ only, no npm packages. Receives data from edges, keeps the device registry,
raises and resolves alerts, computes the status header colour, queues commands for edges,
and serves the web dashboard and the API.

```bash
npm test
node --no-warnings src/main.ts add-site <id> "<name>" <corporate|control-room|sovereign|education|residential>
node --no-warnings src/main.ts add-edge <edge-id> <site-id>
node --no-warnings src/main.ts serve --port 8443 --data ./data
```

## API (admin bearer token)

| Method | Path | Purpose |
| --- | --- | --- |
| GET | `/api/status` | Header level and counts, devices online, edges reporting |
| GET/POST | `/api/sites` | List / create sites |
| GET/POST | `/api/edges` | List / enrol edges (POST returns the edge token once) |
| GET | `/api/devices`, `/api/devices/<id>/history` | Devices with latest data; raw history |
| GET | `/api/controllers` | Control processors and their health |
| GET | `/api/alerts?status=active\|all` | Alerts, most severe first |
| POST | `/api/alerts/<id>/ack`, `/api/alerts/<id>/resolve` | Acknowledge / resolve |
| POST | `/api/commands` | `{edge, device, action, args}` queue a command |
| GET | `/api/commands/<id>` | Command status: queued, sent, ok, failed, expired |

Edge endpoints (edge bearer token): `POST /v1/ingest`, `GET /v1/edge/commands?wait=25`,
`POST /v1/edge/commands/<id>/result`.

## Alert rules in v0.1

Device not responding (warning, critical after 15 min) · light source over 18,000 h ·
stream down / degraded · controller agent disconnected · warning and critical events from
drivers and agents · edge silent for 5 min (critical). Header: green, blue, amber, red,
flashing red for a critical alert on a control-room or sovereign site.

## Next

User levels and SSO, PostgreSQL/TimescaleDB, MQTT ingest, HTTPS, tickets and SLAs,
notifications (email, SMS, WhatsApp, Teams), Arabic UI, driver library service.
