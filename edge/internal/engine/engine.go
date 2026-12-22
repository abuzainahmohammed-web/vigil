// Package engine runs drivers against devices: it polls on schedule, keeps the
// latest data points, executes commands, and reports changes to a sink.
package engine

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/pixora/vigil/edge/internal/discovery"
	"github.com/pixora/vigil/edge/internal/driver"
	"github.com/pixora/vigil/edge/internal/model"
	"github.com/pixora/vigil/edge/internal/transport"
)

// DeviceConfig is one device instance on site.
type DeviceConfig struct {
	ID         string         `json:"id"`
	Name       string         `json:"name"`
	Room       string         `json:"room"`
	Driver     string         `json:"driver"`
	Host       string         `json:"host,omitempty"`
	Port       int            `json:"port,omitempty"`
	SerialPath string         `json:"serialPath,omitempty"`
	Baud       int            `json:"baud,omitempty"`
	Params     map[string]any `json:"params,omitempty"`
	// What the network scan learned (picture, manufacturer, model); optional.
	Type   string `json:"type,omitempty"`
	Vendor string `json:"vendor,omitempty"`
	Model  string `json:"model,omitempty"`
	// MAC address: on DHCP networks the edge follows the device when its IP changes.
	MAC string `json:"mac,omitempty"`
}

// Device is a running device.
type Device struct {
	cfg    DeviceConfig
	drv    *driver.Driver
	conn   *transport.Conn
	sink   model.Sink
	params map[string]any

	mu      sync.RWMutex
	points  map[string]any
	online  bool
	alerted bool // offline alert already sent for this outage
	lastErr string
	seen    time.Time
}

// Snapshot is what the local UI and API show.
type Snapshot struct {
	ID       string         `json:"id"`
	Name     string         `json:"name"`
	Room     string         `json:"room"`
	Driver   string         `json:"driver"`
	Host     string         `json:"host,omitempty"`
	Port     int            `json:"port,omitempty"`
	Vendor   string         `json:"vendor"`
	Class    string         `json:"class"`
	Type     string         `json:"type,omitempty"`
	Model    string         `json:"model,omitempty"`
	MAC      string         `json:"mac,omitempty"`
	Online   bool           `json:"online"`
	LastSeen time.Time      `json:"lastSeen"`
	Error    string         `json:"error,omitempty"`
	Points   map[string]any `json:"points"`
	Commands []string       `json:"commands"`
}

// NewDevice binds a config to its driver.
func NewDevice(cfg DeviceConfig, drv *driver.Driver, sink model.Sink) (*Device, error) {
	params := map[string]any{}
	for k, p := range drv.Params {
		if p.Default != nil {
			params[k] = p.Default
		}
	}
	maps.Copy(params, cfg.Params)

	opt := transport.Options{
		Kind:       drv.Transport.Type,
		EOL:        drv.Transport.EOL,
		ReadMode:   drv.Transport.Read,
		Timeout:    time.Duration(drv.Transport.TimeoutMs) * time.Millisecond,
		Persistent: drv.Transport.Persistent == nil || *drv.Transport.Persistent,
		Auth:       drv.Transport.Auth,
	}
	if pw, ok := params["password"].(string); ok {
		opt.Password = pw
	}
	switch drv.Transport.Type {
	case "presence":
		if cfg.Host == "" {
			return nil, fmt.Errorf("device %s: host is required", cfg.ID)
		}
	case "tcpcheck":
		if cfg.Host == "" || len(drv.Transport.Ports) == 0 {
			return nil, fmt.Errorf("device %s: host is required (and the driver must list ports)", cfg.ID)
		}
	case "tcp":
		port := cfg.Port
		if port == 0 {
			port = drv.Transport.Port
		}
		if cfg.Host == "" || port == 0 {
			return nil, fmt.Errorf("device %s: host and port are required", cfg.ID)
		}
		opt.Address = fmt.Sprintf("%s:%d", cfg.Host, port)
	case "serial":
		opt.SerialPath = cfg.SerialPath
		opt.Baud = cfg.Baud
		if opt.Baud == 0 {
			opt.Baud = drv.Transport.Baud
		}
		if opt.SerialPath == "" || opt.Baud == 0 {
			return nil, fmt.Errorf("device %s: serialPath and baud are required", cfg.ID)
		}
	}
	return &Device{cfg: cfg, drv: drv, conn: transport.New(opt), sink: sink, params: params, points: map[string]any{}}, nil
}

