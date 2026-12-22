package main

import (
	"context"
	"fmt"
	"log"
	"net"
	"os"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/pixora/vigil/edge/internal/ctrlgw"
	"github.com/pixora/vigil/edge/internal/driver"
	"github.com/pixora/vigil/edge/internal/engine"
	"github.com/pixora/vigil/edge/internal/model"
	st "github.com/pixora/vigil/edge/internal/store"
	"github.com/pixora/vigil/edge/internal/uplink"
)

// app is the running edge. The local console and the cloud both act through it.
type app struct {
	ctx     context.Context
	cfg     *cfgStore
	records *st.Store
	sink    model.Sink
	drivers map[string]*driver.Driver
	eng     *engine.Engine
	gw      *ctrlgw.Gateway
	disc    *discoveryRunner
	cloud   *cloud
	logs    *logSink
	started time.Time
}

// ---------- devices ----------

func (a *app) publishDevices() {
	var list []map[string]any
	for _, d := range a.eng.Snapshots() {
		list = append(list, map[string]any{"id": d.ID, "name": d.Name, "room": d.Room, "class": d.Class, "vendor": d.Vendor, "host": d.Host, "driver": d.Driver, "type": d.Type, "model": d.Model, "mac": d.MAC})
	}
	if len(list) > 0 {
		a.sink.Put(model.Record{Kind: "devices", Source: "driver", Data: list, Time: time.Now().UTC()})
	}
}

func (a *app) driverFor(dc engine.DeviceConfig) (*driver.Driver, error) {
	drv, ok := a.drivers[dc.Driver]
	if !ok {
		return nil, fmt.Errorf("driver %q is not installed on this edge", dc.Driver)
	}
	return drv, nil
}

func (a *app) AddDevice(dc engine.DeviceConfig) error {
	if err := checkDevice(dc); err != nil {
		return err
	}
	dc.MAC = normMAC(dc.MAC)
	if dc.MAC == "" {
		dc.MAC = a.macOf(dc.Host) // remember it, so the device is found again if DHCP moves it
	}
	drv, err := a.driverFor(dc)
	if err != nil {
		return err
	}
	if _, exists := a.eng.Config(dc.ID); exists {
		return fmt.Errorf("a device with id %s already exists", dc.ID)
	}
	if err := a.eng.Add(a.ctx, dc, drv, a.sink); err != nil {
		return err
	}
	a.saveDevices()
	a.publishDevices()
	log.Printf("device %s (%s) added: %s %s", dc.ID, dc.Name, dc.Driver, dc.Host)
	return nil
}

func (a *app) UpdateDevice(dc engine.DeviceConfig) error {
	old, ok := a.eng.Config(dc.ID)
	if !ok {
		return engine.ErrNoDevice
	}
	if dc.Driver == "" {
		dc.Driver = old.Driver
	}
	if dc.Host == "" && dc.SerialPath == "" {
		dc.Host, dc.SerialPath = old.Host, old.SerialPath
	}
	if dc.Params == nil {
		dc.Params = old.Params
	}
	if dc.Type == "" {
		dc.Type, dc.Vendor, dc.Model = old.Type, firstNonEmpty(dc.Vendor, old.Vendor), firstNonEmpty(dc.Model, old.Model)
	}
	dc.MAC = normMAC(firstNonEmpty(dc.MAC, old.MAC))
	if dc.MAC == "" || dc.Host != old.Host {
		dc.MAC = firstNonEmpty(a.macOf(dc.Host), dc.MAC)
	}
	if err := checkDevice(dc); err != nil {
		return err
	}
	drv, err := a.driverFor(dc)
	if err != nil {
		return err
	}
	if err := a.eng.Replace(a.ctx, dc, drv, a.sink); err != nil {
		return err
	}
	a.saveDevices()
	a.publishDevices()
	log.Printf("device %s updated", dc.ID)
	return nil
}

func (a *app) RemoveDevice(id string) error {
	if err := a.eng.Remove(id); err != nil {
		return err
	}
	a.saveDevices()
	a.sink.Put(model.Record{Kind: "event", Source: "edge", Device: id, Severity: model.Info, Code: "device.removed",
		Message: "device removed from this edge", Time: time.Now().UTC()})
	a.publishDevices()
	log.Printf("device %s removed", id)
	return nil
}

