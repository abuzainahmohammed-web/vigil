// Network scan and presence monitoring done by the controller agent itself, so a room with a
// control processor needs no VIGIL edge PC. Standard .NET 6 only (no Crestron dependency).
//
//   discovery.scan   scans the processor's own /24 (TCP probes of AV/IT ports, ARP table,
//                    reverse DNS, web page title) and sends the list to VIGIL, which identifies
//                    each address with its device database.
//   device.add       watches an address: every 30 s a TCP connect to its known ports (a refused
//                    connection also proves the device is up), ping as a last resort.
//   device.remove    stops watching it.
//
// DHCP: each watched device is also remembered by MAC address. When it stops answering, the
// agent looks for its MAC in the ARP table (knocking on the subnet if needed, at most every
// 10 minutes) and moves it to the new IP by itself, reporting device.ip_changed. Every scan
// also updates moved devices.
//
// The watch list is kept in monitor.json next to agent.json, so it survives reboots.

using System;
using System.Collections.Concurrent;
using System.Collections.Generic;
using System.Diagnostics;
using System.IO;
using System.Linq;
using System.Net;
using System.Net.Http;
using System.Net.NetworkInformation;
using System.Net.Sockets;
using System.Text.Json;
using System.Text.Json.Nodes;
using System.Text.RegularExpressions;
using System.Threading;
using System.Threading.Tasks;

namespace Pixora.Vigil.Agent
{
    public sealed class MonitorTarget
    {
        public string Id { get; set; } = "";
        public string Name { get; set; } = "";
        public string Room { get; set; } = "";
        public string Host { get; set; } = "";
        public string Type { get; set; } = "";
        public string Vendor { get; set; } = "";
        public string Model { get; set; } = "";
        public string Mac { get; set; } = "";
        public int[] Ports { get; set; } = Array.Empty<int>();
    }

    public sealed class NetworkMonitor : IDisposable
    {
        /// <summary>Ports probed on every address: chosen to identify AV, security and IT devices.</summary>
        public static readonly int[] ScanPorts = { 22, 23, 80, 443, 445, 554, 1515, 1710, 3389, 4352, 5000, 5555, 7142, 8000, 8080, 8443, 9100, 37777, 41794, 41796 };

        private enum Probe { Open, Refused, NoAnswer }

        private readonly VigilAgent _agent;
        private readonly string _file;
        private readonly Action<string> _log;
        private readonly object _lock = new object();
        private readonly Dictionary<string, MonitorTarget> _targets = new Dictionary<string, MonitorTarget>();
        private readonly ConcurrentDictionary<string, int[]> _seenPorts = new ConcurrentDictionary<string, int[]>();
        private readonly ConcurrentDictionary<string, (bool Online, int Polls)> _last = new ConcurrentDictionary<string, (bool, int)>();
        private Timer _timer;
        private int _polling;
        private volatile bool _scanning;
        private bool _pingWorks = true;
        private readonly ConcurrentDictionary<string, int> _misses = new ConcurrentDictionary<string, int>();
        private DateTime _lastSweep = DateTime.MinValue;
        private int _relocating;

        /// <summary>The processor's own addresses and masks (the Crestron glue fills this in; .NET is the fallback).</summary>
        public Func<IList<(IPAddress Address, IPAddress Mask)>> LocalNetworks { get; set; }

        public int PollSeconds { get; set; } = 30;
        public bool Scanning => _scanning;
        public int Count { get { lock (_lock) return _targets.Count; } }

        public NetworkMonitor(VigilAgent agent, string file, Action<string> log = null)
        {
            _agent = agent ?? throw new ArgumentNullException(nameof(agent));
            _file = file;
            _log = log ?? (_ => { });
        }

        public void Start()
        {
            Load();
            _timer = new Timer(_ => Poll(), null, 2000, PollSeconds * 1000);
        }

        public void Dispose() => _timer?.Dispose();

