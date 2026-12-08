package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/pixora/vigil/edge/internal/store"
	"github.com/pixora/vigil/edge/internal/uplink"
)

// cloud runs the link to the VIGIL platform and restarts it when the settings change
// (pairing, unpairing, new address). Monitoring never stops while this happens.
type cloud struct {
	parent context.Context
	st     *store.Store
	do     uplink.Dispatcher

	mu     sync.Mutex
	cancel context.CancelFunc
	up     *uplink.Uplink
	cfg    uplink.Config
}

func (c *cloud) start(cfg uplink.Config) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.cancel != nil {
		c.cancel()
	}
	ctx, cancel := context.WithCancel(c.parent)
	c.cancel, c.cfg = cancel, cfg
	c.up = uplink.New(cfg, c.st)
	go c.up.Run(ctx)
	go c.up.RunCommands(ctx, c.do)
}

func (c *cloud) status() map[string]any {
	c.mu.Lock()
	up, cfg := c.up, c.cfg
	c.mu.Unlock()
	s := up.Status()
	s["url"] = cfg.URL
	s["paired"] = cfg.URL != "" && cfg.Token != ""
	return s
}

type pairResult struct {
	Edge     string `json:"edge"`
	Token    string `json:"token"`
	Site     string `json:"site"`
	SiteName string `json:"siteName"`
}

// pair exchanges a one-time pairing code (made in the cloud dashboard) for this edge's
// identity and token. Only outbound HTTPS is used.
func pair(ctx context.Context, base, code, edgeID string) (pairResult, error) {
	var res pairResult
	base = strings.TrimRight(strings.TrimSpace(base), "/")
	u, err := url.Parse(base)
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
		return res, fmt.Errorf("the cloud address must look like https://vigil.example.com")
	}
	if u.Scheme == "http" && !isPrivateHost(u.Hostname()) {
		return res, fmt.Errorf("use https:// for a cloud address on the internet")
	}
	host, _ := os.Hostname()
	body, _ := json.Marshal(map[string]any{"code": strings.ToUpper(strings.TrimSpace(code)), "edgeId": edgeID, "hostname": host,
		"version": version, "os": runtime.GOOS + "/" + runtime.GOARCH})
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, base+"/v1/pair", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	resp, err := (&http.Client{Timeout: 20 * time.Second}).Do(req)
	if err != nil {
		return res, fmt.Errorf("cannot reach %s: %v", base, err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode/100 != 2 {
		var e struct{ Error string }
		json.Unmarshal(b, &e)
		if e.Error == "" {
			e.Error = resp.Status
		}
		return res, fmt.Errorf("the cloud refused the code: %s", e.Error)
	}
	if err := json.Unmarshal(b, &res); err != nil || res.Token == "" || res.Edge == "" {
		return res, fmt.Errorf("unexpected answer from %s", base)
	}
	return res, nil
}

func isPrivateHost(h string) bool {
	if h == "localhost" {
		return true
	}
	if ip := net.ParseIP(h); ip != nil {
		return ip.IsPrivate() || ip.IsLoopback()
	}
	return strings.HasSuffix(h, ".local") || strings.HasSuffix(h, ".lan")
}

// skipBacklog moves the upload cursor to the end of local history, so a newly paired
// platform receives live data rather than weeks of history meant for another one.
func skipBacklog(st *store.Store, cursorFile string) {
	cur := store.LoadCursor(cursorFile)
	for {
		recs, next, err := st.Read(cur, 5000)
		if err != nil || len(recs) == 0 {
			break
		}
		cur = next
	}
	store.SaveCursor(cursorFile, cur)
}
