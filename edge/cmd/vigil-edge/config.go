package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"

	"github.com/pixora/vigil/edge/internal/ctrlgw"
	"github.com/pixora/vigil/edge/internal/engine"
	"github.com/pixora/vigil/edge/internal/uplink"
)

type scanConfig struct {
	IntervalMin int      `json:"intervalMin"`       // 0 = default 30; negative = only on request
	Subnets     []string `json:"subnets,omitempty"` // CIDRs; empty = this PC's own networks
}

type consoleConfig struct {
	PasswordHash string `json:"passwordHash,omitempty"` // pbkdf2-sha256$iter$salt$hash
}

type config struct {
	EdgeID        string                `json:"edgeId"`
	Site          string                `json:"site,omitempty"` // site name, filled in by pairing
	DataDir       string                `json:"dataDir"`
	RetentionDays int                   `json:"retentionDays"`
	DriversDir    string                `json:"driversDir"`
	HTTPListen    string                `json:"httpListen"`
	LocalToken    string                `json:"localToken"`
	LogFile       string                `json:"logFile,omitempty"`
	Uplink        uplink.Config         `json:"uplink"`
	Controllers   ctrlgw.Config         `json:"controllers"`
	Scan          scanConfig            `json:"scan"`
	Console       consoleConfig         `json:"console"`
	Devices       []engine.DeviceConfig `json:"devices"`
}

// trimBOM drops the UTF-8 byte-order mark Windows PowerShell writes.
func trimBOM(b []byte) []byte { return bytes.TrimPrefix(b, []byte("\xef\xbb\xbf")) }

func loadConfig(path string) (*config, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var c config
	if err := json.Unmarshal(trimBOM(b), &c); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	c.defaults()
	return &c, nil
}

func (c *config) defaults() {
	if c.RetentionDays == 0 {
		c.RetentionDays = 30
	}
	if c.HTTPListen == "" {
		c.HTTPListen = ":8080"
	}
	if c.DataDir == "" {
		c.DataDir = "data"
	}
	if c.Uplink.CursorFile == "" {
		c.Uplink.CursorFile = filepath.Join(c.DataDir, "uplink.cursor")
	}
	if c.Controllers.StateFile == "" {
		c.Controllers.StateFile = filepath.Join(c.DataDir, "controllers.json")
	}
	if c.Controllers.Agents == nil {
		c.Controllers.Agents = map[string]string{}
	}
	if c.Controllers.PlainAgents == nil {
		c.Controllers.PlainAgents = map[string]string{}
	}
	if c.Controllers.DialAgents == nil {
		c.Controllers.DialAgents = map[string]string{}
	}
	if c.Scan.IntervalMin == 0 {
		c.Scan.IntervalMin = 30
	}
	c.Uplink.EdgeID = c.EdgeID
}

// store keeps the running configuration and writes every change to disk atomically.
type cfgStore struct {
	path string
	mu   sync.Mutex
	c    config
}

func (s *cfgStore) get() config {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.c
	c.Devices = append([]engine.DeviceConfig(nil), s.c.Devices...)
	return c
}

// update changes the configuration and saves it; fn's error cancels the change.
func (s *cfgStore) update(fn func(c *config) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := s.c
	next.Controllers.Agents = cloneMap(s.c.Controllers.Agents)
	next.Controllers.PlainAgents = cloneMap(s.c.Controllers.PlainAgents)
	next.Controllers.DialAgents = cloneMap(s.c.Controllers.DialAgents)
	next.Devices = append([]engine.DeviceConfig(nil), s.c.Devices...)
	if err := fn(&next); err != nil {
		return err
	}
	next.Uplink.EdgeID = next.EdgeID
	if err := writeConfig(s.path, &next); err != nil {
		return err
	}
	s.c = next
	return nil
}

func writeConfig(path string, c *config) error {
	out, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, out, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func cloneMap(m map[string]string) map[string]string {
	out := make(map[string]string, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}