        /// <summary>Handles discovery.scan, device.add and device.remove. Returns false for other commands.</summary>
        public bool Handle(VigilCommand cmd)
        {
            switch (cmd.Action)
            {
                case "discovery.scan":
                    if (!StartScan()) cmd.Respond(false, "a scan is already running");
                    else cmd.Respond(true, "scan started");
                    return true;
                case "device.add":
                    try { cmd.Respond(true, Add(cmd.Args)); }
                    catch (Exception ex) { cmd.Respond(false, ex.Message); }
                    return true;
                case "device.remove":
                    var id = Str(cmd.Args, "id");
                    var slash = id.LastIndexOf('/');
                    if (slash >= 0) id = id.Substring(slash + 1); // "<agent>/<device>" from the dashboard
                    cmd.Respond(Remove(id), "");
                    return true;
                default:
                    return false;
            }
        }

        // ---------- watch list ----------

        private string Add(JsonObject a)
        {
            var host = Str(a, "host");
            if (!IPAddress.TryParse(host, out _)) throw new ArgumentException("host must be an IP address");
            var t = new MonitorTarget
            {
                Id = Str(a, "id").Length > 0 ? Str(a, "id") : "disc-" + host.Replace('.', '-'),
                Name = Str(a, "name").Length > 0 ? Str(a, "name") : host,
                Room = Str(a, "room").Length > 0 ? Str(a, "room") : "Discovered",
                Host = host, Type = Str(a, "type"), Vendor = Str(a, "vendor"), Model = Str(a, "model"),
                Mac = NormMac(Str(a, "mac")),
                Ports = _seenPorts.TryGetValue(host, out var p) ? p : Array.Empty<int>()
            };
            if (t.Mac.Length == 0)
            {
                // Remember the MAC so the device is found again if DHCP gives it another address.
                if (IPAddress.TryParse(host, out var hip)) TryConnect(hip, 80, 500).GetAwaiter().GetResult();
                if (ReadArp().TryGetValue(host, out var m)) t.Mac = NormMac(m);
            }
            lock (_lock) _targets[t.Id] = t;
            Save();
            Register(t);
            _last.TryRemove(t.Id, out _);
            Task.Run(() => Check(t));
            return "watching " + host;
        }

        private bool Remove(string id)
        {
            bool had;
            lock (_lock) had = _targets.Remove(id);
            if (!had) return false;
            Save();
            _last.TryRemove(id, out _);
            _agent.UnregisterDevice(id);
            return true;
        }

        private void Register(MonitorTarget t)
        {
            _agent.RegisterDevice(new JsonObject
            {
                ["id"] = t.Id, ["name"] = t.Name, ["room"] = t.Room, ["class"] = ClassOf(t.Type), ["host"] = t.Host,
                ["port"] = t.Host, ["type"] = t.Type, ["vendor"] = t.Vendor, ["model"] = t.Model, ["driver"] = "agent.presence",
                ["mac"] = t.Mac
            });
        }

        private static string ClassOf(string type)
        {
            switch (type)
            {
                case "display": return "Display";
                case "videowall": return "Video wall";
                case "projector": return "Projector";
                case "controller": return "Control processor";
                case "camera": case "ptz": return "Camera";
                case "dsp": return "DSP";
                case "switch": return "Network switch";
                case "router": return "Router";
                case "ap": return "Access point";
                case "touchpanel": return "Touch panel";
                case "videobar": return "Video bar";
                case "computer": return "Computer";
                case "printer": return "Printer";
                default: return "Network device";
            }
        }

        private void Load()
        {
            try
            {
                if (string.IsNullOrEmpty(_file) || !File.Exists(_file)) return;
                var list = JsonSerializer.Deserialize<List<MonitorTarget>>(File.ReadAllText(_file)) ?? new List<MonitorTarget>();
                foreach (var t in list) t.Mac = NormMac(t.Mac);
                lock (_lock) foreach (var t in list) if (!string.IsNullOrEmpty(t.Id)) _targets[t.Id] = t;
                foreach (var t in list) Register(t);
            }
            catch (Exception ex) { _log("VIGIL monitor: could not read " + _file + ": " + ex.Message); }
        }

