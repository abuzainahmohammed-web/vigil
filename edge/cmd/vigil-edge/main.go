// Command vigil-edge runs the VIGIL Edge / Agent on a site.
//
//	vigil-edge -config /etc/vigil/edge.json
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/pixora/vigil/edge/internal/ctrlgw"
	"github.com/pixora/vigil/edge/internal/driver"
	"github.com/pixora/vigil/edge/internal/engine"
	"github.com/pixora/vigil/edge/internal/localui"
	"github.com/pixora/vigil/edge/internal/model"
	"github.com/pixora/vigil/edge/internal/store"
	"github.com/pixora/vigil/edge/internal/uplink"
)

const version = "0.4.0"

type config struct {
	EdgeID        string                `json:"edgeId"`
	DataDir       string                `json:"dataDir"`
	RetentionDays int                   `json:"retentionDays"`
	DriversDir    string                `json:"driversDir"`
	HTTPListen    string                `json:"httpListen"`
	LocalToken    string                `json:"localToken"`
	Uplink        uplink.Config         `json:"uplink"`
	Controllers   ctrlgw.Config         `json:"controllers"`
	Devices       []engine.DeviceConfig `json:"devices"`
}

func main() {
	path := flag.String("config", "/etc/vigil/edge.json", "configuration file")
	genCert := flag.String("gen-cert", "", "write a self-signed TLS certificate for the controller gateway to <dir> and exit")
	certHost := flag.String("cert-host", "", "IP address or DNS name the controllers use to reach this edge (with -gen-cert)")
	flag.Parse()
	if *genCert != "" {
		if err := generateCert(*genCert, *certHost); err != nil {
			log.Fatal(err)
		}
		return
	}
	uplink.Version = version

	b, err := os.ReadFile(*path)
	if err != nil {
		log.Fatalf("read config: %v", err)
	}
	b = trimBOM(b)
	var cfg config
	if err := json.Unmarshal(b, &cfg); err != nil {
		log.Fatalf("parse config: %v", err)
	}
	if cfg.RetentionDays == 0 {
		cfg.RetentionDays = 30
	}
	if cfg.HTTPListen == "" {
		cfg.HTTPListen = ":8080"
	}
	if cfg.Uplink.CursorFile == "" {
		cfg.Uplink.CursorFile = cfg.DataDir + "/uplink.cursor"
	}
	if cfg.Controllers.StateFile == "" {
		cfg.Controllers.StateFile = cfg.DataDir + "/controllers.json"
	}
	cfg.Uplink.EdgeID = cfg.EdgeID

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	st, err := store.Open(cfg.DataDir+"/records", time.Duration(cfg.RetentionDays)*24*time.Hour)
	if err != nil {
		log.Fatalf("store: %v", err)
	}
	defer st.Close()

	drivers, err := driver.LoadDir(cfg.DriversDir)
	if err != nil {
		log.Fatalf("drivers: %v", err)
	}
	log.Printf("vigil-edge %s (%s): %d drivers loaded", version, cfg.EdgeID, len(drivers))

	sink := model.Fanout{st}

	eng, errs := engine.New(ctx, cfg.Devices, drivers, sink)
	for _, e := range errs {
		log.Printf("device setup: %v", e)
		st.Put(model.Record{Kind: "event", Source: "edge", Severity: model.Warning, Code: "device.config", Message: e.Error()})
	}

	gw := ctrlgw.New(cfg.Controllers, sink)
	if cfg.Controllers.Listen != "" {
		addr, err := gw.Listen()
		if err != nil {
			log.Fatalf("controller gateway: %v", err)
		}
		log.Printf("controller gateway listening on %s", addr)
		if pa := gw.PlainAddr(); pa != nil {
			log.Printf("controller gateway LAN token listener on %s (agents: %v)", pa, cfg.Controllers.PlainAgents)
		}
		go gw.Serve()
		defer gw.Close()
	}

	up := uplink.New(cfg.Uplink, st)
	go up.Run(ctx)
	disc := newDiscoveryRunner(st)
	go disc.loop(ctx)

	publishDevices := func() {
		var list []map[string]any
		for _, d := range eng.Snapshots() {
			list = append(list, map[string]any{"id": d.ID, "name": d.Name, "room": d.Room, "class": d.Class, "vendor": d.Vendor, "host": d.Host, "driver": d.Driver})
		}
		if len(list) > 0 {
			st.Put(model.Record{Kind: "devices", Source: "driver", Data: list})
		}
	}

	go up.RunCommands(ctx, func(device, action string, args map[string]any) error {
		if device == "edge" {
			switch action {
			case "discovery.scan":
				disc.trigger()
				return nil
			case "device.add":
				dc, err := deviceFromArgs(args)
				if err != nil {
					return err
				}
				drv, ok := drivers[dc.Driver]
				if !ok {
					return fmt.Errorf("driver %q is not installed on this edge", dc.Driver)
				}
				if err := eng.Add(ctx, dc, drv, sink); err != nil {
					return err
				}
				if err := persistDevice(*path, dc); err != nil {
					log.Printf("device %s added but not saved to config: %v", dc.ID, err)
				}
				publishDevices()
				return nil
			}
			return fmt.Errorf("unsupported edge action %q", action)
		}
		if agent, dev, ok := strings.Cut(device, "/"); ok {
			return gw.Command(agent, dev, action, args, 10*time.Second)
		}
		return eng.Command(device, action, args)
	})

	// Tell the platform the names, rooms and types of driver devices (on start and every 10 min).
	go func() {
		publish := publishDevices
		publish()
		t := time.NewTicker(10 * time.Minute)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				publish()
			}
		}
	}()

	go func() {
		t := time.NewTicker(time.Hour)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				if err := st.Prune(); err != nil {
					log.Printf("prune: %v", err)
				}
			}
		}
	}()

	ui := &localui.Server{Engine: eng, Gateway: gw, Uplink: up, Discovery: disc.latest, Token: cfg.LocalToken, EdgeID: cfg.EdgeID, Version: version}
	srv := &http.Server{Addr: cfg.HTTPListen, Handler: ui.Handler(), ReadHeaderTimeout: 5 * time.Second}
	go func() {
		<-ctx.Done()
		shut, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		srv.Shutdown(shut)
	}()
	log.Printf("local UI on %s", cfg.HTTPListen)
	if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		log.Fatalf("http: %v", err)
	}
}

// trimBOM drops the UTF-8 byte-order mark Windows PowerShell writes.
func trimBOM(b []byte) []byte { return bytes.TrimPrefix(b, []byte("\xef\xbb\xbf")) }
