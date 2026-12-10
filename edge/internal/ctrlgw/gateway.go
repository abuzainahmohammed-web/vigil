// Package ctrlgw is the edge side of the VIGIL Controller Protocol (VCP v1).
// Control-system agents (Crestron, Q-SYS, Extron, AMX, Control4, RTI) connect here,
// authenticate with HMAC, and stream health, device state and events. Commands from
// VIGIL are sent back as named actions. See contracts/controller-protocol.md.
package ctrlgw

import (
	"bufio"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"net"
	"os"
	"sync"
	"time"

	"github.com/pixora/vigil/edge/internal/model"
)

// Config for the gateway.
type Config struct {
	Listen    string            `json:"listen"`   // e.g. ":47800"
	CertFile  string            `json:"certFile"` // optional TLS
	KeyFile   string            `json:"keyFile"`
	Agents    map[string]string `json:"agents"`    // agent id -> secret
	StateFile string            `json:"stateFile"` // persists last seq per agent
	Heartbeat int               `json:"heartbeat"` // seconds, default 30

	// LAN-only listener for agents that cannot do TLS or HMAC (e.g. Crestron SIMPL+).
	// Such agents send their secret as "token" and are accepted only from the listed IPs.
	PlainListen string            `json:"plainListen"` // e.g. "0.0.0.0:47801"
	PlainAgents map[string]string `json:"plainAgents"` // agent id -> allowed source IP
	// Agents the edge connects to (agent id -> "host:port"), for networks where the processor
	// cannot open a connection to the edge (Wi-Fi client isolation, firewalls). Same login as the
	// LAN listener: the agent must also be in Agents and PlainAgents with that host's IP.
	DialAgents map[string]string `json:"dialAgents,omitempty"`
}

// AgentInfo is the live view of one controller agent.
type AgentInfo struct {
	ID        string                    `json:"id"`
	Platform  string                    `json:"platform"`
	Model     string                    `json:"model"`
	Firmware  string                    `json:"firmware"`
	Version   string                    `json:"agentVersion"`
	Connected bool                      `json:"connected"`
	Since     time.Time                 `json:"since"`
	LastSeen  time.Time                 `json:"lastSeen"`
	Health    map[string]any            `json:"health"`
	Devices   []map[string]any          `json:"devices"`
	Points    map[string]map[string]any `json:"points"`
	LastSeq   int64                     `json:"lastSeq"`
}

// Agent is the gateway's record of a connected (or known) agent.
type Agent struct {
	AgentInfo
	conn    net.Conn
	writeMu sync.Mutex
	pending map[string]chan ack
}

type ack struct {
	OK  bool
	Msg string
}

// Gateway accepts agent connections.
type Gateway struct {
	cfg     Config
	sink    model.Sink
	ln      net.Listener
	plainLn net.Listener

	mu      sync.Mutex
	agents  map[string]*Agent
	cmdSeq  int64
	conns   sync.WaitGroup
	dialing map[string]bool
	stop    chan struct{}
}

// msg is any VCP message; unused fields stay empty.
type msg struct {
	T        string           `json:"t"`
	Nonce    string           `json:"nonce,omitempty"`
	V        int              `json:"v,omitempty"`
	Agent    string           `json:"agent,omitempty"`
	Platform string           `json:"platform,omitempty"`
	Model    string           `json:"model,omitempty"`
	FW       string           `json:"fw,omitempty"`
	AgentVer string           `json:"agentVersion,omitempty"`
	MAC      string           `json:"mac,omitempty"`
	Token    string           `json:"token,omitempty"`
	Session  string           `json:"session,omitempty"`
	HB       int              `json:"hb,omitempty"`
	LastSeq  *int64           `json:"lastSeq,omitempty"`
	Seq      int64            `json:"seq,omitempty"`
	TS       int64            `json:"ts,omitempty"`
	Replay   bool             `json:"replay,omitempty"`
	Health   map[string]any   `json:"health,omitempty"`
	List     []map[string]any `json:"list,omitempty"`
	Dev      string           `json:"dev,omitempty"`
	DP       map[string]any   `json:"dp,omitempty"`
	Sev      string           `json:"sev,omitempty"`
	Code     string           `json:"code,omitempty"`
	Msg      string           `json:"msg,omitempty"`
	ID       string           `json:"id,omitempty"`
	OK       *bool            `json:"ok,omitempty"`
	Action   string           `json:"action,omitempty"`
	Args     map[string]any   `json:"args,omitempty"`
}

