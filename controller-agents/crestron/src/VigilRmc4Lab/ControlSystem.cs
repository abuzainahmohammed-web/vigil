// VIGIL lab program for a Crestron 4-Series processor (RMC4, CP4, MC4).
//
// Connects the processor straight to the VIGIL cloud and:
//   * reports processor health (CPU, memory, uptime) every heartbeat
//   * reports the live state of its own ports: relays, digital inputs / versiports, COM and IR
//     (relays can be closed, opened and pulsed from the dashboard)
//   * scans its network on request and watches the devices you add from the dashboard
//   * exposes one virtual "Lab room" with power and source, for control tests
//
// Settings come from /user/vigil/agent.json (download it from the dashboard: Edges &
// controllers -> Connect processor to cloud). Nothing secret is compiled in.
//
// Console commands (Toolbox -> Text Console):
//   vigil                 status
//   vigil on | off        change the room locally, as a button press would
//   vigil source X        change the source locally
//   vigil scan            scan the network now
//   vigil relay N on|off  close or open relay N locally

using System;
using System.Collections.Generic;
using System.IO;
using IPAddress = System.Net.IPAddress; // Crestron.SimplSharp also has an IPAddress type
using System.Threading.Tasks;
using Crestron.SimplSharp;
using Crestron.SimplSharpPro;
using Pixora.Vigil.Agent;
using Pixora.Vigil.Crestron;

namespace VigilRmc4Lab
{
    public class ControlSystem : CrestronControlSystem
    {
        // First file found wins. /user is the usual place; /nvram is the fallback on some firmware.
        private static readonly string[] SettingsPaths = { "/user/vigil/agent.json", "/nvram/vigil/agent.json" };
        private const string RoomId = "room";
        private VigilAgent _vigil;
        private NetworkMonitor _net;
        private bool _power;
        private string _source = "none";
        private string _status = "starting";
        private readonly Dictionary<uint, Relay> _relays = new Dictionary<uint, Relay>();
        private readonly Dictionary<string, long> _comRx = new Dictionary<string, long>();
        private readonly List<string> _portSummary = new List<string>();

        public ControlSystem() : base() { }

        public override void InitializeSystem()
        {
            // Console help must stay under 80 characters, or the processor refuses the command.
            try { CrestronConsole.AddNewConsoleCommand(OnConsole, "vigil", "VIGIL: vigil [on|off|scan|source X|relay N on|off]", ConsoleAccessLevelEnum.AccessOperator); }
            catch (Exception e) { ErrorLog.Warn("VIGIL: console command not added: " + e.Message); }
            try
            {
                var path = Array.Find(SettingsPaths, File.Exists);
                if (path == null)
                {
                    _status = "missing " + SettingsPaths[0] + " (download agent.json from the VIGIL dashboard)";
                    ErrorLog.Error("VIGIL: " + _status);
                    return;
                }
                var dir = Path.GetDirectoryName(path) ?? "/user/vigil";
                var settings = VigilAgentSettings.FromFile(path);
                if (string.IsNullOrEmpty(settings.Firmware)) settings.Firmware = InitialParametersClass.FirmwareVersion;
                if (string.IsNullOrEmpty(settings.Model)) settings.Model = InitialParametersClass.ControllerPromptName;
                if (string.IsNullOrEmpty(settings.SeqFile)) settings.SeqFile = Path.Combine(dir, "seq.txt");

                _vigil = new VigilAgent(settings)
                {
                    HealthProvider = CrestronHealth.Read,
                    Log = msg => { _status = msg; ErrorLog.Notice(msg); CrestronConsole.PrintLine(msg); }
                };
                _vigil.CommandReceived += OnCommand;
                _vigil.RegisterDevice(RoomId, "Lab room", "Room", "virtual", "Crestron", settings.Model);
                PublishRoom();
                SetupPorts();

                _net = new NetworkMonitor(_vigil, Path.Combine(dir, "monitor.json"), msg => { ErrorLog.Notice(msg); CrestronConsole.PrintLine(msg); })
                {
                    LocalNetworks = CrestronNetworks
                };
                _net.Start();
                _vigil.Start();
                _status = "connecting to " + settings.CloudUrl;
            }
            catch (Exception e)
            {
                _status = "setup failed: " + e.Message;
                ErrorLog.Error("VIGIL " + _status);
            }
        }

