// VIGIL Controller Agent core for Crestron 4-Series (SIMPL# Pro, .NET 6).
// Implements VIGIL Controller Protocol v1 (contracts/controller-protocol.md).
//
// This file uses only standard .NET so it can be unit-tested off the processor.
// Crestron-specific glue (health, program start) lives in Pixora.Vigil.Crestron.
//
// Two transports:
//   * TCP (+TLS) to a VIGIL edge on the same site      (EdgeHost / EdgePort)
//   * WebSocket over HTTPS straight to the VIGIL cloud  (CloudUrl = wss://<platform>/v1/agent)
// The messages are identical; over WebSocket each message is one text frame.
//
// STATUS: written against the protocol and verified against the Go edge's and the
// platform's protocol tests, but NOT yet compiled or run on a Crestron processor. IPS
// programmers must build it with Visual Studio + the Crestron SDK and test on a
// CP4/MC4/RMC4/VC-4 before field use.

using System;
using System.Collections.Generic;
using System.IO;
using System.Linq;
using System.Net.WebSockets;
using System.Net.Security;
using System.Net.Sockets;
using System.Security.Cryptography;
using System.Security.Cryptography.X509Certificates;
using System.Text;
using System.Text.Json;
using System.Text.Json.Nodes;
using System.Text.Json.Serialization;
using System.Threading;
using System.Threading.Tasks;

namespace Pixora.Vigil.Agent
{
    /// <summary>Settings an integrator fills in (from program parameters or a config file).</summary>
    public sealed class VigilAgentSettings
    {
        /// <summary>wss://…/v1/agent to connect straight to the VIGIL cloud. When set, EdgeHost is not used.</summary>
        public string CloudUrl { get; set; } = "";
        /// <summary>Lab only: accept any HTTPS certificate on CloudUrl (for processors with an outdated certificate store).</summary>
        public bool SkipCertCheck { get; set; }
        public string EdgeHost { get; set; } = "";
        public int EdgePort { get; set; } = 47800;
        public string AgentId { get; set; } = "";
        public string Secret { get; set; } = "";
        public bool UseTls { get; set; } = true;
        /// <summary>SHA-256 thumbprint of the edge certificate (hex). Empty = accept any certificate (lab only).</summary>
        public string PinnedCertSha256 { get; set; } = "";
        public string Platform { get; set; } = "crestron";
        public string Model { get; set; } = "";
        public string Firmware { get; set; } = "";
        public string AgentVersion { get; set; } = "0.3.0";
        /// <summary>File that keeps the sequence counter across reboots, e.g. /user/vigil/seq.txt.</summary>
        public string SeqFile { get; set; } = "";
        public int MaxBuffered { get; set; } = 2000;

        /// <summary>File these settings came from; CloudUrl and Secret are re-read from it before each reconnect.</summary>
        [JsonIgnore] public string SourceFile { get; set; } = "";

        /// <summary>
        /// Loads settings from a JSON file (e.g. /user/vigil/agent.json) so the secret is never
        /// compiled into the program. Property names match this class (case-insensitive).
        /// </summary>
        public static VigilAgentSettings FromFile(string path)
        {
            var s = JsonSerializer.Deserialize<VigilAgentSettings>(File.ReadAllText(path),
                new JsonSerializerOptions { PropertyNameCaseInsensitive = true, ReadCommentHandling = JsonCommentHandling.Skip, AllowTrailingCommas = true });
            if (s == null) throw new InvalidDataException("empty VIGIL agent settings file");
            s.SourceFile = path;
            return s;
        }
    }

    /// <summary>A command from VIGIL, raised to the room program.</summary>
    public sealed class VigilCommand
    {
        internal VigilAgent Owner;
        public string Id { get; internal set; } = "";
        public string Device { get; internal set; } = "";
        public string Action { get; internal set; } = "";
        public JsonObject Args { get; internal set; } = new JsonObject();

        /// <summary>The room program must call this once: ok=false with a reason if it cannot act.</summary>
        public void Respond(bool ok, string message = "") => Owner.SendAck(Id, ok, message);
    }

