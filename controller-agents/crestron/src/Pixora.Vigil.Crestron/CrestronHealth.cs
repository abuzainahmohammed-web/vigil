// Crestron 4-Series glue: processor health for VIGIL heartbeats.
// Uses console commands available on 4-Series processors. Outputs vary slightly by
// firmware, so the raw text is forwarded and the platform parses it.
// STATUS: not yet run on a processor; verify command names and output on the pilot CP4.

using System.Text.Json.Nodes;
using Crestron.SimplSharp;

namespace Pixora.Vigil.Crestron
{
    public static class CrestronHealth
    {
        public static JsonObject Read()
        {
            return new JsonObject
            {
                ["cpuLoad"] = Console("cpuload"),
                ["ramFree"] = Console("ramfree"),
                ["uptime"] = Console("uptime"),
                ["programState"] = "running"
            };
        }

        private static string Console(string command)
        {
            var response = "";
            try
            {
                CrestronConsole.SendControlSystemCommand(command, ref response);
            }
            catch
            {
                return "unavailable";
            }
            return (response ?? "").Trim();
        }
    }
}