        // ---------- the processor's own ports ----------

        private void SetupPorts()
        {
            Try("relays", () =>
            {
                for (uint i = 1; i <= NumberOfRelayPorts; i++)
                {
                    var n = i;
                    var r = RelayPorts[n];
                    var ok = r.Register() == eDeviceRegistrationUnRegistrationResponse.Success;
                    _relays[n] = r;
                    Port("port-relay-" + n, "Relay " + n, "Relay");
                    r.StateChange += (relay, args) => PublishPort("port-relay-" + n, relay.State ? "closed" : "open", true);
                    PublishPort("port-relay-" + n, ok ? (r.State ? "closed" : "open") : "not registered", ok);
                    _portSummary.Add("relay " + n);
                }
            });
            Try("digital inputs", () =>
            {
                for (uint i = 1; i <= NumberOfDigitalInputPorts; i++)
                {
                    var n = i;
                    var d = DigitalInputPorts[n];
                    var ok = d.Register() == eDeviceRegistrationUnRegistrationResponse.Success;
                    Port("port-din-" + n, "Digital input " + n, "Digital input");
                    d.StateChange += (input, args) => PublishPort("port-din-" + n, input.State ? "on" : "off", true);
                    PublishPort("port-din-" + n, ok ? (d.State ? "on" : "off") : "not registered", ok);
                    _portSummary.Add("digital input " + n);
                }
            });
            Try("versiports", () =>
            {
                for (uint i = 1; i <= NumberOfVersiPorts; i++)
                {
                    var n = i;
                    var v = VersiPorts[n];
                    var ok = v.Register() == eDeviceRegistrationUnRegistrationResponse.Success;
                    if (ok) v.SetVersiportConfiguration(eVersiportConfiguration.DigitalInput);
                    Port("port-io-" + n, "I/O " + n + " (digital in)", "Digital input");
                    v.VersiportChange += (port, args) =>
                    {
                        if (args.Event == eVersiportEvent.DigitalInChange) PublishPort("port-io-" + n, port.DigitalIn ? "on" : "off", true);
                    };
                    PublishPort("port-io-" + n, ok ? (v.DigitalIn ? "on" : "off") : "not registered", ok);
                    _portSummary.Add("I/O " + n);
                }
            });
            Try("COM ports", () =>
            {
                for (uint i = 1; i <= NumberOfComPorts; i++)
                {
                    var id = "port-com-" + i;
                    var c = ComPorts[i];
                    var ok = c.Register() == eDeviceRegistrationUnRegistrationResponse.Success;
                    Port(id, "COM " + i, "Serial port");
                    _comRx[id] = 0;
                    c.SerialDataReceived += (port, args) =>
                    {
                        long total;
                        lock (_comRx) total = _comRx[id] += (args.SerialData ?? "").Length;
                        _vigil.PublishState(id, new Dictionary<string, object> { ["rxBytes"] = total, ["lastRx"] = DateTime.UtcNow.ToString("o") });
                    };
                    _vigil.PublishState(id, new Dictionary<string, object> { ["state"] = ok ? "ready" : "not registered", ["online"] = ok, ["rxBytes"] = 0 });
                    _portSummary.Add("COM " + i);
                }
            });
            Try("IR ports", () =>
            {
                for (uint i = 1; i <= NumberOfIROutputPorts; i++)
                {
                    var ok = IROutputPorts[i].Register() == eDeviceRegistrationUnRegistrationResponse.Success;
                    Port("port-ir-" + i, "IR " + i, "IR port");
                    _vigil.PublishState("port-ir-" + i, new Dictionary<string, object> { ["state"] = ok ? "ready" : "not registered", ["online"] = ok });
                    _portSummary.Add("IR " + i);
                }
            });
        }

        private void Port(string id, string name, string cls) =>
            _vigil.RegisterDevice(new System.Text.Json.Nodes.JsonObject
            {
                ["id"] = id, ["name"] = name, ["class"] = cls, ["room"] = "Processor ports", ["port"] = id.Replace("port-", ""),
                ["vendor"] = "Crestron", ["type"] = "controller"
            });

        private void PublishPort(string id, string state, bool ok) =>
            _vigil?.PublishState(id, new Dictionary<string, object> { ["state"] = state, ["online"] = ok });