    public sealed class VigilAgent : IDisposable
    {
        private readonly VigilAgentSettings _s;
        private readonly object _lock = new object();
        private readonly LinkedList<(long Seq, JsonObject Msg)> _buffer = new LinkedList<(long, JsonObject)>();
        private readonly Dictionary<string, JsonObject> _devices = new Dictionary<string, JsonObject>();
        private long _seq;
        private Stream _stream;
        private TcpClient _tcp;
        private ClientWebSocket _ws;
        private Task<WebSocketReceiveResult> _pendingWs;
        private readonly MemoryStream _wsMsg = new MemoryStream();
        private Thread _thread;
        private volatile bool _running;
        private int _heartbeatSec = 30;

        /// <summary>Raised on a background thread when VIGIL asks the room program to act.</summary>
        public event Action<VigilCommand> CommandReceived;

        /// <summary>Returns processor health for each heartbeat. Set by the Crestron glue.</summary>
        public Func<JsonObject> HealthProvider { get; set; } = () => new JsonObject();

        /// <summary>Diagnostic log hook (wire to CrestronConsole.PrintLine / ErrorLog).</summary>
        public Action<string> Log { get; set; } = _ => { };

        public bool Connected { get; private set; }

        public VigilAgent(VigilAgentSettings settings)
        {
            _s = settings ?? throw new ArgumentNullException(nameof(settings));
            if (string.IsNullOrEmpty(_s.AgentId) || string.IsNullOrEmpty(_s.Secret) || (string.IsNullOrEmpty(_s.EdgeHost) && string.IsNullOrEmpty(_s.CloudUrl)))
                throw new ArgumentException("AgentId, Secret and either CloudUrl or EdgeHost are required");
            _seq = LoadSeq();
        }

        public void Start()
        {
            if (_running) return;
            _running = true;
            _thread = new Thread(Loop) { IsBackground = true, Name = "VigilAgent" };
            _thread.Start();
        }

        public void Stop()
        {
            _running = false;
            CloseConnection();
            _thread?.Join(3000);
        }

        public void Dispose() => Stop();

        // ---------- API for the room program ----------

        /// <summary>Declare a device the program controls (call at start, and again if it changes).</summary>
        public void RegisterDevice(string id, string name, string deviceClass, string port, string vendor = "", string model = "")
        {
            lock (_lock)
            {
                _devices[id] = new JsonObject
                {
                    ["id"] = id, ["name"] = name, ["class"] = deviceClass,
                    ["port"] = port, ["vendor"] = vendor, ["model"] = model
                };
            }
            SendDevices();
        }

        /// <summary>Declare a device from a full description (id, name, class, room, host, type, vendor, model, driver).</summary>
        public void RegisterDevice(JsonObject device)
        {
            var id = (string)device["id"];
            if (string.IsNullOrEmpty(id)) throw new ArgumentException("device id missing");
            lock (_lock) _devices[id] = device;
            SendDevices();
        }

        /// <summary>Stop reporting a device; VIGIL removes it and its open alerts.</summary>
        public void UnregisterDevice(string id)
        {
            bool had;
            lock (_lock) had = _devices.Remove(id);
            if (!had) return;
            SendDevices();
            PublishEvent(id, "info", "device.removed", "removed from monitoring");
        }

        /// <summary>Send the result of a network scan; VIGIL identifies each address.</summary>
        public void PublishDiscovery(string scope, JsonArray list) =>
            Enqueue(new JsonObject { ["t"] = "discovery", ["scope"] = scope, ["list"] = list });

        /// <summary>Publish changed data points, e.g. power=on, input=hdmi2 (see contracts/capabilities.json).</summary>
        public void PublishState(string device, IDictionary<string, object> points)
        {
            var dp = new JsonObject();
            foreach (var kv in points) dp[kv.Key] = JsonValue.Create(kv.Value);
            Enqueue(new JsonObject { ["t"] = "state", ["dev"] = device, ["dp"] = dp });
        }

