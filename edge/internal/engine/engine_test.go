package engine

import (
	"bufio"
	"context"
	"crypto/md5"
	"encoding/hex"
	"net"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pixora/vigil/edge/internal/driver"
	"github.com/pixora/vigil/edge/internal/model"
)

// fakeProjector speaks PJLink class 1 with password authentication.
type fakeProjector struct {
	mu    sync.Mutex
	power string
	ln    net.Listener
}

func startProjector(t *testing.T, password string) *fakeProjector {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	p := &fakeProjector{power: "0", ln: ln}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go p.serve(c, password)
		}
	}()
	t.Cleanup(func() { ln.Close() })
	return p
}

func (p *fakeProjector) serve(c net.Conn, password string) {
	defer c.Close()
	const rnd = "498e4a67"
	sum := md5.Sum([]byte(rnd + password))
	digest := hex.EncodeToString(sum[:])
	c.Write([]byte("PJLINK 1 " + rnd + "\r"))
	r := bufio.NewReader(c)
	for {
		line, err := r.ReadString('\r')
		if err != nil {
			return
		}
		line = strings.TrimSuffix(line, "\r")
		if !strings.HasPrefix(line, digest) {
			c.Write([]byte("PJLINK ERRA\r"))
			return
		}
		cmd := strings.TrimPrefix(line, digest)
		p.mu.Lock()
		var resp string
		switch cmd {
		case "%1POWR ?":
			resp = "%1POWR=" + p.power
		case "%1POWR 1":
			p.power, resp = "1", "%1POWR=OK"
		case "%1POWR 0":
			p.power, resp = "0", "%1POWR=OK"
		case "%1LAMP ?":
			resp = "%1LAMP=18900 1"
		case "%1ERST ?":
			resp = "%1ERST=000000"
		case "%1INPT ?":
			resp = "%1INPT=31"
		case "%1NAME ?":
			resp = "%1NAME=Town hall 10"
		default:
			resp = "%1ERR1"
		}
		p.mu.Unlock()
		c.Write([]byte(resp + "\r"))
	}
}

type collect struct {
	mu   sync.Mutex
	recs []model.Record
}

func (c *collect) Put(r model.Record) { c.mu.Lock(); c.recs = append(c.recs, r); c.mu.Unlock() }

func TestPJLinkPollAndCommand(t *testing.T) {
	proj := startProjector(t, "secret")
	drv, err := driver.Load("../../../drivers/generic/pjlink-class1.json")
	if err != nil {
		t.Fatal(err)
	}
	host, port, _ := net.SplitHostPort(proj.ln.Addr().String())
	var pn int
	for _, ch := range port {
		pn = pn*10 + int(ch-'0')
	}
	sink := &collect{}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	eng, errs := New(ctx, []DeviceConfig{{ID: "proj-th10", Name: "Town hall projector", Room: "Town hall 10",
		Driver: drv.ID, Host: host, Port: pn, Params: map[string]any{"password": "secret"}}},
		map[string]*driver.Driver{drv.ID: drv}, sink)
	if len(errs) > 0 {
		t.Fatal(errs)
	}

	waitFor(t, func() bool {
		s := eng.Snapshots()[0]
		return s.Online && s.Points["power"] == "off" && s.Points["lightSourceHours"] == int64(18900) && s.Points["name"] == "Town hall 10"
	})

	if err := eng.Command("proj-th10", "power.on", nil); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool {
		proj.mu.Lock()
		defer proj.mu.Unlock()
		return proj.power == "1"
	})
	if err := eng.Command("proj-th10", "input.select", nil); err == nil {
		t.Fatal("input.select without input should fail")
	}
	if err := eng.Command("nope", "power.on", nil); err != ErrNoDevice {
		t.Fatalf("want ErrNoDevice, got %v", err)
	}
}

func TestWrongPasswordGoesOffline(t *testing.T) {
	proj := startProjector(t, "secret")
	drv, _ := driver.Load("../../../drivers/generic/pjlink-class1.json")
	host, port, _ := net.SplitHostPort(proj.ln.Addr().String())
	var pn int
	for _, ch := range port {
		pn = pn*10 + int(ch-'0')
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sink := &collect{}
	eng, _ := New(ctx, []DeviceConfig{{ID: "p", Driver: drv.ID, Host: host, Port: pn, Params: map[string]any{"password": "wrong"}}},
		map[string]*driver.Driver{drv.ID: drv}, sink)
	waitFor(t, func() bool { return eng.Snapshots()[0].Error != "" })
	waitFor(t, func() bool {
		sink.mu.Lock()
		defer sink.mu.Unlock()
		n := 0
		for _, r := range sink.recs {
			if r.Code == "device.offline" {
				n++
			}
		}
		return n == 1
	})
	if eng.Snapshots()[0].Online {
		t.Fatal("device should not be online with a wrong password")
	}
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("condition not met in time")
}

func TestTCPCheck(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}()
	_, port, _ := net.SplitHostPort(ln.Addr().String())
	var pn int
	for _, ch := range port {
		pn = pn*10 + int(ch-'0')
	}
	drv, err := driver.Parse([]byte(`{"id":"t.check","vendor":"T","family":"T","class":"ControlProcessor","version":"0.1.0","status":"beta",
		"transport":{"type":"tcpcheck","ports":[1,` + port + `],"interval":"5s","timeoutMs":500},"polls":[],"commands":{}}`))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	eng, errs := New(ctx, []DeviceConfig{{ID: "rmc4", Driver: drv.ID, Host: "127.0.0.1"}}, map[string]*driver.Driver{drv.ID: drv}, &collect{})
	if len(errs) > 0 {
		t.Fatal(errs)
	}
	waitFor(t, func() bool { s := eng.Snapshots()[0]; return s.Online && s.Points["openPorts"] == port })
	_ = pn
}

func TestPresenceLoopback(t *testing.T) {
	if _, err := exec.LookPath("ping"); err != nil {
		t.Skip("no ping command here")
	}
	drv, err := driver.Parse([]byte(`{"id":"generic.presence","vendor":"G","family":"G","class":"Other","version":"0.1.0","status":"beta","transport":{"type":"presence","interval":"10s"},"polls":[],"commands":{}}`))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	eng, errs := New(ctx, []DeviceConfig{{ID: "lo", Driver: drv.ID, Host: "127.0.0.1"}}, map[string]*driver.Driver{drv.ID: drv}, &collect{})
	if len(errs) > 0 {
		t.Fatal(errs)
	}
	waitFor(t, func() bool { s := eng.Snapshots()[0]; return s.Online || s.Error != "" })
	t.Logf("presence snapshot: %+v", eng.Snapshots()[0])
}
