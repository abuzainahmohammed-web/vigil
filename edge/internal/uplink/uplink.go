// Package uplink forwards stored records to the VIGIL platform (cloud or on-prem).
// It only advances its cursor after the platform answers 2xx, so an outage of any
// length loses nothing that is still inside the store's retention window.
//
// v0.1 uses HTTPS batches. MQTT over TLS (spec target) replaces this once the
// platform broker is in place; the store and cursor logic stay the same.
package uplink

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"strings"
	"sync/atomic"
	"time"

	"github.com/pixora/vigil/edge/internal/model"
	"github.com/pixora/vigil/edge/internal/store"
)

// Config for the uplink. An empty URL means "offline site": records stay local.
type Config struct {
	URL        string `json:"url"`   // platform base URL, e.g. https://ksa.vigil.pixora.io or http://10.0.0.5:8443
	Token      string `json:"token"` // edge enrolment token
	EdgeID     string `json:"edgeId"`
	CursorFile string `json:"cursorFile"`
	BatchSize  int    `json:"batchSize"`
}

// Version is reported to the platform with every batch.
var Version = "dev"

// Uplink state is readable for the local UI.
type Uplink struct {
	cfg    Config
	st     *store.Store
	client *http.Client

	online  atomic.Bool
	lastOK  atomic.Int64
	pending atomic.Int64
}

func New(cfg Config, st *store.Store) *Uplink {
	if cfg.BatchSize == 0 {
		cfg.BatchSize = 500
	}
	return &Uplink{cfg: cfg, st: st, client: &http.Client{Timeout: 20 * time.Second}}
}

// Run loops until ctx ends.
func (u *Uplink) Run(ctx context.Context) {
	if u.cfg.URL == "" {
		log.Println("uplink: no platform URL configured, running offline (local history only)")
		return
	}
	backoff := time.Second
	for ctx.Err() == nil {
		sent, err := u.once(ctx)
		switch {
		case err != nil:
			u.online.Store(false)
			log.Printf("uplink: %v (retry in %s)", err, backoff)
			sleep(ctx, backoff)
			backoff = min(backoff*2, 2*time.Minute)
		case sent == 0:
			u.online.Store(true)
			backoff = time.Second
			sleep(ctx, 2*time.Second)
		default:
			u.online.Store(true)
			backoff = time.Second
		}
	}
}

func (u *Uplink) once(ctx context.Context) (int, error) {
	cur := store.LoadCursor(u.cfg.CursorFile)
	recs, next, err := u.st.Read(cur, u.cfg.BatchSize)
	if err != nil {
		return 0, err
	}
	u.pending.Store(int64(len(recs)))
	if len(recs) == 0 {
		return 0, nil
	}
	body, _ := json.Marshal(struct {
		Edge    string         `json:"edge"`
		Version string         `json:"version"`
		Records []model.Record `json:"records"`
	}{u.cfg.EdgeID, Version, recs})
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(u.cfg.URL, "/")+"/v1/ingest", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+u.cfg.Token)
	resp, err := u.client.Do(req)
	if err != nil {
		return 0, err
	}
	resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return 0, fmt.Errorf("platform answered %s", resp.Status)
	}
	if err := store.SaveCursor(u.cfg.CursorFile, next); err != nil {
		return 0, err
	}
	u.lastOK.Store(time.Now().Unix())
	return len(recs), nil
}

// Status for the local UI.
func (u *Uplink) Status() map[string]any {
	mode := "cloud"
	if u.cfg.URL == "" {
		mode = "offline-only"
	}
	var last any
	if t := u.lastOK.Load(); t > 0 {
		last = time.Unix(t, 0).UTC()
	}
	return map[string]any{"mode": mode, "connected": u.online.Load(), "lastDelivery": last, "backlogBatch": u.pending.Load()}
}

func sleep(ctx context.Context, d time.Duration) {
	select {
	case <-ctx.Done():
	case <-time.After(d):
	}
}

// Dispatcher runs a command on a device the edge knows ("proj-1" or "agent/device").
type Dispatcher func(device, action string, args map[string]any) error

type queuedCommand struct {
	ID     int64          `json:"id"`
	Device string         `json:"device"`
	Action string         `json:"action"`
	Args   map[string]any `json:"args"`
}

// RunCommands long-polls the platform for commands and reports each result.
// The edge only makes outbound requests, so it works behind NAT and client firewalls.
func (u *Uplink) RunCommands(ctx context.Context, do Dispatcher) {
	if u.cfg.URL == "" {
		return
	}
	base := strings.TrimRight(u.cfg.URL, "/")
	long := &http.Client{Timeout: 40 * time.Second}
	backoff := time.Second
	for ctx.Err() == nil {
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, base+"/v1/edge/commands?wait=25", nil)
		req.Header.Set("Authorization", "Bearer "+u.cfg.Token)
		resp, err := long.Do(req)
		if err != nil || resp.StatusCode/100 != 2 {
			if resp != nil {
				resp.Body.Close()
			}
			sleep(ctx, backoff)
			backoff = min(backoff*2, time.Minute)
			continue
		}
		backoff = time.Second
		var out struct {
			Commands []queuedCommand `json:"commands"`
		}
		json.NewDecoder(resp.Body).Decode(&out)
		resp.Body.Close()
		for _, c := range out.Commands {
			go u.execute(ctx, base, c, do)
		}
	}
}

func (u *Uplink) execute(ctx context.Context, base string, c queuedCommand, do Dispatcher) {
	err := do(c.Device, c.Action, c.Args)
	res := map[string]any{"ok": err == nil, "message": ""}
	if err != nil {
		res["message"] = err.Error()
	}
	b, _ := json.Marshal(res)
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, fmt.Sprintf("%s/v1/edge/commands/%d/result", base, c.ID), bytes.NewReader(b))
	req.Header.Set("Authorization", "Bearer "+u.cfg.Token)
	req.Header.Set("Content-Type", "application/json")
	if resp, err := u.client.Do(req); err == nil {
		resp.Body.Close()
	}
	log.Printf("command %d %s on %s: ok=%v %v", c.ID, c.Action, c.Device, err == nil, err)
}