        public void PublishState(string device, string point, object value) =>
            PublishState(device, new Dictionary<string, object> { [point] = value });

        /// <summary>Report something that happened. severity: info, warning, critical.</summary>
        public void PublishEvent(string device, string severity, string code, string message) =>
            Enqueue(new JsonObject { ["t"] = "event", ["dev"] = device, ["sev"] = severity, ["code"] = code, ["msg"] = message });

        // ---------- internals ----------

        // JsonNode.DeepClone() only exists from .NET 8; 4-Series processors run .NET 6.
        private static JsonNode Clone(JsonNode n) => JsonNode.Parse(n.ToJsonString());

        private void SendDevices()
        {
            JsonArray list;
            lock (_lock) list = new JsonArray(_devices.Values.Select(d => Clone(d)).ToArray());
            Enqueue(new JsonObject { ["t"] = "devices", ["list"] = list });
        }

        private void Enqueue(JsonObject m)
        {
            lock (_lock)
            {
                _seq++;
                m["seq"] = _seq;
                m["ts"] = DateTimeOffset.UtcNow.ToUnixTimeMilliseconds();
                _buffer.AddLast((_seq, m));
                while (_buffer.Count > _s.MaxBuffered) _buffer.RemoveFirst(); // oldest dropped first
                SaveSeq();
            }
            if (Connected) TrySend(m);
        }

        internal void SendAck(string id, bool ok, string message) =>
            TrySend(new JsonObject { ["t"] = "ack", ["id"] = id, ["ok"] = ok, ["msg"] = message ?? "" });

        private void Loop()
        {
            var backoff = 1;
            while (_running)
            {
                try
                {
                    Connect();
                    backoff = 1;
                    ReadLoop();
                }
                catch (Exception ex)
                {
                    Log("VIGIL agent: " + ex.Message);
                }
                CloseConnection();
                if (!_running) break;
                Thread.Sleep(backoff * 1000);
                backoff = Math.Min(backoff * 2, 60);
            }
        }

        private string Target => string.IsNullOrEmpty(_s.CloudUrl) ? _s.EdgeHost : _s.CloudUrl;

        private void ReloadSettings()
        {
            if (string.IsNullOrEmpty(_s.SourceFile)) return;
            try
            {
                var f = VigilAgentSettings.FromFile(_s.SourceFile);
                if (!string.IsNullOrEmpty(f.CloudUrl)) _s.CloudUrl = f.CloudUrl;
                if (!string.IsNullOrEmpty(f.Secret)) _s.Secret = f.Secret;
                _s.SkipCertCheck = f.SkipCertCheck;
            }
            catch (Exception ex) { Log("VIGIL agent: could not re-read " + _s.SourceFile + ": " + ex.Message); }
        }