        private void Save()
        {
            try
            {
                if (string.IsNullOrEmpty(_file)) return;
                List<MonitorTarget> list;
                lock (_lock) list = _targets.Values.ToList();
                Directory.CreateDirectory(Path.GetDirectoryName(_file) ?? ".");
                File.WriteAllText(_file, JsonSerializer.Serialize(list, new JsonSerializerOptions { WriteIndented = true }));
            }
            catch (Exception ex) { _log("VIGIL monitor: could not save " + _file + ": " + ex.Message); }
        }

        // ---------- presence checks ----------

        private void Poll()
        {
            if (Interlocked.Exchange(ref _polling, 1) == 1) return;
            try
            {
                List<MonitorTarget> list;
                lock (_lock) list = _targets.Values.ToList();
                Parallel.ForEach(list, new ParallelOptions { MaxDegreeOfParallelism = 8 }, t => Check(t));
                if (list.Any(t => t.Mac.Length > 0 && _misses.TryGetValue(t.Id, out var n) && n >= 2)) Relocate();
            }
            catch (Exception ex) { _log("VIGIL monitor: " + ex.Message); }
            finally { Interlocked.Exchange(ref _polling, 0); }
        }

        private void Check(MonitorTarget t)
        {
            if (!IPAddress.TryParse(t.Host, out var ip)) return;
            var sw = Stopwatch.StartNew();
            var online = false;
            var via = "";
            var ports = t.Ports != null && t.Ports.Length > 0 ? t.Ports : new[] { 80, 443, 22, 23 };
            foreach (var port in ports.Take(4))
            {
                var r = TryConnect(ip, port, 1000).GetAwaiter().GetResult();
                if (r != Probe.NoAnswer) { online = true; via = "tcp/" + port; break; }
            }
            if (!online && PingHost(ip, 1000)) { online = true; via = "ping"; }
            var rtt = (int)sw.ElapsedMilliseconds;
            _misses[t.Id] = online ? 0 : (_misses.TryGetValue(t.Id, out var miss) ? miss + 1 : 1);
            if (online && t.Mac.Length == 0 && ReadArp().TryGetValue(t.Host, out var learned) && NormMac(learned).Length > 0)
            {
                t.Mac = NormMac(learned); // devices added before MAC tracking learn it now
                Save();
                Register(t);
            }

            var prev = _last.TryGetValue(t.Id, out var p) ? p : (Online: !online, Polls: 0);
            var polls = prev.Polls + 1;
            _last[t.Id] = (online, polls);
            // Report every change, and a refresh every 10 checks (5 minutes) so the cloud sees it is alive.
            if (prev.Online != online || polls % 10 == 1)
            {
                _agent.PublishState(t.Id, new Dictionary<string, object>
                {
                    ["online"] = online, ["rttMs"] = online ? (object)rtt : null, ["checkedBy"] = online ? via : "no answer"
                });
            }
        }

        private bool PingHost(IPAddress ip, int ms)
        {
            if (!_pingWorks) return false;
            try
            {
                using (var p = new Ping()) return p.Send(ip, ms).Status == IPStatus.Success;
            }
            catch (Exception) { _pingWorks = false; return false; } // no ICMP permission on this platform
        }

        private static async Task<Probe> TryConnect(IPAddress ip, int port, int ms)
        {
            var c = new TcpClient();
            try
            {
                var t = c.ConnectAsync(ip, port);
                _ = t.ContinueWith(x => { _ = x.Exception; }, TaskContinuationOptions.OnlyOnFaulted);
                var done = await Task.WhenAny(t, Task.Delay(ms)).ConfigureAwait(false);
                if (done != t) return Probe.NoAnswer;
                if (t.IsFaulted)
                {
                    var se = t.Exception?.GetBaseException() as SocketException;
                    return se != null && se.SocketErrorCode == SocketError.ConnectionRefused ? Probe.Refused : Probe.NoAnswer;
                }
                return c.Connected ? Probe.Open : Probe.NoAnswer;
            }
            catch (SocketException se) when (se.SocketErrorCode == SocketError.ConnectionRefused) { return Probe.Refused; }
            catch { return Probe.NoAnswer; }
            finally { try { c.Dispose(); } catch { } }
        }

        // ---------- DHCP: follow devices by MAC ----------

