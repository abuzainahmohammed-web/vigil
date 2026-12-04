// Example SIMPL# Pro program showing how an integrator adds VIGIL to an existing room.
// The room program keeps full ownership of its serial ports; VIGIL only mirrors state
// the program shares and asks the program to perform named actions.
//
// Replace the IRoomDisplay stand-in with the integrator's own display/projector classes.

using System;
using System.Collections.Generic;
using Crestron.SimplSharp;
using Crestron.SimplSharpPro;
using Pixora.Vigil.Agent;

namespace Pixora.Vigil.Crestron
{
    /// <summary>What the room program already knows about a serial-controlled display.</summary>
    public interface IRoomDisplay
    {
        string Id { get; }
        bool PowerOn { get; }
        string Input { get; }
        event Action Changed;
        void SetPower(bool on);
        void SelectInput(string input);
    }

    public class ControlSystem : CrestronControlSystem
    {
        private VigilAgent _vigil;
        private IRoomDisplay _display; // created by the room program

        public ControlSystem() : base() { }

        public override void InitializeSystem()
        {
            try
            {
                // ... existing room program setup creates _display on ComPorts[1] ...

                _vigil = new VigilAgent(new VigilAgentSettings
                {
                    // In production read these from a config file under /user/vigil/ so the
                    // secret is never compiled into the program.
                    EdgeHost = "10.10.20.5",
                    EdgePort = 47800,
                    AgentId = "cp4-boardroom-14",
                    Secret = "<issued when the agent is enrolled in VIGIL>",
                    UseTls = true,
                    PinnedCertSha256 = "<edge certificate SHA-256>",
                    Model = "CP4N",
                    Firmware = InitialParametersClass.FirmwareVersion,
                    SeqFile = "/user/vigil/seq.txt"
                })
                {
                    HealthProvider = CrestronHealth.Read,
                    Log = msg => ErrorLog.Notice(msg)
                };

                if (_display != null)
                {
                    _vigil.RegisterDevice(_display.Id, "Boardroom display", "Display", "com1", "Samsung", "QM85");
                    _display.Changed += () => _vigil.PublishState(_display.Id, new Dictionary<string, object>
                    {
                        ["power"] = _display.PowerOn ? "on" : "off",
                        ["input"] = _display.Input
                    });
                }

                _vigil.CommandReceived += OnVigilCommand;
                _vigil.Start();
            }
            catch (Exception e)
            {
                ErrorLog.Error("VIGIL setup failed: {0}", e.Message);
            }
        }

        // Only actions the integrator chooses to expose are honoured.
        private void OnVigilCommand(VigilCommand cmd)
        {
            if (_display == null || cmd.Device != _display.Id)
            {
                cmd.Respond(false, "unknown device");
                return;
            }
            switch (cmd.Action)
            {
                case "power.on": _display.SetPower(true); cmd.Respond(true); break;
                case "power.off": _display.SetPower(false); cmd.Respond(true); break;
                case "input.select":
                    var input = (string)cmd.Args["input"];
                    if (string.IsNullOrEmpty(input)) { cmd.Respond(false, "input missing"); break; }
                    _display.SelectInput(input); cmd.Respond(true); break;
                default: cmd.Respond(false, "unsupported"); break;
            }
        }
    }
}
