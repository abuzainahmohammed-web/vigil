# RMC4 straight to the VIGIL cloud (lab test)

The processor connects out to the dashboard over an encrypted WebSocket on HTTPS port 443
(`wss://<dashboard address>/v1/agent`). There is no edge PC on its network and no inbound
port at the site. SIMPL+ cannot do encryption, so this uses the C# (SIMPL# Pro) agent.

## Files

| File | What it is |
| --- | --- |
| `ControlSystem.cs` | The lab program: a virtual "Lab room" with power and source, and the `vigil` console command |
| `VigilAgent.cs` | The VIGIL agent (cloud WebSocket or edge TCP) |
| `CrestronHealth.cs` | Processor health for heartbeats |

## 1. Enrol the processor (dashboard)

1. Open the dashboard → **Edges & controllers** → **Connect processor to cloud**.
2. Processor ID `rmc4-lab-cloud`, site **IPS lab** → **Enrol processor**.
3. Click **Download agent.json**. The secret is shown only once; if you lose it, use **New secret**.

## 2. Build the program (Visual Studio 2022)

1. **File → New → Project**, search **Crestron**, pick the **SIMPL# Pro** program template for
   **4-Series (.NET 6)**. Name it `VigilRmc4Lab`.
2. Replace the template's `ControlSystem.cs` with the one from this folder.
3. **Project → Add Existing Item…** → add `VigilAgent.cs` and `CrestronHealth.cs`.
4. **Build → Build Solution**. The program file is `VigilRmc4Lab.cpz` in `bin\Debug\net6.0\`
   (or `bin\Release\net6.0\`).

If the build reports errors, send a screenshot of the Error List.

## 3. Load it on the RMC4 (Crestron Toolbox)

1. **File Manager** → the RMC4 → open the `USER` folder → create a folder `vigil` → copy
   `agent.json` into it (`/user/vigil/agent.json`).
2. **Program** (Program Manager / Load Program) → **slot 2** → send `VigilRmc4Lab.cpz`.
   Slot 1 keeps the SIMPL test program.
3. **Text Console** to the RMC4, type `vigil`. Within a few seconds it should show
   `connected: True`.

## 4. Test

- Dashboard → **Edges & controllers**: `rmc4-lab-cloud` shows **Connected · direct to cloud**.
- **Devices** → **Lab room** → **Power on / Power off**. The console prints
  `VIGIL command: power.on` and `vigil` shows the new state.
- In the Text Console type `vigil off` or `vigil source hdmi2`: the dashboard updates.
- Pull the RMC4's network cable for a minute: the dashboard shows it disconnected, then
  catches up when the cable is back.

## When the lab link changes

The free lab link changes each time the lab PC restarts. Put the new address (from
`VIGIL-LINK.txt`, with `https://` changed to `wss://` and `/v1/agent` added) in `CloudUrl` in
`/user/vigil/agent.json`. The agent re-reads the file before each reconnect, so no
recompiling is needed.

If the console shows a certificate error, the processor's certificate store is out of date:
update the firmware, or for the lab only add `"SkipCertCheck": true` to `agent.json`.