        /// <summary>"AA:BB:CC:DD:EE:FF", or "" if it is not a MAC address.</summary>
        public static string NormMac(string s)
        {
            var h = new string((s ?? "").ToUpperInvariant().Where(c => (c >= '0' && c <= '9') || (c >= 'A' && c <= 'F')).ToArray());
            if (h.Length != 12 || h == "000000000000" || h == "FFFFFFFFFFFF") return "";
            return string.Join(":", Enumerable.Range(0, 6).Select(i => h.Substring(i * 2, 2)));
        }

        /// <summary>Moves watched devices whose MAC now answers at another IP. arp maps IP -> MAC.</summary>
        public void FollowMacs(IDictionary<string, string> arp)
        {
            var where = new Dictionary<string, string>();
            var dup = new HashSet<string>();
            foreach (var kv in arp)
            {
                var mac = NormMac(kv.Value);
                if (mac.Length == 0) continue;
                if (where.ContainsKey(mac)) dup.Add(mac);
                where[mac] = kv.Key;
            }
            List<MonitorTarget> moved = new List<MonitorTarget>();
            var changes = new List<string>();
            lock (_lock)
            {
                foreach (var t in _targets.Values)
                {
                    if (t.Mac.Length == 0 || dup.Contains(t.Mac) || !where.TryGetValue(t.Mac, out var ip) || ip == t.Host) continue;
                    changes.Add(t.Id + "|" + t.Host + "|" + ip);
                    t.Host = ip;
                    if (_seenPorts.TryGetValue(ip, out var p) && p.Length > 0) t.Ports = p;
                    moved.Add(t);
                }
            }
            if (moved.Count == 0) return;
            Save();
            for (var i = 0; i < moved.Count; i++)
            {
                var t = moved[i];
                var parts = changes[i].Split('|');
                _log("VIGIL: " + t.Name + " moved from " + parts[1] + " to " + parts[2] + " (MAC " + t.Mac + ")");
                Register(t);
                _agent.PublishEvent(t.Id, "info", "device.ip_changed", "IP address changed from " + parts[1] + " to " + parts[2] + " (followed by MAC " + t.Mac + ")");
                _last.TryRemove(t.Id, out _);
                _misses[t.Id] = 0;
                Task.Run(() => Check(t));
            }
        }

        // A device with a known MAC stopped answering: find where DHCP put it.
        private void Relocate()
        {
            if (Interlocked.Exchange(ref _relocating, 1) == 1) return;
            try
            {
                FollowMacs(ReadArp());
                bool stillMissing;
                lock (_lock) stillMissing = _targets.Values.Any(t => t.Mac.Length > 0 && _misses.TryGetValue(t.Id, out var n) && n >= 2);
                if (!stillMissing || DateTime.UtcNow - _lastSweep < TimeSpan.FromMinutes(10)) return;
                _lastSweep = DateTime.UtcNow;
                // Knock on every address so the moved device answers ARP, then look again.
                var (self, network, prefix) = PickNetwork();
                var hosts = HostsOf(network, prefix).Where(h => !h.Equals(self)).ToList();
                Parallel.ForEach(hosts, new ParallelOptions { MaxDegreeOfParallelism = 32 }, ip => TryConnect(ip, 80, 300).GetAwaiter().GetResult());
                FollowMacs(ReadArp());
            }
            catch (Exception ex) { _log("VIGIL: DHCP follow-up failed: " + ex.Message); }
            finally { Interlocked.Exchange(ref _relocating, 0); }
        }

        // ---------- network scan ----------

        public bool StartScan()
        {
            if (_scanning) return false;
            _scanning = true;
            Task.Run(async () =>
            {
                try { await Scan().ConfigureAwait(false); }
                catch (Exception ex) { _log("VIGIL scan failed: " + ex.Message); _agent.PublishEvent("agent", "warning", "discovery.failed", "network scan failed: " + ex.Message); }
                finally { _scanning = false; }
            });
            return true;
        }