// New creates a gateway; call Serve to start accepting.
func New(cfg Config, sink model.Sink) *Gateway {
	if cfg.Heartbeat == 0 {
		cfg.Heartbeat = 30
	}
	g := &Gateway{cfg: cfg, sink: sink, agents: map[string]*Agent{}, dialing: map[string]bool{}, stop: make(chan struct{})}
	g.loadSeqs()
	return g
}

// Listen opens the socket (TLS if a certificate is configured).
func (g *Gateway) Listen() (net.Addr, error) {
	var err error
	if g.cfg.CertFile != "" {
		cert, cerr := tls.LoadX509KeyPair(g.cfg.CertFile, g.cfg.KeyFile)
		if cerr != nil {
			return nil, cerr
		}
		g.ln, err = tls.Listen("tcp", g.cfg.Listen, &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12})
	} else {
		g.ln, err = net.Listen("tcp", g.cfg.Listen)
	}
	if err != nil {
		return nil, err
	}
	if g.cfg.PlainListen != "" {
		if g.plainLn, err = net.Listen("tcp", g.cfg.PlainListen); err != nil {
			g.ln.Close()
			return nil, err
		}
	}
	return g.ln.Addr(), nil
}

// PlainAddr is the LAN-only listener's address, if configured.
func (g *Gateway) PlainAddr() net.Addr {
	if g.plainLn == nil {
		return nil
	}
	return g.plainLn.Addr()
}

// Serve accepts connections until Close.
func (g *Gateway) Serve() error {
	if g.plainLn != nil {
		go g.accept(g.plainLn, true)
	}
	go g.dialLoop()
	if g.ln == nil {
		<-g.stop
		return nil
	}
	return g.accept(g.ln, false)
}

// dialLoop keeps a connection open to every agent in DialAgents, retrying every 10 s.
func (g *Gateway) dialLoop() {
	t := time.NewTicker(10 * time.Second)
	defer t.Stop()
	for {
		g.mu.Lock()
		var todo [][2]string
		for id, addr := range g.cfg.DialAgents {
			if a := g.agents[id]; (a != nil && a.Connected) || g.dialing[id] {
				continue
			}
			g.dialing[id] = true
			todo = append(todo, [2]string{id, addr})
		}
		g.mu.Unlock()
		for _, d := range todo {
			id, addr := d[0], d[1]
			g.conns.Add(1)
			go func() {
				defer g.conns.Done()
				defer func() { g.mu.Lock(); delete(g.dialing, id); g.mu.Unlock() }()
				c, err := net.DialTimeout("tcp", addr, 5*time.Second)
				if err != nil {
					return
				}
				select {
				case <-g.stop:
					c.Close()
					return
				default:
				}
				g.handle(c, true)
			}()
		}
		select {
		case <-g.stop:
			return
		case <-t.C:
		}
	}
}

func (g *Gateway) accept(ln net.Listener, plain bool) error {
	for {
		c, err := ln.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return nil
			}
			return err
		}
		g.conns.Add(1)
		go func() {
			defer g.conns.Done()
			g.handle(c, plain)
		}()
	}
}

// Close stops the listener, disconnects agents and waits for their handlers to finish.
func (g *Gateway) Close() error {
	var err error
	select {
	case <-g.stop:
	default:
		close(g.stop)
	}
	if g.ln != nil {
		err = g.ln.Close()
	}
	if g.plainLn != nil {
		g.plainLn.Close()
	}
	g.mu.Lock()
	for _, a := range g.agents {
		if a.conn != nil {
			a.conn.Close()
		}
	}
	g.mu.Unlock()
	g.conns.Wait()
	return err
}

func (g *Gateway) handle(c net.Conn, plain bool) {
	defer c.Close()
	r := bufio.NewReaderSize(c, 64*1024)
	nonceB := make([]byte, 16)
	rand.Read(nonceB)
	nonce := hex.EncodeToString(nonceB)
	if err := writeMsg(c, nil, msg{T: "challenge", Nonce: nonce, V: 1}); err != nil {
		return
	}
	c.SetReadDeadline(time.Now().Add(15 * time.Second))
	var hello msg
	if err := readMsg(r, &hello); err != nil || hello.T != "hello" {
		return
	}
	g.mu.Lock()
	secret, ok := g.cfg.Agents[hello.Agent]
	allowed, listed := g.cfg.PlainAgents[hello.Agent]
	g.mu.Unlock()
	if ok && plain {
		// Token login: only on the LAN listener, only for listed agents, only from their IP.
		host, _, _ := net.SplitHostPort(c.RemoteAddr().String())
		ok = listed && allowed == host && hello.Token != "" && hmac.Equal([]byte(hello.Token), []byte(secret))
	} else if ok {
		ok = validMAC(secret, nonce, hello.MAC)
	}
	if !ok {
		writeMsg(c, nil, msg{T: "error", Code: "auth"})
		g.sink.Put(model.Record{Kind: "event", Source: "controller:" + hello.Agent, Severity: model.Warning,
			Code: "agent.auth_failed", Message: "controller agent failed authentication from " + c.RemoteAddr().String(), Time: time.Now().UTC()})
		return
	}

	a := g.attach(hello, c)
	defer g.detach(a)
	last := a.LastSeq
	writeMsg(c, &a.writeMu, msg{T: "welcome", Session: nonce[:12], HB: g.cfg.Heartbeat, LastSeq: &last})

	for {
		c.SetReadDeadline(time.Now().Add(time.Duration(g.cfg.Heartbeat*3) * time.Second))
		var m msg
		if err := readMsg(r, &m); err != nil {
			return
		}
		g.onMessage(a, m)
	}
}