func (a *app) TestDevice(dc engine.DeviceConfig) (any, error) {
	if dc.Driver == "" || (dc.Host == "" && dc.SerialPath == "") {
		return nil, fmt.Errorf("choose a driver and enter an address first")
	}
	drv, err := a.driverFor(dc)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(a.ctx, 25*time.Second)
	defer cancel()
	snap, err := engine.Probe(ctx, dc, drv)
	return map[string]any{"online": snap.Online, "points": snap.Points}, err
}

func (a *app) saveDevices() {
	list := a.eng.Configs()
	if err := a.cfg.update(func(c *config) error { c.Devices = list; return nil }); err != nil {
		log.Printf("could not save device list: %v", err)
	}
}

// Command runs an action on "device" or "agent/device".
func (a *app) Command(id, action string, args map[string]any) error {
	if agent, dev, ok := strings.Cut(id, "/"); ok {
		return a.gw.Command(agent, dev, action, args, 10*time.Second)
	}
	return a.eng.Command(id, action, args)
}

// dispatch handles commands queued in the cloud dashboard.
func (a *app) dispatch(device, action string, args map[string]any) error {
	if device != "edge" {
		return a.Command(device, action, args)
	}
	switch action {
	case "discovery.scan":
		var subnets []string
		if s, ok := args["subnets"].(string); ok {
			subnets = strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == ' ' })
		}
		return a.disc.trigger(subnets)
	case "device.add":
		dc, err := deviceFromArgs(args)
		if err != nil {
			return err
		}
		return a.AddDevice(dc)
	case "device.update":
		dc, err := deviceFromArgs(args)
		if err != nil {
			return err
		}
		return a.UpdateDevice(dc)
	case "device.remove":
		id, _ := args["id"].(string)
		return a.RemoveDevice(id)
	case "device.test":
		dc, err := deviceFromArgs(args)
		if err != nil {
			return err
		}
		_, err = a.TestDevice(dc)
		return err
	case "edge.publish":
		a.publishDevices()
		a.health()
		return nil
	}
	return fmt.Errorf("unsupported edge action %q", action)
}

// ---------- cloud ----------

func (a *app) Pair(base, code string) (any, error) {
	c := a.cfg.get()
	res, err := pair(a.ctx, base, code, c.EdgeID)
	if err != nil {
		return nil, err
	}
	err = a.cfg.update(func(c *config) error {
		c.EdgeID, c.Site = res.Edge, res.SiteName
		c.Uplink.URL, c.Uplink.Token = strings.TrimRight(strings.TrimSpace(base), "/"), res.Token
		return nil
	})
	if err != nil {
		return nil, err
	}
	c = a.cfg.get()
	skipBacklog(a.records, c.Uplink.CursorFile)
	a.cloud.start(c.Uplink)
	a.publishDevices()
	a.health()
	a.disc.trigger(nil)
	log.Printf("paired with %s as %s (site %s)", c.Uplink.URL, c.EdgeID, res.SiteName)
	return map[string]any{"edge": res.Edge, "site": res.SiteName}, nil
}

func (a *app) Unpair() error {
	if err := a.cfg.update(func(c *config) error { c.Uplink.URL, c.Uplink.Token, c.Site = "", "", ""; return nil }); err != nil {
		return err
	}
	a.cloud.start(a.cfg.get().Uplink)
	log.Printf("disconnected from the cloud: running on-prem only")
	return nil
}

// ---------- controllers ----------

// SetControllerDial makes the edge connect to the processor (port > 0) instead of waiting for it.
func (a *app) SetControllerDial(id string, port int) error {
	err := a.cfg.update(func(c *config) error {
		ip := c.Controllers.PlainAgents[id]
		if _, ok := c.Controllers.Agents[id]; !ok || ip == "" {
			return fmt.Errorf("controller %s needs a LAN IP address first", id)
		}
		if port <= 0 {
			delete(c.Controllers.DialAgents, id)
			return nil
		}
		if port > 65535 {
			return fmt.Errorf("port must be 1-65535")
		}
		c.Controllers.DialAgents[id] = net.JoinHostPort(ip, fmt.Sprint(port))
		return nil
	})
	if err != nil {
		return err
	}
	c := a.cfg.get()
	a.gw.SetAgents(c.Controllers.Agents, c.Controllers.PlainAgents, c.Controllers.DialAgents)
	log.Printf("controller %s: edge connects to it = %v", id, port > 0)
	return nil
}

