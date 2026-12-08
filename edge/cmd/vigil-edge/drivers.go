package main

import (
	"embed"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/pixora/vigil/edge/internal/driver"
)

// The drivers shipped inside the program (copied from the repository's drivers/ folder
// at build time). Drivers in the edge's drivers folder override these by id.
//
//go:embed builtin
var builtinDrivers embed.FS

func loadDrivers(dir string) map[string]*driver.Driver {
	out := map[string]*driver.Driver{}
	fs.WalkDir(builtinDrivers, "builtin", func(p string, e fs.DirEntry, err error) error {
		if err != nil || e.IsDir() || !strings.HasSuffix(p, ".json") {
			return err
		}
		b, _ := builtinDrivers.ReadFile(p)
		if d, err := driver.Parse(b); err == nil {
			out[d.ID] = d
		} else {
			log.Printf("built-in driver %s: %v", p, err)
		}
		return nil
	})
	if dir != "" {
		if _, err := os.Stat(dir); err == nil {
			disk, err := driver.LoadDir(dir)
			if err != nil {
				log.Printf("drivers folder: %v", err)
			}
			for id, d := range disk {
				out[id] = d
			}
		}
	}
	return out
}

// extractDrivers writes the built-in drivers to dir (used by the installer), keeping files already there.
func extractDrivers(dir string) error {
	return fs.WalkDir(builtinDrivers, "builtin", func(p string, e fs.DirEntry, err error) error {
		if err != nil || e.IsDir() {
			return err
		}
		dst := filepath.Join(dir, filepath.FromSlash(strings.TrimPrefix(p, "builtin/")))
		if _, err := os.Stat(dst); err == nil {
			return nil
		}
		b, _ := builtinDrivers.ReadFile(p)
		os.MkdirAll(filepath.Dir(dst), 0o755)
		return os.WriteFile(dst, b, 0o644)
	})
}

type driverInfo struct {
	ID        string   `json:"id"`
	Vendor    string   `json:"vendor"`
	Family    string   `json:"family"`
	Class     string   `json:"class"`
	Models    []string `json:"models"`
	Transport string   `json:"transport"`
	Port      int      `json:"port,omitempty"`
	Ports     []int    `json:"ports,omitempty"`
	Status    string   `json:"status"`
	Commands  []string `json:"commands"`
}

func driverList(m map[string]*driver.Driver) []driverInfo {
	out := make([]driverInfo, 0, len(m))
	for _, d := range m {
		cmds := make([]string, 0, len(d.Commands))
		for k := range d.Commands {
			cmds = append(cmds, k)
		}
		sort.Strings(cmds)
		out = append(out, driverInfo{ID: d.ID, Vendor: d.Vendor, Family: d.Family, Class: d.Class, Models: d.Models,
			Transport: d.Transport.Type, Port: d.Transport.Port, Ports: d.Transport.Ports, Status: d.Status, Commands: cmds})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Vendor+out[i].ID < out[j].Vendor+out[j].ID })
	return out
}