        private void Connect()
        {
            ReloadSettings();
            if (!string.IsNullOrEmpty(_s.CloudUrl))
            {
                _ws = new ClientWebSocket();
                _ws.Options.KeepAliveInterval = TimeSpan.FromSeconds(20);
                if (_s.SkipCertCheck) _ws.Options.RemoteCertificateValidationCallback = (o, c, ch, e) => true;
                using (var cts = new CancellationTokenSource(15000))
                    _ws.ConnectAsync(new Uri(_s.CloudUrl), cts.Token).GetAwaiter().GetResult();
            }
            else
            {
                _tcp = new TcpClient { NoDelay = true, SendTimeout = 5000 };
                _tcp.Connect(_s.EdgeHost, _s.EdgePort);
                Stream stream = _tcp.GetStream();
                if (_s.UseTls)
                {
                    var ssl = new SslStream(stream, false, ValidateCert);
                    ssl.AuthenticateAsClient(_s.EdgeHost);
                    stream = ssl;
                }
                _stream = stream;
            }

            var challenge = ReadMessage(15000);
            if ((string)challenge?["t"] != "challenge") throw new IOException("VIGIL did not send a challenge");
            var nonce = (string)challenge["nonce"];
            using (var h = new HMACSHA256(Encoding.UTF8.GetBytes(_s.Secret)))
            {
                var mac = Convert.ToHexString(h.ComputeHash(Encoding.UTF8.GetBytes(nonce))).ToLowerInvariant();
                WriteRaw(new JsonObject
                {
                    ["t"] = "hello", ["agent"] = _s.AgentId, ["platform"] = _s.Platform, ["model"] = _s.Model,
                    ["fw"] = _s.Firmware, ["agentVersion"] = _s.AgentVersion, ["mac"] = mac
                });
            }
            var welcome = ReadMessage(15000);
            if ((string)welcome?["t"] != "welcome")
                throw new IOException("VIGIL refused the agent: " + welcome?.ToJsonString());

            _heartbeatSec = (int?)welcome["hb"] ?? 30;
            var lastSeq = (long?)welcome["lastSeq"] ?? 0;
            Connected = true;
            Log("VIGIL agent connected to " + Target);

            // Drop what the edge already has, replay the rest, then refresh device list.
            List<JsonObject> replay;
            lock (_lock)
            {
                while (_buffer.First != null && _buffer.First.Value.Seq <= lastSeq) _buffer.RemoveFirst();
                replay = _buffer.Select(b => (JsonObject)Clone(b.Msg)).ToList();
            }
            foreach (var m in replay) { m["replay"] = true; WriteRaw(m); }
            SendDevices();
        }

        private void ReadLoop()
        {
            var nextHb = DateTime.UtcNow;
            while (_running && Connected)
            {
                if (DateTime.UtcNow >= nextHb)
                {
                    SendHeartbeat();
                    nextHb = DateTime.UtcNow.AddSeconds(_heartbeatSec);
                }
                var m = ReadMessage(1000);
                if (m == null) continue; // timeout tick
                switch ((string)m["t"])
                {
                    case "ackseq":
                        var upTo = (long?)m["seq"] ?? 0;
                        lock (_lock) while (_buffer.First != null && _buffer.First.Value.Seq <= upTo) _buffer.RemoveFirst();
                        break;
                    case "cmd":
                        var cmd = new VigilCommand
                        {
                            Owner = this, Id = (string)m["id"] ?? "", Device = (string)m["dev"] ?? "",
                            Action = (string)m["action"] ?? "", Args = m["args"] as JsonObject ?? new JsonObject()
                        };
                        var handler = CommandReceived;
                        if (handler == null) cmd.Respond(false, "unsupported");
                        else
                        {
                            try { handler(cmd); }
                            catch (Exception ex) { cmd.Respond(false, ex.Message); }
                        }
                        break;
                    case "ping":
                        TrySend(new JsonObject { ["t"] = "pong" });
                        break;
                    case "error":
                        throw new IOException("VIGIL error: " + (string)m["code"]);
                }
            }
        }

        private void SendHeartbeat()
        {
            JsonObject health;
            try { health = HealthProvider() ?? new JsonObject(); }
            catch (Exception ex) { health = new JsonObject { ["error"] = ex.Message }; }
            Enqueue(new JsonObject { ["t"] = "hb", ["health"] = health });
        }

        // Line-based framing. Reads are polled with a short timeout so heartbeats keep flowing.
        private readonly StringBuilder _rx = new StringBuilder();
        private readonly byte[] _rxBuf = new byte[4096];
        private Task<int> _pendingRead;

