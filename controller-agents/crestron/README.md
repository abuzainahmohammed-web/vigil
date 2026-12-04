# VIGIL Controller Agent for Crestron 4-Series (v0.1)

Lets a Crestron 4-Series processor (CP4, CP4N, MC4, PRO4, RMC4, VC-4) report to VIGIL:
processor health, the state of every device the room program controls (including
RS-232/RS-485/IR devices that are not on the network), events, and VIGIL commands as
named actions the programmer chooses.

## Status

Written against VCP v1 and the same message flow the Go edge's tests and the Node
simulator use, but **not yet compiled or run on a Crestron processor** (no Crestron SDK
is available in the build environment). Treat it as a draft until IPS's certified
programmer completes the checklist below.

## Projects

| Project | Contents |
| --- | --- |
| `Pixora.Vigil.Agent` | Platform-neutral VCP client: TLS, HMAC login, buffering and replay, heartbeat, commands. Standard .NET 6 only. |
| `Pixora.Vigil.Crestron` | Crestron glue: `CrestronHealth` (console commands) and `ExampleControlSystem` showing how to add VIGIL to a room program. |

## Build and test checklist (IPS programmer)

1. Visual Studio 2022 with the Crestron SIMPL# Pro SDK for 4-Series (.NET 6, firmware
   2.8003 or later). Check the exact Crestron NuGet package name and version in
   `Pixora.Vigil.Crestron.csproj` against the SDK installed on the workstation.
2. Build both projects; fix any API differences in `CrestronHealth.cs` (console command
   names and output on the installed firmware).
3. Copy `agent.example.json` to the processor as `/user/vigil/agent.json` and fill it in
   (confirm the user-folder path on the installed firmware). On a lab CP4 or RMC4: run `vigil-edge` on a laptop with `controllers.agents` holding the agent id
   and secret, load the program, confirm in `http://<edge>:8080` that the agent connects,
   health updates every heartbeat, and display state changes appear.
4. From the edge API send `power.on`, `power.off`, `input.select` and an unsupported action;
   confirm the program acts and the acks are correct.
5. Pull the network cable for 5 minutes while changing display state; reconnect and confirm
   the edge receives the replayed changes once (no duplicates).
6. Reboot the processor; confirm sequence numbers continue (`/user/vigil/seq.txt`).
7. Enable TLS on the edge and set `PinnedCertSha256`; repeat step 3.

## Rules for integrators

- Never let the agent open a port the room program owns; publish state from the program.
- Keep the agent secret out of compiled code in production (read it from `/user/vigil/`).
- Expose only the actions you are willing to let VIGIL users trigger.
