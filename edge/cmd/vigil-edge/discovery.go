package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/pixora/vigil/edge/internal/discovery"
	"github.com/pixora/vigil/edge/internal/engine"
	"github.com/pixora/vigil/edge/internal/model"
)

// discoveryRunner scans 15 s after start, then on the configured interval, and whenever asked.
type discoveryRunner struct {
	sink     model.Sink
	onResult func([]discovery.Found) // called after each scan (DHCP follow-up)
	settings func() scanConfig
	now      chan []string

	mu      sync.Mutex
	at      time.Time
	last    []discovery.Found
	running bool
	started time.Time
	lastErr string
	scope   []string
}

func newDiscoveryRunner(sink model.Sink, settings func() scanConfig) *discoveryRunner {
	return &discoveryRunner{sink: sink, settings: settings, now: make(chan []string, 1)}
}

// trigger queues a scan; subnets (CIDRs) override the configured scope for this scan only.
func (d *discoveryRunner) trigger(subnets []string) error {
	if _, err := parseSubnets(subnets); err != nil {
		return err
	}
	select {
	case d.now <- subnets:
	default: // a scan is already queued
	}
	return nil
}

func (d *discoveryRunner) latest() (time.Time, []discovery.Found) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.at, d.last
}

func (d *discoveryRunner) status() map[string]any {
	d.mu.Lock()
	defer d.mu.Unlock()
	scope := d.scope
	if len(scope) == 0 {
		for _, n := range discovery.LocalSubnets() {
			scope = append(scope, n.String())
		}
	}
	st := map[string]any{"running": d.running, "lastScan": nil, "found": len(d.last), "scope": scope, "error": d.lastErr}
	if !d.at.IsZero() {
		st["lastScan"] = d.at
	}
	if d.running {
		st["startedAt"] = d.started
	}
	return st
}

func parseSubnets(list []string) ([]*net.IPNet, error) {
	var out []*net.IPNet
	for _, s := range list {
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		if !strings.Contains(s, "/") {
			s += "/32"
		}
		_, n, err := net.ParseCIDR(s)
		if err != nil {
			return nil, fmt.Errorf("%q is not a network like 192.168.1.0/24", s)
		}
		if ones, _ := n.Mask.Size(); ones < 20 {
			return nil, fmt.Errorf("%s is too large to scan (use /20 or smaller)", s)
		}
		out = append(out, n)
	}
	return out, nil
}

func (d *discoveryRunner) loop(ctx context.Context) {
	timer := time.NewTimer(15 * time.Second)
	defer timer.Stop()
	for {
		var override []string
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		case override = <-d.now:
		}
		cfg := d.settings()
		scope := cfg.Subnets
		if len(override) > 0 {
			scope = override
		}
		nets, _ := parseSubnets(scope)
		start := time.Now()
		d.mu.Lock()
		d.running, d.started, d.scope = true, start.UTC(), scope
		d.mu.Unlock()
		found, err := discovery.Scan(ctx, discovery.Options{Subnets: nets})
		d.mu.Lock()
		d.running = false
		if err != nil {
			d.lastErr = err.Error()
		} else {
			d.lastErr = ""
			d.at, d.last = time.Now().UTC(), found
		}
		d.mu.Unlock()
		if err != nil {
			log.Printf("discovery: %v", err)
		} else {
			d.sink.Put(model.Record{Kind: "discovery", Source: "edge", Data: found, Time: time.Now().UTC()})
			if d.onResult != nil {
				d.onResult(found)
			}
			log.Printf("discovery: %d devices in %s", len(found), time.Since(start).Round(time.Second))
		}
		iv := time.Duration(cfg.IntervalMin) * time.Minute
		if cfg.IntervalMin < 0 {
			iv = 1000 * time.Hour
		}
		timer.Reset(iv)
	}
}

var idRe = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,63}$`)

func deviceFromArgs(args map[string]any) (engine.DeviceConfig, error) {
	b, _ := json.Marshal(args)
	var dc engine.DeviceConfig
	if err := json.Unmarshal(b, &dc); err != nil {
		return dc, err
	}
	return dc, nil
}

func checkDevice(dc engine.DeviceConfig) error {
	if !idRe.MatchString(dc.ID) {
		return fmt.Errorf("device id %q: use letters, digits, dot, dash or underscore", dc.ID)
	}
	if dc.Driver == "" || (dc.Host == "" && dc.SerialPath == "") {
		return fmt.Errorf("a device needs a driver and an address (or serial port)")
	}
	return nil
}