func (a *app) AddController(id, ip string) (map[string]any, error) {
	if !idRe.MatchString(id) {
		return nil, fmt.Errorf("controller id: use letters, digits, dot, dash or underscore")
	}
	if ip != "" && net.ParseIP(ip) == nil {
		return nil, fmt.Errorf("%q is not an IP address", ip)
	}
	secret := randomToken(24)
	err := a.cfg.update(func(c *config) error {
		if _, ok := c.Controllers.Agents[id]; ok {
			return fmt.Errorf("controller %s already exists", id)
		}
		c.Controllers.Agents[id] = secret
		if ip != "" {
			c.Controllers.PlainAgents[id] = ip
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	c := a.cfg.get()
	a.gw.SetAgents(c.Controllers.Agents, c.Controllers.PlainAgents, c.Controllers.DialAgents)
	a.refreshFirewall(&c)
	host := firstLANIP()
	port := 47800
	if _, p, err := net.SplitHostPort(c.Controllers.Listen); err == nil {
		fmt.Sscanf(p, "%d", &port)
	}
	out := map[string]any{"AgentId": id, "EdgeHost": host, "EdgePort": port, "Secret": secret, "UseTls": c.Controllers.CertFile != ""}
	if ip != "" && c.Controllers.PlainListen != "" {
		_, pp, _ := net.SplitHostPort(c.Controllers.PlainListen)
		out["PlainPort"] = pp
	}
	log.Printf("controller %s added", id)
	return out, nil
}

func (a *app) RemoveController(id string) error {
	err := a.cfg.update(func(c *config) error {
		if _, ok := c.Controllers.Agents[id]; !ok {
			return fmt.Errorf("no controller %s", id)
		}
		delete(c.Controllers.Agents, id)
		delete(c.Controllers.PlainAgents, id)
		delete(c.Controllers.DialAgents, id)
		return nil
	})
	if err != nil {
		return err
	}
	c := a.cfg.get()
	a.gw.SetAgents(c.Controllers.Agents, c.Controllers.PlainAgents, c.Controllers.DialAgents)
	a.refreshFirewall(&c)
	log.Printf("controller %s removed", id)
	return nil
}

// ---------- settings, status ----------

func (a *app) Settings() map[string]any {
	c := a.cfg.get()
	return map[string]any{"edgeId": c.EdgeID, "scanIntervalMin": c.Scan.IntervalMin, "scanSubnets": strings.Join(c.Scan.Subnets, ", "),
		"retentionDays": c.RetentionDays, "httpListen": c.HTTPListen}
}

func (a *app) SaveSettings(in map[string]any) error {
	return a.cfg.update(func(c *config) error {
		if v, ok := in["scanIntervalMin"].(float64); ok {
			if v != -1 && (v < 5 || v > 1440) {
				return fmt.Errorf("scan interval must be between 5 and 1440 minutes (or -1 for on request only)")
			}
			c.Scan.IntervalMin = int(v)
		}
		if v, ok := in["scanSubnets"].(string); ok {
			list := strings.FieldsFunc(v, func(r rune) bool { return r == ',' || r == ' ' || r == '\n' })
			if _, err := parseSubnets(list); err != nil {
				return err
			}
			c.Scan.Subnets = list
		}
		if v, ok := in["retentionDays"].(float64); ok {
			if v < 1 || v > 365 {
				return fmt.Errorf("history must be kept 1 to 365 days")
			}
			c.RetentionDays = int(v) // applies from the next restart
		}
		return nil
	})
}

func (a *app) Status() map[string]any {
	c := a.cfg.get()
	at, found := a.disc.latest()
	host, _ := os.Hostname()
	devs := a.eng.Snapshots()
	sort.Slice(devs, func(i, j int) bool { return devs[i].Room+devs[i].Name < devs[j].Room+devs[j].Name })
	agents := a.gw.Agents()
	known := map[string]bool{}
	for _, ag := range agents {
		known[ag.ID] = true
	}
	var ctl []map[string]any
	for _, ag := range agents {
		ctl = append(ctl, map[string]any{"id": ag.ID, "platform": ag.Platform, "model": ag.Model, "firmware": ag.Firmware, "connected": ag.Connected,
			"lastSeen": ag.LastSeen, "health": ag.Health, "devices": ag.Devices, "lanIp": c.Controllers.PlainAgents[ag.ID], "dial": c.Controllers.DialAgents[ag.ID]})
	}
	for id := range c.Controllers.Agents {
		if !known[id] {
			ctl = append(ctl, map[string]any{"id": id, "connected": false, "neverConnected": true, "lanIp": c.Controllers.PlainAgents[id], "dial": c.Controllers.DialAgents[id]})
		}
	}
	return map[string]any{
		"edge": map[string]any{"id": c.EdgeID, "site": c.Site, "version": version, "hostname": host, "os": runtime.GOOS + "/" + runtime.GOARCH,
			"ips": lanIPs(), "started": a.started, "uptimeSec": int(time.Since(a.started).Seconds()), "console": c.HTTPListen},
		"cloud":       a.cloud.status(),
		"devices":     devs,
		"controllers": ctl,
		"gateway":     map[string]any{"listen": c.Controllers.Listen, "plainListen": c.Controllers.PlainListen, "tls": c.Controllers.CertFile != ""},
		"discovery":   map[string]any{"status": a.disc.status(), "time": at, "devices": found},
		"time":        time.Now().UTC(),
	}
}

func (a *app) Drivers() any                { return driverList(a.drivers) }
func (a *app) Scan(subnets []string) error { return a.disc.trigger(subnets) }
func (a *app) Logs(n int) []string         { return a.logs.Tail(n) }
func (a *app) LocalToken() string          { return a.cfg.get().LocalToken }
func (a *app) PasswordHash() string        { return a.cfg.get().Console.PasswordHash }
func (a *app) SetPasswordHash(h string) error {
	return a.cfg.update(func(c *config) error { c.Console.PasswordHash = h; return nil })
}

// health reports this edge's own state to the platform (every minute).
func (a *app) health() {
	host, _ := os.Hostname()
	online := 0
	devs := a.eng.Snapshots()
	for _, d := range devs {
		if d.Online {
			online++
		}
	}
	connected := 0
	for _, ag := range a.gw.Agents() {
		if ag.Connected {
			connected++
		}
	}
	at, _ := a.disc.latest()
	a.sink.Put(model.Record{Kind: "health", Source: "edge", Time: time.Now().UTC(), Data: map[string]any{
		"hostname": host, "os": runtime.GOOS + "/" + runtime.GOARCH, "version": version, "ips": lanIPs(),
		"uptimeSec": int(time.Since(a.started).Seconds()), "devices": len(devs), "devicesOnline": online,
		"controllers": len(a.cfg.get().Controllers.Agents), "controllersConnected": connected, "lastScan": at,
	}})
}

func lanIPs() []string {
	var out []string
	ifs, _ := net.Interfaces()
	for _, i := range ifs {
		if i.Flags&net.FlagUp == 0 || i.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, _ := i.Addrs()
		for _, ad := range addrs {
			if n, ok := ad.(*net.IPNet); ok && n.IP.To4() != nil && !n.IP.IsLinkLocalUnicast() {
				out = append(out, n.IP.String())
			}
		}
	}
	return out
}

func firstLANIP() string {
	for _, ip := range lanIPs() {
		if p := net.ParseIP(ip); p != nil && p.IsPrivate() {
			return ip
		}
	}
	return ""
}

var _ = uplink.Config{}

// refreshFirewall keeps the Windows firewall in step with the control systems' LAN addresses.
func (a *app) refreshFirewall(c *config) {
	if runtime.GOOS != "windows" {
		return
	}
	exe, _ := os.Executable()
	if err := setFirewall(c, exe); err != nil {
		log.Printf("firewall: %v", err)
	}
}
