package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"regexp"
	"sync"
	"time"

	"github.com/pixora/vigil/edge/internal/discovery"
	"github.com/pixora/vigil/edge/internal/engine"
	"github.com/pixora/vigil/edge/internal/model"
)

// discoveryRunner scans 15 s after start, every 30 min, and whenever asked.
type discoveryRunner struct {
	sink model.Sink
	now  chan struct{}

	mu   sync.Mutex
	at   time.Time
	last []discovery.Found
}

func newDiscoveryRunner(sink model.Sink) *discoveryRunner {
	return &discoveryRunner{sink: sink, now: make(chan struct{}, 1)}
}

func (d *discoveryRunner) trigger() {
	select {
	case d.now <- struct{}{}:
	default: // a scan is already queued
	}
}

func (d *discoveryRunner) latest() (time.Time, any) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.at, d.last
}

func (d *discoveryRunner) loop(ctx context.Context) {
	timer := time.NewTimer(15 * time.Second)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		case <-d.now:
		}
		start := time.Now()
		found, err := discovery.Scan(ctx, discovery.Options{})
		if err != nil {
			log.Printf("discovery: %v", err)
		} else {
			d.mu.Lock()
			d.at, d.last = time.Now().UTC(), found
			d.mu.Unlock()
			d.sink.Put(model.Record{Kind: "discovery", Source: "edge", Data: found})
			log.Printf("discovery: %d devices in %s", len(found), time.Since(start).Round(time.Second))
		}
		timer.Reset(30 * time.Minute)
	}
}

var idRe = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,63}$`)

func deviceFromArgs(args map[string]any) (engine.DeviceConfig, error) {
	b, _ := json.Marshal(args)
	var dc engine.DeviceConfig
	if err := json.Unmarshal(b, &dc); err != nil {
		return dc, err
	}
	if !idRe.MatchString(dc.ID) || dc.Driver == "" || (dc.Host == "" && dc.SerialPath == "") {
		return dc, fmt.Errorf("device.add needs a valid id, a driver and a host (or serial port)")
	}
	return dc, nil
}

// persistDevice appends the device to the config file, keeping every other setting as is.
func persistDevice(path string, dc engine.DeviceConfig) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var cfg map[string]any
	if err := json.Unmarshal(trimBOM(b), &cfg); err != nil {
		return err
	}
	list, _ := cfg["devices"].([]any)
	cfg["devices"] = append(list, dc)
	out, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, out, 0o640); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
