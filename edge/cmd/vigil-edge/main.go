// Command vigil-edge runs the VIGIL Edge on a site: it monitors devices, scans the network,
// talks to control-system agents, serves the on-prem console and links to the VIGIL cloud.
//
//	vigil-edge -config C:\ProgramData\Pixora\VIGIL Edge\edge.json   run
//	vigil-edge install [-import <old edge.json>]                    install on Windows (administrator)
//	vigil-edge uninstall [-purge]                                   remove from Windows
//	vigil-edge version
package main

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/pixora/vigil/edge/internal/ctrlgw"
	"github.com/pixora/vigil/edge/internal/discovery"
	"github.com/pixora/vigil/edge/internal/engine"
	"github.com/pixora/vigil/edge/internal/localui"
	"github.com/pixora/vigil/edge/internal/model"
	recstore "github.com/pixora/vigil/edge/internal/store"
	"github.com/pixora/vigil/edge/internal/uplink"
)

const version = "0.7.0"

func main() {
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "install":
			fs := flag.NewFlagSet("install", flag.ExitOnError)
			imp := fs.String("import", "", "existing edge.json to take the identity, cloud link, controllers and devices from")
			quiet := fs.Bool("quiet", false, "do not open the console in the browser when done")
			fs.Parse(os.Args[2:])
			if err := install(*imp, !*quiet); err != nil {
				fmt.Fprintln(os.Stderr, "\nInstallation failed:", err)
				os.Exit(1)
			}
			return
		case "uninstall":
			fs := flag.NewFlagSet("uninstall", flag.ExitOnError)
			purge := fs.Bool("purge", false, "also delete settings and history")
			fs.Parse(os.Args[2:])
			if err := uninstall(*purge); err != nil {
				fmt.Fprintln(os.Stderr, "Uninstall failed:", err)
				os.Exit(1)
			}
			return
		case "version", "-version", "--version":
			fmt.Println("vigil-edge", version)
			return
		}
	}
	path := flag.String("config", "edge.json", "configuration file")
	genCert := flag.String("gen-cert", "", "write a self-signed TLS certificate for the controller gateway to <dir> and exit")
	certHost := flag.String("cert-host", "", "IP address or DNS name the controllers use to reach this edge (with -gen-cert)")
	flag.Parse()
	if *genCert != "" {
		if _, err := generateCert(*genCert, *certHost); err != nil {
			log.Fatal(err)
		}
		return
	}
	if err := run(*path); err != nil {
		log.Fatal(err)
	}
}

func run(path string) error {
	cfg, err := loadConfig(path)
	if err != nil {
		return fmt.Errorf("read config: %w", err)
	}
	logs := newLogSink(cfg.LogFile, os.Stderr)
	log.SetOutput(logs)
	log.SetFlags(log.LstdFlags)
	uplink.Version = version

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	records, err := recstore.Open(filepath.Join(cfg.DataDir, "records"), time.Duration(cfg.RetentionDays)*24*time.Hour)
	if err != nil {
		return fmt.Errorf("history store: %w", err)
	}
	defer records.Close()

	a := &app{ctx: ctx, cfg: &cfgStore{path: path, c: *cfg}, records: records, sink: model.Fanout{records}, logs: logs, started: time.Now().UTC()}
	a.drivers = loadDrivers(cfg.DriversDir)
	log.Printf("vigil-edge %s (%s) starting: %d drivers, %d devices", version, cfg.EdgeID, len(a.drivers), len(cfg.Devices))

	var errs []error
	a.eng, errs = engine.New(ctx, cfg.Devices, a.drivers, a.sink)
	for _, e := range errs {
		log.Printf("device setup: %v", e)
		a.sink.Put(model.Record{Kind: "event", Source: "edge", Severity: model.Warning, Code: "device.config", Message: e.Error(), Time: time.Now().UTC()})
	}

	a.gw = ctrlgw.New(cfg.Controllers, a.sink)
	if cfg.Controllers.Listen != "" {
		addr, err := a.gw.Listen()
		if err != nil {
			log.Printf("controller gateway not started: %v", err)
		} else {
			log.Printf("controller gateway listening on %s", addr)
			if pa := a.gw.PlainAddr(); pa != nil {
				log.Printf("controller LAN token listener on %s", pa)
			}
			go a.gw.Serve()
			defer a.gw.Close()
		}
	}

	a.disc = newDiscoveryRunner(a.sink, func() scanConfig { return a.cfg.get().Scan })
	a.disc.onResult = func(found []discovery.Found) {
		m := map[string]string{}
		for _, f := range found {
			if f.MAC != "" {
				m[f.IP] = f.MAC
			}
		}
		a.followMACs(m)
	}
	go a.disc.loop(ctx)
	go every(ctx, 2*time.Minute, a.checkMoved)

	a.cloud = &cloud{parent: ctx, st: records, do: a.dispatch}
	a.cloud.start(cfg.Uplink)
	if cfg.Uplink.URL == "" {
		log.Printf("not paired with a VIGIL cloud: running on-prem (pair from the console)")
	}

	go every(ctx, 10*time.Minute, a.publishDevices)
	go every(ctx, time.Minute, a.health)
	go every(ctx, time.Hour, func() {
		if err := records.Prune(); err != nil {
			log.Printf("prune: %v", err)
		}
	})

	ui := &localui.Server{Backend: a}
	srv := &http.Server{Addr: cfg.HTTPListen, Handler: ui.Handler(), ReadHeaderTimeout: 5 * time.Second}
	go func() {
		<-ctx.Done()
		shut, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		srv.Shutdown(shut)
	}()
	log.Printf("console on http://%s", strings.Replace(cfg.HTTPListen, "0.0.0.0", "localhost", 1))
	if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		return fmt.Errorf("console port %s: %w", cfg.HTTPListen, err)
	}
	return nil
}

// every runs fn now and then on each tick until ctx ends.
func every(ctx context.Context, d time.Duration, fn func()) {
	fn()
	t := time.NewTicker(d)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			fn()
		}
	}
}

func randomToken(n int) string {
	b := make([]byte, n)
	rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}
