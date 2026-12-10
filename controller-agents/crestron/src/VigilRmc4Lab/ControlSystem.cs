// VIGIL lab test program for a Crestron 4-Series processor (RMC4, CP4, MC4).
//
// Connects the processor straight to the VIGIL cloud and exposes one virtual "Lab room"
// device with power and source, so the whole path can be tested without any real AV gear:
//
//   dashboard  Power on/off  ->  cloud  ->  this program  ->  state back to the dashboard
//
// Settings come from /user/vigil/agent.json (download it from the dashboard: Edges &
// controllers -> Connect processor to cloud). Nothing secret is compiled in.
//
// Console commands (Toolbox -> Text Console):
//   vigil              status
//   vigil on | off     change the room locally, as a button press would
//   vigil source X     change the source locally
//
// Build: Visual Studio 2022 + Crestron SIMPL# Pro 4-Series (.NET 6) template; add
// VigilAgent.cs and CrestronHealth.cs to the project (see README-RMC4-CLOUD.md).

using System;
using System.Collections.Generic;
using System.IO;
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
        private bool _power;
        private string _source = "none";
        private string _status = "starting";

        public ControlSystem() : base() { }

        public override void InitializeSystem()
        {
            CrestronConsole.AddNewConsoleCommand(OnConsole, "vigil", "VIGIL lab: vigil | vigil on | vigil off | vigil source <name>", ConsoleAccessLevelEnum.AccessOperator);
            try
            {
                var path = Array.Find(SettingsPaths, File.Exists);
                if (path == null)
                {
                    _status = "missing " + SettingsPaths[0] + " (download agent.json from the VIGIL dashboard)";
                    ErrorLog.Error("VIGIL: " + _status);
                    return;
                }
                var settings = VigilAgentSettings.FromFile(path);
                if (string.IsNullOrEmpty(settings.Firmware)) settings.Firmware = InitialParametersClass.FirmwareVersion;
                if (string.IsNullOrEmpty(settings.Model)) settings.Model = InitialParametersClass.ControllerPromptName;
                if (string.IsNullOrEmpty(settings.SeqFile)) settings.SeqFile = Path.Combine(Path.GetDirectoryName(path) ?? "/user/vigil", "seq.txt");

                _vigil = new VigilAgent(settings)
                {
                    HealthProvider = CrestronHealth.Read,
                    Log = msg => { _status = msg; ErrorLog.Notice(msg); CrestronConsole.PrintLine(msg); }
                };
                _vigil.CommandReceived += OnCommand;
                _vigil.RegisterDevice(RoomId, "Lab room", "Room", "virtual", "Crestron", settings.Model);
                Publish();
                _vigil.Start();
                _status = "connecting to " + settings.CloudUrl;
            }
            catch (Exception e)
            {
                _status = "setup failed: " + e.Message;
                ErrorLog.Error("VIGIL " + _status);
            }
        }

        private void Publish()
        {
            _vigil?.PublishState(RoomId, new Dictionary<string, object>
            {
                ["power"] = _power ? "on" : "off",
                ["input"] = _source,
                ["online"] = true
            });
        }

        private void OnCommand(VigilCommand cmd)
        {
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
            CrestronConsole.PrintLine("VIGIL command: " + cmd.Action);
            Publish();
        }

        private void OnConsole(string args)
        {
            var a = (args ?? "").Trim();
            if (a == "on" || a == "off") { _power = a == "on"; Publish(); }
            else if (a.StartsWith("source ")) { _source = a.Substring(7).Trim(); Publish(); }
            CrestronConsole.ConsoleCommandResponse("VIGIL: {0}\r\nconnected: {1}\r\nroom power: {2}, source: {3}\r\n",
                _status, _vigil != null && _vigil.Connected, _power ? "on" : "off", _source);
        }
    }
}