        private async Task Scan()
        {
            var sw = Stopwatch.StartNew();
            var (self, network, prefix) = PickNetwork();
            var hosts = HostsOf(network, prefix).Where(h => !h.Equals(self)).ToList();
            var scope = network + "/" + prefix;
            _log("VIGIL scan of " + scope + " (" + hosts.Count + " addresses) started");

            var alive = new ConcurrentDictionary<string, List<int>>();
            using (var gate = new SemaphoreSlim(16))
            {
                await Task.WhenAll(hosts.Select(async ip =>
                {
                    await gate.WaitAsync().ConfigureAwait(false);
                    try
                    {
                        var results = await Task.WhenAll(ScanPorts.Select(async port => (port, r: await TryConnect(ip, port, 600).ConfigureAwait(false)))).ConfigureAwait(false);
                        if (results.Any(x => x.r != Probe.NoAnswer))
                            alive[ip.ToString()] = results.Where(x => x.r == Probe.Open).Select(x => x.port).OrderBy(x => x).ToList();
                        else if (PingHost(ip, 500))
                            alive[ip.ToString()] = new List<int>();
                    }
                    finally { gate.Release(); }
                })).ConfigureAwait(false);
            }

            // Addresses that answered ARP (they exist even if every port is closed and ping is blocked).
            var arp = ReadArp();
            foreach (var kv in arp)
            {
                if (IPAddress.TryParse(kv.Key, out var a) && InNetwork(a, network, prefix) && !a.Equals(self))
                    alive.TryAdd(kv.Key, new List<int>());
            }

            var list = new JsonArray();
            using (var http = new HttpClient(new HttpClientHandler { ServerCertificateCustomValidationCallback = (m, c, ch, e) => true }) { Timeout = TimeSpan.FromSeconds(2) })
            using (var gate = new SemaphoreSlim(8))
            {
                var items = await Task.WhenAll(alive.OrderBy(k => Version.Parse(k.Key)).Select(async kv =>
                {
                    await gate.WaitAsync().ConfigureAwait(false);
                    try
                    {
                        _seenPorts[kv.Key] = kv.Value.ToArray();
                        var o = new JsonObject { ["ip"] = kv.Key, ["openPorts"] = new JsonArray(kv.Value.Select(p => (JsonNode)p).ToArray()) };
                        if (arp.TryGetValue(kv.Key, out var mac)) o["mac"] = mac;
                        var name = await ReverseDns(kv.Key).ConfigureAwait(false);
                        if (!string.IsNullOrEmpty(name)) o["hostname"] = name;
                        var details = new JsonObject();
                        if (kv.Value.Contains(80)) await WebInfo(http, "http://" + kv.Key + "/", details).ConfigureAwait(false);
                        else if (kv.Value.Contains(443)) await WebInfo(http, "https://" + kv.Key + "/", details).ConfigureAwait(false);
                        if (details.Count > 0) o["details"] = details;
                        return o;
                    }
                    finally { gate.Release(); }
                })).ConfigureAwait(false);
                foreach (var o in items) list.Add(o);
            }

            // Watched devices learn their open ports from the scan, and follow their MAC if DHCP moved them.
            FollowMacs(arp);
            lock (_lock)
                foreach (var t in _targets.Values)
                    if (_seenPorts.TryGetValue(t.Host, out var p) && p.Length > 0) t.Ports = p;
            Save();

            _log("VIGIL scan of " + scope + ": " + list.Count + " devices in " + sw.Elapsed.TotalSeconds.ToString("0") + " s");
            _agent.PublishDiscovery(scope, list);
        }