func validMAC(secret, nonce, got string) bool {
	h := hmac.New(sha256.New, []byte(secret))
	h.Write([]byte(nonce))
	want := hex.EncodeToString(h.Sum(nil))
	return hmac.Equal([]byte(want), []byte(got))
}

func (g *Gateway) attach(h msg, c net.Conn) *Agent {
	g.mu.Lock()
	defer g.mu.Unlock()
	a, ok := g.agents[h.Agent]
	if !ok {
		a = &Agent{AgentInfo: AgentInfo{ID: h.Agent, Points: map[string]map[string]any{}}}
		g.agents[h.Agent] = a
	}
	if a.conn != nil {
		a.conn.Close() // a newer session replaces the old one
	}
	a.Platform, a.Model, a.Firmware, a.Version = h.Platform, h.Model, h.FW, h.AgentVer
	a.Connected, a.Since, a.LastSeen, a.conn = true, time.Now().UTC(), time.Now().UTC(), c
	a.pending = map[string]chan ack{}
	g.sink.Put(model.Record{Kind: "event", Source: "controller:" + a.ID, Severity: model.Info, Code: "agent.connected",
		Message: fmt.Sprintf("%s %s connected (agent %s)", a.Platform, a.Model, a.Version), Time: time.Now().UTC()})
	return a
}

func (g *Gateway) detach(a *Agent) {
	g.mu.Lock()
	a.Connected = false
	a.conn = nil
	for _, ch := range a.pending {
		close(ch)
	}
	a.pending = nil
	g.mu.Unlock()
	g.saveSeqs()
	g.sink.Put(model.Record{Kind: "event", Source: "controller:" + a.ID, Severity: model.Warning, Code: "agent.disconnected",
		Message: "controller agent connection lost", Time: time.Now().UTC()})
}

func (g *Gateway) onMessage(a *Agent, m msg) {
	src := "controller:" + a.ID
	ts := time.Now().UTC()
	if m.TS > 0 {
		ts = time.UnixMilli(m.TS).UTC()
	}
	g.mu.Lock()
	a.LastSeen = time.Now().UTC()
	dup := m.Seq > 0 && m.Seq <= a.LastSeq
	if m.Seq > a.LastSeq {
		a.LastSeq = m.Seq
	}
	g.mu.Unlock()
	if dup {
		return // already stored before a reconnect
	}

	switch m.T {
	case "hb":
		g.mu.Lock()
		a.Health = m.Health
		g.mu.Unlock()
		g.sink.Put(model.Record{Kind: "health", Source: src, Data: m.Health, Time: ts, Replay: m.Replay})
		writeMsg(a.conn, &a.writeMu, msg{T: "ackseq", Seq: a.LastSeq})
		g.saveSeqs()
	case "devices":
		g.mu.Lock()
		a.Devices = m.List
		g.mu.Unlock()
		g.sink.Put(model.Record{Kind: "devices", Source: src, Data: m.List, Time: ts, Replay: m.Replay})
	case "state":
		g.mu.Lock()
		if a.Points[m.Dev] == nil {
			a.Points[m.Dev] = map[string]any{}
		}
		maps.Copy(a.Points[m.Dev], m.DP)
		g.mu.Unlock()
		g.sink.Put(model.Record{Kind: "state", Source: src, Device: a.ID + "/" + m.Dev, Points: m.DP, Time: ts, Replay: m.Replay})
	case "event":
		sev := model.Severity(m.Sev)
		if sev != model.Info && sev != model.Warning && sev != model.Critical {
			sev = model.Info
		}
		g.sink.Put(model.Record{Kind: "event", Source: src, Device: a.ID + "/" + m.Dev, Severity: sev, Code: m.Code, Message: m.Msg, Time: ts, Replay: m.Replay})
	case "ack":
		g.mu.Lock()
		ch := a.pending[m.ID]
		delete(a.pending, m.ID)
		g.mu.Unlock()
		if ch != nil {
			ok := m.OK != nil && *m.OK
			ch <- ack{OK: ok, Msg: m.Msg}
		}
	case "pong":
	default:
		log.Printf("ctrlgw: agent %s sent unknown message %q", a.ID, m.T)
	}
}

