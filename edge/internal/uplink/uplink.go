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
	"sync/atomic"
	"time"

	"github.com/pixora/vigil/edge/internal/model"
	"github.com/pixora/vigil/edge/internal/store"
)

// Config for the uplink. An empty URL means "offline site": records stay local.
type Config struct {
	URL        string `json:"url"`   // e.g. https://ksa.vigil.pixora.io/v1/ingest
	Token      string `json:"token"` // edge enrolment token
	EdgeID     string `json:"edgeId"`
	CursorFile string `json:"cursorFile"`
	BatchSize  int    `json:"batchSize"`
}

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
		Records []model.Record `json:"records"`
	}{u.cfg.EdgeID, recs})
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, u.cfg.URL, bytes.NewReader(body))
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
