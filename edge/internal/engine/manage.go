package engine

import (
	"context"
	"fmt"
	"sort"
	"time"

	"github.com/pixora/vigil/edge/internal/driver"
	"github.com/pixora/vigil/edge/internal/model"
)

// Remove stops a device and forgets it.
func (e *Engine) Remove(id string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if _, ok := e.devices[id]; !ok {
		return ErrNoDevice
	}
	if stop := e.stops[id]; stop != nil {
		stop()
	}
	delete(e.devices, id)
	delete(e.stops, id)
	return nil
}

// Replace swaps a device's settings (name, room, address, driver) and restarts its polling.
func (e *Engine) Replace(ctx context.Context, c DeviceConfig, drv *driver.Driver, sink model.Sink) error {
	dev, err := NewDevice(c, drv, sink)
	if err != nil {
		return err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if _, ok := e.devices[c.ID]; !ok {
		return ErrNoDevice
	}
	if stop := e.stops[c.ID]; stop != nil {
		stop()
	}
	e.start(ctx, dev)
	return nil
}

// Config returns the settings a device runs with.
func (e *Engine) Config(id string) (DeviceConfig, bool) {
	e.mu.RLock()
	defer e.mu.RUnlock()
	d, ok := e.devices[id]
	if !ok {
		return DeviceConfig{}, false
	}
	return d.cfg, true
}

// Configs lists every device's settings, sorted by id (what is saved to the config file).
func (e *Engine) Configs() []DeviceConfig {
	e.mu.RLock()
	defer e.mu.RUnlock()
	out := make([]DeviceConfig, 0, len(e.devices))
	for _, d := range e.devices {
		out = append(out, d.cfg)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

type discard struct{}

func (discard) Put(model.Record) {}

// Probe runs one check of a device configuration without adding it, so a technician
// can see whether address, port and driver are right before saving.
func Probe(ctx context.Context, c DeviceConfig, drv *driver.Driver) (Snapshot, error) {
	if c.ID == "" {
		c.ID = "probe"
	}
	d, err := NewDevice(c, drv, discard{})
	if err != nil {
		return Snapshot{}, err
	}
	defer d.conn.Close()
	done := make(chan struct{})
	go func() {
		defer close(done)
		switch drv.Transport.Type {
		case "tcpcheck":
			d.checkOnce()
		case "presence":
			d.presenceOnce(ctx)
		default:
			for i := range drv.Polls {
				d.poll(&drv.Polls[i])
			}
		}
	}()
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		return d.Snapshot(), fmt.Errorf("no result within 20 s")
	case <-ctx.Done():
		return d.Snapshot(), ctx.Err()
	}
	s := d.Snapshot()
	if !s.Online && s.Error != "" {
		return s, fmt.Errorf("%s", s.Error)
	}
	return s, nil
}