        private void Try(string what, Action a)
        {
            try { a(); }
            catch (Exception e) { ErrorLog.Warn("VIGIL: " + what + " not available: " + e.Message); }
        }

        // The processor's own address and mask, from the Crestron network settings.
        private IList<(IPAddress Address, IPAddress Mask)> CrestronNetworks()
        {
            var list = new List<(IPAddress Address, IPAddress Mask)>();
            try
            {
                var adapter = CrestronEthernetHelper.GetAdapterdIdForSpecifiedAdapterType(EthernetAdapterType.EthernetLANAdapter);
                var ip = CrestronEthernetHelper.GetEthernetParameter(CrestronEthernetHelper.ETHERNET_PARAMETER_TO_GET.GET_CURRENT_IP_ADDRESS, adapter);
                var mask = CrestronEthernetHelper.GetEthernetParameter(CrestronEthernetHelper.ETHERNET_PARAMETER_TO_GET.GET_CURRENT_IP_MASK, adapter);
                if (IPAddress.TryParse(ip, out var a) && IPAddress.TryParse(mask, out var m)) list.Add((a, m));
            }
            catch (Exception e) { ErrorLog.Warn("VIGIL: could not read the network settings: " + e.Message); }
            return list;
        }

        // ---------- commands from VIGIL ----------

        private void OnCommand(VigilCommand cmd)
        {
            CrestronConsole.PrintLine("VIGIL command: " + cmd.Action + " " + cmd.Device);
            if (_net != null && _net.Handle(cmd)) return;
            if (cmd.Device.StartsWith("port-relay-"))
            {
                if (!uint.TryParse(cmd.Device.Substring("port-relay-".Length), out var n) || !_relays.TryGetValue(n, out var r)) { cmd.Respond(false, "no such relay"); return; }
                switch (cmd.Action)
                {
                    case "relay.close": case "power.on": r.Close(); cmd.Respond(true); return;
                    case "relay.open": case "power.off": r.Open(); cmd.Respond(true); return;
                    case "relay.pulse":
                        r.Close();
                        Task.Delay(1000).ContinueWith(_ => r.Open());
                        cmd.Respond(true); return;
                    default: cmd.Respond(false, "unsupported"); return;
                }
            }
            if (cmd.Device != RoomId) { cmd.Respond(false, "unknown device"); return; }
            switch (cmd.Action)
            {
                case "power.on": _power = true; cmd.Respond(true); break;
                case "power.off": _power = false; cmd.Respond(true); break;
                case "input.select":
                    var input = (string)cmd.Args["input"];
                    if (string.IsNullOrEmpty(input)) { cmd.Respond(false, "input missing"); return; }
                    _source = input; cmd.Respond(true); break;
                default: cmd.Respond(false, "unsupported"); return;
            }
            PublishRoom();
        }

        private void PublishRoom()
        {
            _vigil?.PublishState(RoomId, new Dictionary<string, object>
            {
                ["power"] = _power ? "on" : "off",
                ["input"] = _source,
                ["online"] = true
            });
        }

        private void OnConsole(string args)
        {
            var a = (args ?? "").Trim().ToLowerInvariant();
            var parts = a.Split(new[] { ' ' }, StringSplitOptions.RemoveEmptyEntries);
            if (a == "on" || a == "off") { _power = a == "on"; PublishRoom(); }
            else if (a.StartsWith("source ")) { _source = a.Substring(7).Trim(); PublishRoom(); }
            else if (a == "scan") CrestronConsole.ConsoleCommandResponse(_net != null && _net.StartScan() ? "VIGIL: scan started\r\n" : "VIGIL: scan not started (already running or not configured)\r\n");
            else if (parts.Length == 3 && parts[0] == "relay" && uint.TryParse(parts[1], out var n) && _relays.TryGetValue(n, out var r))
            {
                if (parts[2] == "on") r.Close(); else r.Open();
            }
            CrestronConsole.ConsoleCommandResponse("VIGIL: {0}\r\nconnected: {1}\r\nroom power: {2}, source: {3}\r\nports: {4}\r\nwatched devices: {5}{6}\r\n",
                _status, _vigil != null && _vigil.Connected, _power ? "on" : "off", _source,
                _portSummary.Count > 0 ? string.Join(", ", _portSummary) : "none",
                _net != null ? _net.Count : 0, _net != null && _net.Scanning ? " (scan running)" : "");
        }
    }
}
