package ctrlgw

import (
	"bufio"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/pixora/vigil/edge/internal/model"
)

type collect struct {
	mu   sync.Mutex
	recs []model.Record
}

func (c *collect) Put(r model.Record) { c.mu.Lock(); c.recs = append(c.recs, r); c.mu.Unlock() }
func (c *collect) count(kind string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for _, r := range c.recs {
		if r.Kind == kind {
			n++
		}
	}
	return n
}

// fakeAgent behaves like a Crestron agent.
type fakeAgent struct {
	c net.Conn
	r *bufio.Reader
}

func dialAgent(t *testing.T, addr, id, secret string) (*fakeAgent, map[string]any) {
	c, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	a := &fakeAgent{c: c, r: bufio.NewReader(c)}
	ch := a.read(t)
	h := hmac.New(sha256.New, []byte(secret))
	h.Write([]byte(ch["nonce"].(string)))
	a.send(t, map[string]any{"t": "hello", "agent": id, "platform": "crestron", "model": "CP4N", "fw": "2.8000", "agentVersion": "0.1.0", "mac": hex.EncodeToString(h.Sum(nil))})
	return a, a.read(t)
}

func (a *fakeAgent) send(t *testing.T, m map[string]any) {
	b, _ := json.Marshal(m)
	if _, err := a.c.Write(append(b, '\n')); err != nil {
		t.Fatal(err)
	}
}

func (a *fakeAgent) read(t *testing.T) map[string]any {
	a.c.SetReadDeadline(time.Now().Add(3 * time.Second))
	line, err := a.r.ReadBytes('\n')
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	json.Unmarshal(line, &m)
	return m
}

func start(t *testing.T, sink model.Sink) (*Gateway, string) {
	g := New(Config{Listen: "127.0.0.1:0", Agents: map[string]string{"cp4-br14": "s3cret"},
		StateFile: filepath.Join(t.TempDir(), "seq.json"), Heartbeat: 30}, sink)
	addr, err := g.Listen()
	if err != nil {
		t.Fatal(err)
	}
	go g.Serve()
	t.Cleanup(func() { g.Close() })
	return g, addr.String()
}

func TestAuthRejected(t *testing.T) {
	sink := &collect{}
	_, addr := start(t, sink)
	_, resp := dialAgent(t, addr, "cp4-br14", "wrong")
	if resp["t"] != "error" || resp["code"] != "auth" {
		t.Fatalf("want auth error, got %v", resp)
	}
}

func TestStateCommandAndReplay(t *testing.T) {
	sink := &collect{}
	g, addr := start(t, sink)
	a, welcome := dialAgent(t, addr, "cp4-br14", "s3cret")
	if welcome["t"] != "welcome" || welcome["lastSeq"].(float64) != 0 {
		t.Fatalf("welcome = %v", welcome)
	}
	a.send(t, map[string]any{"t": "devices", "seq": 1, "list": []map[string]any{{"id": "display", "class": "Display", "port": "com1", "vendor": "Samsung"}}})
	a.send(t, map[string]any{"t": "state", "seq": 2, "dev": "display", "dp": map[string]any{"power": "on", "input": "hdmi2"}})
	a.send(t, map[string]any{"t": "hb", "seq": 3, "health": map[string]any{"cpu": 12, "uptime": "41d"}})
	if m := a.read(t); m["t"] != "ackseq" || m["seq"].(float64) != 3 {
		t.Fatalf("want ackseq 3, got %v", m)
	}

	// Command round trip: the room program acknowledges.
	done := make(chan error, 1)
	go func() { done <- g.Command("cp4-br14", "display", "power.off", nil, 2*time.Second) }()
	cmd := a.read(t)
	if cmd["t"] != "cmd" || cmd["action"] != "power.off" || cmd["dev"] != "display" {
		t.Fatalf("cmd = %v", cmd)
	}
	a.send(t, map[string]any{"t": "ack", "id": cmd["id"], "ok": true})
	if err := <-done; err != nil {
		t.Fatal(err)
	}

	// Reconnect: edge reports lastSeq 3; replaying seq 2 is ignored, seq 4 is stored.
	a.c.Close()
	time.Sleep(100 * time.Millisecond)
	b, welcome2 := dialAgent(t, addr, "cp4-br14", "s3cret")
	if welcome2["lastSeq"].(float64) != 3 {
		t.Fatalf("lastSeq after reconnect = %v", welcome2["lastSeq"])
	}
	before := sink.count("state")
	b.send(t, map[string]any{"t": "state", "seq": 2, "replay": true, "dev": "display", "dp": map[string]any{"power": "on"}})
	b.send(t, map[string]any{"t": "state", "seq": 4, "replay": true, "dev": "display", "dp": map[string]any{"power": "off"}})
	b.send(t, map[string]any{"t": "hb", "seq": 5, "health": map[string]any{"cpu": 9}})
	b.read(t)
	if got := sink.count("state") - before; got != 1 {
		t.Fatalf("want 1 new state record after replay, got %d", got)
	}
	ag := g.Agents()[0]
	if !ag.Connected || ag.Points["display"]["power"] != "off" || ag.Platform != "crestron" {
		t.Fatalf("agent view = %+v", ag)
	}
}

