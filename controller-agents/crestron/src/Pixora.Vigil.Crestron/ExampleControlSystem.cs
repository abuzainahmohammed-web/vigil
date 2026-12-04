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

                // Settings live in /user/vigil/agent.json (see agent.example.json) so the secret
                // is not compiled into the program and can be changed without recompiling.
                var settings = VigilAgentSettings.FromFile("/user/vigil/agent.json");
                if (string.IsNullOrEmpty(settings.Firmware)) settings.Firmware = InitialParametersClass.FirmwareVersion;
                _vigil = new VigilAgent(settings)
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