// ErrAgentOffline is returned when the agent is not connected.
var ErrAgentOffline = errors.New("controller agent is not connected")

// Command sends a named action to a device behind a controller and waits for the ack.
func (g *Gateway) Command(agentID, dev, action string, args map[string]any, timeout time.Duration) error {
	g.mu.Lock()
	a, ok := g.agents[agentID]
	if !ok || !a.Connected || a.conn == nil {
		g.mu.Unlock()
		return ErrAgentOffline
	}
	g.cmdSeq++
	id := fmt.Sprintf("c%d", g.cmdSeq)
	ch := make(chan ack, 1)
	a.pending[id] = ch
	conn := a.conn
	g.mu.Unlock()

	if err := writeMsg(conn, &a.writeMu, msg{T: "cmd", ID: id, Dev: dev, Action: action, Args: args}); err != nil {
		return err
	}
	select {
	case res, open := <-ch:
		if !open {
			return ErrAgentOffline
		}
		if !res.OK {
			return fmt.Errorf("controller refused %s: %s", action, res.Msg)
		}
		return nil
	case <-time.After(timeout):
		g.mu.Lock()
		if a.pending != nil {
			delete(a.pending, id)
		}
		g.mu.Unlock()
		return fmt.Errorf("controller did not answer %s within %s", action, timeout)
	}
}

// Agents returns a copy of every agent's state.
func (g *Gateway) Agents() []AgentInfo {
	g.mu.Lock()
	defer g.mu.Unlock()
	out := make([]AgentInfo, 0, len(g.agents))
	for _, a := range g.agents {
		cp := AgentInfo{ID: a.ID, Platform: a.Platform, Model: a.Model, Firmware: a.Firmware, Version: a.Version,
			Connected: a.Connected, Since: a.Since, LastSeen: a.LastSeen, Health: maps.Clone(a.Health),
			Devices: a.Devices, LastSeq: a.LastSeq, Points: map[string]map[string]any{}}
		for k, v := range a.Points {
			cp.Points[k] = maps.Clone(v)
		}
		out = append(out, cp)
	}
	return out
}

func (g *Gateway) loadSeqs() {
	if g.cfg.StateFile == "" {
		return
	}
	b, err := os.ReadFile(g.cfg.StateFile)
	if err != nil {
		return
	}
	var seqs map[string]int64
	if json.Unmarshal(b, &seqs) == nil {
		for id, s := range seqs {
			g.agents[id] = &Agent{AgentInfo: AgentInfo{ID: id, LastSeq: s, Points: map[string]map[string]any{}}}
		}
	}
}

func (g *Gateway) saveSeqs() {
	if g.cfg.StateFile == "" {
		return
	}
	g.mu.Lock()
	seqs := map[string]int64{}
	for id, a := range g.agents {
		seqs[id] = a.LastSeq
	}
	g.mu.Unlock()
	b, _ := json.Marshal(seqs)
	tmp := g.cfg.StateFile + ".tmp"
	if os.WriteFile(tmp, b, 0o640) == nil {
		os.Rename(tmp, g.cfg.StateFile)
	}
}

func readMsg(r *bufio.Reader, m *msg) error {
	line, err := r.ReadBytes('\n')
	if err != nil {
		return err
	}
	return json.Unmarshal(line, m)
}

func writeMsg(c net.Conn, mu *sync.Mutex, m msg) error {
	if c == nil {
		return ErrAgentOffline
	}
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	if mu != nil {
		mu.Lock()
		defer mu.Unlock()
	}
	c.SetWriteDeadline(time.Now().Add(5 * time.Second))
	_, err = c.Write(append(b, '\n'))
	return err
}

// SetAgents replaces the allowed agents (id -> secret) and LAN token agents (id -> IP).
// Takes effect at each agent's next login; agents removed here are disconnected now.
func (g *Gateway) SetAgents(agents, plain, dial map[string]string) {
	g.mu.Lock()
	g.cfg.Agents, g.cfg.PlainAgents, g.cfg.DialAgents = agents, plain, dial
	var drop []net.Conn
	for id, a := range g.agents {
		if _, ok := agents[id]; !ok && a.conn != nil {
			drop = append(drop, a.conn)
		}
	}
	g.mu.Unlock()
	for _, c := range drop {
		c.Close()
	}
}