func TestCommandWhenOffline(t *testing.T) {
	g, _ := start(t, &collect{})
	if err := g.Command("cp4-br14", "display", "power.off", nil, time.Second); err != ErrAgentOffline {
		t.Fatalf("want ErrAgentOffline, got %v", err)
	}
}

func TestPlainTokenLogin(t *testing.T) {
	sink := &collect{}
	g := New(Config{Listen: "127.0.0.1:0", PlainListen: "127.0.0.1:0", Agents: map[string]string{"rmc4-lab": "tok123", "other": "x"},
		PlainAgents: map[string]string{"rmc4-lab": "127.0.0.1"}, Heartbeat: 30}, sink)
	if _, err := g.Listen(); err != nil {
		t.Fatal(err)
	}
	go g.Serve()
	defer g.Close()
	login := func(agent, token string) map[string]any {
		c, err := net.Dial("tcp", g.PlainAddr().String())
		if err != nil {
			t.Fatal(err)
		}
		a := &fakeAgent{c: c, r: bufio.NewReader(c)}
		a.read(t) // challenge
		a.send(t, map[string]any{"t": "hello", "agent": agent, "platform": "crestron", "token": token})
		return a.read(t)
	}
	if m := login("rmc4-lab", "tok123"); m["t"] != "welcome" {
		t.Fatalf("valid token refused: %v", m)
	}
	if m := login("rmc4-lab", "wrong"); m["t"] != "error" {
		t.Fatalf("wrong token accepted: %v", m)
	}
	if m := login("other", "x"); m["t"] != "error" {
		t.Fatalf("agent not listed for plain login accepted: %v", m)
	}
	// Token login is refused on the TLS/HMAC listener.
	c, _ := net.Dial("tcp", g.ln.Addr().String())
	a := &fakeAgent{c: c, r: bufio.NewReader(c)}
	a.read(t)
	a.send(t, map[string]any{"t": "hello", "agent": "rmc4-lab", "token": "tok123"})
	if m := a.read(t); m["t"] != "error" {
		t.Fatalf("token accepted on main listener: %v", m)
	}
}

// The edge connects to a processor that only listens (Wi-Fi isolation, firewall on the edge PC).
func TestDialAgent(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	sink := &collect{}
	g := New(Config{Agents: map[string]string{"rmc4-lab": "tok123"}, PlainAgents: map[string]string{"rmc4-lab": "127.0.0.1"},
		DialAgents: map[string]string{"rmc4-lab": ln.Addr().String()}, Heartbeat: 30}, sink)
	go g.Serve()
	defer g.Close()
	ln.(*net.TCPListener).SetDeadline(time.Now().Add(5 * time.Second))
	c, err := ln.Accept()
	if err != nil {
		t.Fatalf("edge never connected: %v", err)
	}
	a := &fakeAgent{c: c, r: bufio.NewReader(c)}
	if m := a.read(t); m["t"] != "challenge" {
		t.Fatalf("want challenge, got %v", m)
	}
	a.send(t, map[string]any{"t": "hello", "agent": "rmc4-lab", "platform": "crestron", "token": "tok123"})
	if m := a.read(t); m["t"] != "welcome" {
		t.Fatalf("dialled agent refused: %v", m)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		for _, ag := range g.Agents() {
			if ag.ID == "rmc4-lab" && ag.Connected {
				return
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("agent not shown as connected")
}