// Run polls until ctx is cancelled. Each poll runs on its own interval.
func (d *Device) Run(ctx context.Context) {
	if d.drv.Transport.Type == "tcpcheck" {
		d.runCheck(ctx)
		return
	}
	if d.drv.Transport.Type == "presence" {
		d.runPresence(ctx)
		return
	}
	next := make([]time.Time, len(d.drv.Polls))
	tick := time.NewTicker(250 * time.Millisecond)
	defer tick.Stop()
	defer d.conn.Close()
	for {
		now := time.Now()
		for i := range d.drv.Polls {
			if now.Before(next[i]) {
				continue
			}
			p := &d.drv.Polls[i]
			next[i] = now.Add(p.Interval())
			d.poll(p)
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// runCheck probes TCP ports for devices that are monitored by reachability only
// (e.g. a control processor before its VIGIL agent is loaded).
func (d *Device) runCheck(ctx context.Context) {
	iv, err := time.ParseDuration(d.drv.Transport.Interval)
	if err != nil || iv < 5*time.Second {
		iv = 30 * time.Second
	}
	for {
		d.checkOnce()
		select {
		case <-ctx.Done():
			return
		case <-time.After(iv):
		}
	}
}

func (d *Device) checkOnce() {
	timeout := time.Duration(d.drv.Transport.TimeoutMs) * time.Millisecond
	if timeout <= 0 {
		timeout = 2 * time.Second
	}
	{
		var open []string
		var best time.Duration
		for _, p := range d.drv.Transport.Ports {
			start := time.Now()
			c, err := net.DialTimeout("tcp", net.JoinHostPort(d.cfg.Host, strconv.Itoa(p)), timeout)
			if err == nil {
				c.Close()
				rtt := time.Since(start)
				if best == 0 || rtt < best {
					best = rtt
				}
				open = append(open, strconv.Itoa(p))
			}
		}
		if len(open) == 0 {
			d.setOffline(fmt.Errorf("no answer on ports %v", d.drv.Transport.Ports))
		} else {
			d.update(map[string]any{"openPorts": strings.Join(open, ","), "latencyMs": best.Milliseconds()})
		}
	}
}

func (d *Device) poll(p *driver.Poll) {
	resp, err := d.exchange(p.Send)
	if err != nil {
		d.setOffline(err)
		return
	}
	pts, ok := p.Extract(resp)
	if !ok {
		d.mu.Lock()
		d.lastErr = fmt.Sprintf("unexpected reply %q to %q", resp, p.Send)
		d.mu.Unlock()
		return
	}
	d.update(pts)
}

func (d *Device) exchange(tmpl string) (string, error) {
	rendered, err := driver.Render(tmpl, d.params)
	if err != nil {
		return "", err
	}
	req, err := d.drv.Encode(rendered)
	if err != nil {
		return "", err
	}
	b, err := d.conn.Exchange(req)
	if err != nil {
		return "", err
	}
	return d.drv.Decode(b), nil
}

// Command runs a named action such as "power.off".
func (d *Device) Command(action string, args map[string]any) error {
	c, ok := d.drv.Commands[action]
	if !ok {
		return fmt.Errorf("unsupported action %q for driver %s", action, d.drv.ID)
	}
	values := maps.Clone(d.params)
	maps.Copy(values, args)
	rendered, err := driver.Render(c.Send, values)
	if err != nil {
		return err
	}
	req, err := d.drv.Encode(rendered)
	if err != nil {
		return err
	}
	b, err := d.conn.Exchange(req)
	if err != nil {
		d.setOffline(err)
		return err
	}
	if resp := d.drv.Decode(b); !c.Matches(resp) {
		return fmt.Errorf("device refused %s: %q", action, resp)
	}
	d.sink.Put(model.Record{Kind: "event", Source: "driver", Device: d.cfg.ID, Severity: model.Info,
		Code: "command.ok", Message: action, Time: time.Now().UTC()})
	return nil
}

func (d *Device) update(pts map[string]any) {
	d.mu.Lock()
	wasOnline := d.online
	changed := map[string]any{}
	for k, v := range pts {
		if old, ok := d.points[k]; !ok || old != v {
			changed[k] = v
			d.points[k] = v
		}
	}
	d.online, d.seen, d.lastErr, d.alerted = true, time.Now().UTC(), "", false
	d.mu.Unlock()

	if !wasOnline {
		changed["online"] = true
	}
	if len(changed) > 0 {
		d.sink.Put(model.Record{Kind: "state", Source: "driver", Device: d.cfg.ID, Points: changed, Time: time.Now().UTC()})
	}
}

func (d *Device) setOffline(err error) {
	d.mu.Lock()
	notify := !d.alerted // covers devices that never came online after install
	d.online, d.lastErr, d.alerted = false, err.Error(), true
	d.mu.Unlock()
	if notify {
		d.sink.Put(model.Record{Kind: "state", Source: "driver", Device: d.cfg.ID, Points: map[string]any{"online": false}, Time: time.Now().UTC()})
		d.sink.Put(model.Record{Kind: "event", Source: "driver", Device: d.cfg.ID, Severity: model.Warning,
			Code: "device.offline", Message: err.Error(), Time: time.Now().UTC()})
	}
}

// Snapshot returns the current view of the device.
func (d *Device) Snapshot() Snapshot {
	d.mu.RLock()
	defer d.mu.RUnlock()
	cmds := make([]string, 0, len(d.drv.Commands))
	for k := range d.drv.Commands {
		cmds = append(cmds, k)
	}
	vendor, class := d.drv.Vendor, d.drv.Class
	if d.cfg.Vendor != "" {
		vendor = d.cfg.Vendor
	}
	if d.cfg.Type != "" {
		class = discovery.TypeLabel(d.cfg.Type)
	}
	return Snapshot{ID: d.cfg.ID, Name: d.cfg.Name, Room: d.cfg.Room, Driver: d.drv.ID, Host: d.cfg.Host, Port: d.cfg.Port, Vendor: vendor,
		Class: class, Type: d.cfg.Type, Model: d.cfg.Model, MAC: d.cfg.MAC, Online: d.online, LastSeen: d.seen, Error: d.lastErr, Points: maps.Clone(d.points), Commands: cmds}
}

// Engine owns all driver-based devices on the site.
type Engine struct {
	mu      sync.RWMutex
	devices map[string]*Device
	stops   map[string]context.CancelFunc
}

// New starts every device. Devices whose driver is missing are reported, not fatal.
func New(ctx context.Context, cfgs []DeviceConfig, drivers map[string]*driver.Driver, sink model.Sink) (*Engine, []error) {
	e := &Engine{devices: map[string]*Device{}, stops: map[string]context.CancelFunc{}}
	var errs []error
	for _, c := range cfgs {
		drv, ok := drivers[c.Driver]
		if !ok {
			errs = append(errs, fmt.Errorf("device %s: driver %q not installed (request it in the Driver Library)", c.ID, c.Driver))
			continue
		}
		dev, err := NewDevice(c, drv, sink)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		e.start(ctx, dev)
	}
	return e, errs
}

// Add starts a new device at run time (e.g. adopted from discovery).
func (e *Engine) Add(ctx context.Context, c DeviceConfig, drv *driver.Driver, sink model.Sink) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if _, exists := e.devices[c.ID]; exists {
		return fmt.Errorf("device %s already exists", c.ID)
	}
	dev, err := NewDevice(c, drv, sink)
	if err != nil {
		return err
	}
	e.start(ctx, dev)
	return nil
}

func (e *Engine) start(ctx context.Context, dev *Device) {
	dctx, cancel := context.WithCancel(ctx)
	e.devices[dev.cfg.ID] = dev
	e.stops[dev.cfg.ID] = cancel
	go dev.Run(dctx)
}

// Snapshots lists every device.
func (e *Engine) Snapshots() []Snapshot {
	e.mu.RLock()
	defer e.mu.RUnlock()
	out := make([]Snapshot, 0, len(e.devices))
	for _, d := range e.devices {
		out = append(out, d.Snapshot())
	}
	return out
}

// ErrNoDevice is returned for unknown device ids.
var ErrNoDevice = errors.New("no such device")

// Command routes an action to a driver-based device.
func (e *Engine) Command(id, action string, args map[string]any) error {
	e.mu.RLock()
	d, ok := e.devices[id]
	e.mu.RUnlock()
	if !ok {
		return ErrNoDevice
	}
	return d.Command(action, args)
}