        private JsonObject ReadMessage(int timeoutMs)
        {
            var deadline = DateTime.UtcNow.AddMilliseconds(timeoutMs);
            while (true)
            {
                var text = _rx.ToString();
                var nl = text.IndexOf('\n');
                if (nl >= 0)
                {
                    _rx.Remove(0, nl + 1);
                    return JsonNode.Parse(text.Substring(0, nl)) as JsonObject;
                }
                if (_rx.Length > 65536) throw new IOException("line too long");
                var remaining = (int)(deadline - DateTime.UtcNow).TotalMilliseconds;
                if (remaining <= 0) return null;
                if (_ws != null)
                {
                    if (_pendingWs == null) _pendingWs = _ws.ReceiveAsync(new ArraySegment<byte>(_rxBuf), CancellationToken.None);
                    if (!_pendingWs.Wait(remaining)) return null;
                    var res = _pendingWs.Result;
                    _pendingWs = null;
                    if (res.MessageType == WebSocketMessageType.Close) throw new IOException("cloud closed the connection");
                    _wsMsg.Write(_rxBuf, 0, res.Count);
                    if (_wsMsg.Length > 65536) throw new IOException("message too long");
                    if (res.EndOfMessage)
                    {
                        _rx.Append(Encoding.UTF8.GetString(_wsMsg.GetBuffer(), 0, (int)_wsMsg.Length)).Append('\n');
                        _wsMsg.SetLength(0);
                    }
                    continue;
                }
                // One outstanding read at a time; waiting on it with a timeout keeps SslStream
                // healthy (a socket-level read timeout can leave an SslStream unusable).
                if (_pendingRead == null) _pendingRead = _stream.ReadAsync(_rxBuf, 0, _rxBuf.Length);
                if (!_pendingRead.Wait(remaining)) return null;
                var n = _pendingRead.Result;
                _pendingRead = null;
                if (n == 0) throw new IOException("VIGIL closed the connection");
                _rx.Append(Encoding.UTF8.GetString(_rxBuf, 0, n));
            }
        }

        private readonly object _writeLock = new object();

        private void WriteRaw(JsonObject m)
        {
            lock (_writeLock)
            {
                if (_ws != null)
                {
                    var json = Encoding.UTF8.GetBytes(m.ToJsonString());
                    if (!_ws.SendAsync(new ArraySegment<byte>(json), WebSocketMessageType.Text, true, CancellationToken.None).Wait(10000))
                        throw new IOException("send timed out");
                    return;
                }
                var bytes = Encoding.UTF8.GetBytes(m.ToJsonString() + "\n");
                _stream.Write(bytes, 0, bytes.Length);
                _stream.Flush();
            }
        }

        private void TrySend(JsonObject m)
        {
            try { if (Connected) WriteRaw(m); }
            catch (Exception ex) { Log("VIGIL agent send failed: " + ex.Message); CloseConnection(); }
        }

        private void CloseConnection()
        {
            Connected = false;
            try { _stream?.Dispose(); } catch { }
            try { _tcp?.Close(); } catch { }
            try { _ws?.Abort(); _ws?.Dispose(); } catch { }
            _stream = null; _tcp = null; _pendingRead = null;
            _ws = null; _pendingWs = null; _wsMsg.SetLength(0);
            _rx.Clear();
        }

        private bool ValidateCert(object sender, X509Certificate cert, X509Chain chain, SslPolicyErrors errors)
        {
            if (string.IsNullOrEmpty(_s.PinnedCertSha256)) return true; // lab only: pin in production
            using (var sha = SHA256.Create())
            {
                var hash = Convert.ToHexString(sha.ComputeHash(cert.GetRawCertData()));
                return string.Equals(hash, _s.PinnedCertSha256.Replace(":", ""), StringComparison.OrdinalIgnoreCase);
            }
        }

        private long LoadSeq()
        {
            // Saved every 25 messages to spare flash wear; jumping ahead by 25 keeps seq strictly increasing.
            try { return string.IsNullOrEmpty(_s.SeqFile) ? 0 : long.Parse(File.ReadAllText(_s.SeqFile).Trim()) + 25; }
            catch { return 0; }
        }

        private void SaveSeq()
        {
            if (string.IsNullOrEmpty(_s.SeqFile) || _seq % 25 != 0) return;
            try
            {
                Directory.CreateDirectory(Path.GetDirectoryName(_s.SeqFile) ?? ".");
                File.WriteAllText(_s.SeqFile, _seq.ToString());
            }
            catch { /* storage is best effort; the edge still de-duplicates */ }
        }
    }
}