        private (IPAddress Self, IPAddress Network, int Prefix) PickNetwork()
        {
            IList<(IPAddress Address, IPAddress Mask)> nets = null;
            try { nets = LocalNetworks?.Invoke(); } catch { }
            if (nets == null || nets.Count == 0)
            {
                nets = NetworkInterface.GetAllNetworkInterfaces()
                    .Where(n => n.OperationalStatus == OperationalStatus.Up && n.NetworkInterfaceType != NetworkInterfaceType.Loopback)
                    .SelectMany(n => n.GetIPProperties().UnicastAddresses)
                    .Where(u => u.Address.AddressFamily == AddressFamily.InterNetwork && u.IPv4Mask != null)
                    .Select(u => (u.Address, u.IPv4Mask)).ToList();
            }
            var pick = nets.FirstOrDefault(n => n.Address != null && n.Address.AddressFamily == AddressFamily.InterNetwork && !IPAddress.IsLoopback(n.Address) && !n.Address.ToString().StartsWith("169.254."));
            if (pick.Address == null) throw new InvalidOperationException("no IPv4 address on this processor");
            var prefix = PrefixOf(pick.Mask);
            if (prefix < 24 || prefix > 30) prefix = 24; // never scan more than 254 addresses
            return (pick.Address, Mask(pick.Address, prefix), prefix);
        }

        private static int PrefixOf(IPAddress mask)
        {
            if (mask == null) return 24;
            var b = mask.GetAddressBytes();
            return b.Sum(x => Convert.ToString(x, 2).Count(c => c == '1'));
        }

        private static IPAddress Mask(IPAddress ip, int prefix)
        {
            var v = ToUInt(ip) & (prefix == 0 ? 0u : 0xFFFFFFFFu << (32 - prefix));
            return FromUInt(v);
        }

        private static bool InNetwork(IPAddress ip, IPAddress network, int prefix) => Mask(ip, prefix).Equals(network);

        private static IEnumerable<IPAddress> HostsOf(IPAddress network, int prefix)
        {
            var start = ToUInt(network);
            var count = (1u << (32 - prefix)) - 2;
            for (uint i = 1; i <= count; i++) yield return FromUInt(start + i);
        }

        private static uint ToUInt(IPAddress ip)
        {
            var b = ip.GetAddressBytes();
            return ((uint)b[0] << 24) | ((uint)b[1] << 16) | ((uint)b[2] << 8) | b[3];
        }

        private static IPAddress FromUInt(uint v) => new IPAddress(new[] { (byte)(v >> 24), (byte)(v >> 16), (byte)(v >> 8), (byte)v });

        private static Dictionary<string, string> ReadArp()
        {
            var map = new Dictionary<string, string>();
            try
            {
                foreach (var line in File.ReadAllLines("/proc/net/arp").Skip(1))
                {
                    var f = line.Split((char[])null, StringSplitOptions.RemoveEmptyEntries);
                    if (f.Length < 4) continue;
                    var mac = f[3].ToUpperInvariant();
                    if (f[2] == "0x0" || mac == "00:00:00:00:00:00") continue; // incomplete entry
                    map[f[0]] = mac;
                }
            }
            catch { /* not readable on this firmware: no MAC addresses */ }
            return map;
        }

        private static async Task<string> ReverseDns(string ip)
        {
            try
            {
                var t = Dns.GetHostEntryAsync(ip);
                if (await Task.WhenAny(t, Task.Delay(500)).ConfigureAwait(false) != t) return "";
                var name = t.Result.HostName ?? "";
                return name == ip ? "" : name;
            }
            catch { return ""; }
        }

        private static async Task WebInfo(HttpClient http, string url, JsonObject details)
        {
            try
            {
                using (var r = await http.GetAsync(url, HttpCompletionOption.ResponseHeadersRead).ConfigureAwait(false))
                {
                    if (r.Headers.Server.Count > 0) details["httpServer"] = r.Headers.Server.ToString();
                    if (r.Headers.WwwAuthenticate.Count > 0) details["httpAuth"] = r.Headers.WwwAuthenticate.ToString();
                    var body = await r.Content.ReadAsStringAsync().ConfigureAwait(false);
                    if (body.Length > 20000) body = body.Substring(0, 20000);
                    var m = Regex.Match(body, "<title[^>]*>([^<]{1,120})</title>", RegexOptions.IgnoreCase);
                    if (m.Success) details["httpTitle"] = WebUtility.HtmlDecode(m.Groups[1].Value).Trim();
                }
            }
            catch { /* no web page */ }
        }

        private static string Str(JsonObject o, string key)
        {
            try { return o?[key]?.GetValue<string>()?.Trim() ?? ""; } catch { return o?[key]?.ToString() ?? ""; }
        }
    }
}
