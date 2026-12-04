// Command vigil-edge runs the VIGIL Edge / Agent on a site.
//
//	vigil-edge -config /etc/vigil/edge.json
package main

import (
	"context"
	"encoding/json"
	"flag"
	"log"
	"net/http"
	"os"
	"os/signal"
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

const version = "0.1.0"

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
	flag.Parse()

	b, err := os.ReadFile(*path)
	if err != nil {
		log.Fatalf("read config: %v", err)
	}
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
		go gw.Serve()
		defer gw.Close()
	}

	up := uplink.New(cfg.Uplink, st)
	go up.Run(ctx)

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

	ui := &localui.Server{Engine: eng, Gateway: gw, Uplink: up, Token: cfg.LocalToken, EdgeID: cfg.EdgeID, Version: version}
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
