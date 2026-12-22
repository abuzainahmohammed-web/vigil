package main

import (
	"context"
	"path/filepath"
	"sync"
	"testing"

	"github.com/pixora/vigil/edge/internal/engine"
	"github.com/pixora/vigil/edge/internal/model"
)

func TestNormMAC(t *testing.T) {
	for in, want := range map[string]string{"c4-42-68-2d-b6-4c": "C4:42:68:2D:B6:4C", "C442682DB64C": "C4:42:68:2D:B6:4C", "": "", "00:00:00:00:00:00": "", "zz": ""} {
		if got := normMAC(in); got != want {
			t.Errorf("normMAC(%q) = %q, want %q", in, got, want)
		}
	}
}

// A DHCP device moves: its MAC shows up at a new IP, and the edge follows it.
func TestFollowMACs(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var mu sync.Mutex
	var events []model.Record
	sink := model.SinkFunc(func(r model.Record) { mu.Lock(); events = append(events, r); mu.Unlock() })
	drivers := loadDrivers(t.TempDir())
	eng, _ := engine.New(ctx, nil, drivers, sink)
	a := &app{ctx: ctx, cfg: &cfgStore{path: filepath.Join(t.TempDir(), "edge.json")}, sink: sink, drivers: drivers, eng: eng}
	if err := a.AddDevice(engine.DeviceConfig{ID: "disc-10-0-0-50", Name: "Lobby display", Driver: "generic.presence", Host: "127.0.0.250", MAC: "aa-bb-cc-00-11-22"}); err != nil {
		t.Fatal(err)
	}
	if c, _ := a.eng.Config("disc-10-0-0-50"); c.MAC != "AA:BB:CC:00:11:22" {
		t.Fatalf("MAC not stored normalised: %q", c.MAC)
	}
	a.followMACs(map[string]string{"127.0.0.251": "AA:BB:CC:00:11:22", "127.0.0.9": "11:22:33:44:55:66"})
	c, _ := a.eng.Config("disc-10-0-0-50")
	if c.Host != "127.0.0.251" || c.MAC != "AA:BB:CC:00:11:22" || c.Name != "Lobby display" {
		t.Fatalf("device not moved: %+v", c)
	}
	if saved := a.cfg.get().Devices; len(saved) != 1 || saved[0].Host != "127.0.0.251" {
		t.Fatalf("new IP not saved: %+v", saved)
	}
	mu.Lock()
	defer mu.Unlock()
	found := false
	for _, e := range events {
		if e.Code == "device.ip_changed" && e.Device == "disc-10-0-0-50" {
			found = true
		}
	}
	if !found {
		t.Fatal("no device.ip_changed event")
	}
}
