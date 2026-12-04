# VIGIL Controller Protocol (VCP) v1

The protocol between a **VIGIL Controller Agent** (running inside a Crestron, Q-SYS,
Extron, AMX, Control4 or RTI processor) and a **VIGIL Edge / Agent** on the same site.

## Why plain TCP + JSON lines

Every target platform can open a raw TCP socket from its scripting environment, but
WebSocket and MQTT support is uneven. VCP therefore uses:

- **Transport:** TCP, default port `47800`. TLS is used whenever the platform supports a
  TLS client socket (Crestron 4-Series, Q-SYS, Extron). On platforms without TLS the
  connection must run on the isolated AV control VLAN; every session is still
  authenticated with HMAC (below).
- **Framing:** one JSON object per line, UTF-8, terminated by `\n`. Max line 64 KiB.
- **Direction:** the agent always connects out to the edge (no inbound port on the processor).

## Session

```
edge  -> agent  {"t":"challenge","nonce":"<32 hex chars>","v":1}
agent -> edge   {"t":"hello","agent":"cp4-boardroom-14","platform":"crestron",
                 "model":"CP4N","fw":"2.8xxx","agentVersion":"0.1.0",
                 "mac":"<hex HMAC-SHA256(agentSecret, nonce)>"}
edge  -> agent  {"t":"welcome","session":"<id>","hb":30,"lastSeq":118}
```

- `agentSecret` is issued per agent when it is enrolled in VIGIL (shown once, as a QR code
  or string the programmer pastes into the program parameters).
- `lastSeq` is the highest sequence number the edge has stored from this agent. The agent
  drops everything up to it from its buffer and replays the rest.
- If `mac` is wrong the edge sends `{"t":"error","code":"auth"}` and closes.

## Messages from agent to edge

Every agent message except `hello` carries `seq` (monotonic per agent, persists across
reboots when the platform has storage) and `ts` (Unix ms, processor clock).

| `t` | Purpose | Fields |
| --- | --- | --- |
| `hb` | Heartbeat every `hb` seconds | `health`: `{cpu, ramFreeKb, uptime, programState, ports:[{id, kind, state}]}` |
| `devices` | Devices the room program controls | `list`: `[{id, name, class, port, vendor, model}]` |
| `state` | Data points for one device | `dev`, `dp`: `{power:"on", input:"hdmi2", ...}` |
| `event` | Something happened | `dev`, `sev` (`info`/`warning`/`critical`), `code`, `msg` |
| `ack` | Result of a command | `id`, `ok`, `msg` |

Replayed messages (sent after a reconnect) carry `"replay":true` and their original `ts`.

## Messages from edge to agent

| `t` | Purpose | Fields |
| --- | --- | --- |
| `cmd` | Ask the room program to act | `id`, `dev`, `action` (e.g. `power.off`), `args` |
| `ackseq` | Agent may drop its buffer up to `seq` | `seq` |
| `ping` | Liveness check | none; agent replies `{"t":"pong"}` |

## Rules

1. The agent never opens a device port the room program owns. It mirrors state the program
   shares and exposes **named actions** the programmer chooses.
2. Commands the program does not implement are answered with `ack ok:false msg:"unsupported"`.
3. Agents buffer at least 500 messages while disconnected (more if the platform has storage).
4. Data point names and device classes follow `contracts/capabilities.json`.
