// Package discovery finds devices on the edge's own networks and suggests a VIGIL driver.
//
// Passive and cheap first (ARP table, multicast announcements), then a rate-limited TCP
// probe of well-known control ports on the local /24 of each private interface.
// It never logs in to anything and never changes a device.
package discovery

import (
	"context"
	"fmt"
	"net"
	"sort"
	"strings"
	"sync"
	"time"
)

// Found is one device seen on the network.
type Found struct {
	IP        string            `json:"ip"`
	MAC       string            `json:"mac,omitempty"`
	Vendor    string            `json:"vendor,omitempty"` // from MAC prefix, certificate, PJLink, UPnP...
	Hostname  string            `json:"hostname,omitempty"`
	Name      string            `json:"name,omitempty"` // friendly name the device announces
	Model     string            `json:"model,omitempty"`
	Kind      string            `json:"kind"`            // readable device type, e.g. "Projector"
	Type      string            `json:"type,omitempty"`  // picture key from device-db.json, e.g. "projector"
	Group     string            `json:"group,omitempty"` // Displays, Audio, Security, Network…
	OpenPorts []int             `json:"openPorts,omitempty"`
	Services  []string          `json:"services,omitempty"` // mdns:_airplay._tcp, ssdp:MediaRenderer, onvif, snmp...
	Details   map[string]string `json:"details,omitempty"`
	Driver    string            `json:"driver,omitempty"` // suggested VIGIL driver id ("" = none yet)
	Sources   []string          `json:"sources"`          // how it was found
	SeenAt    time.Time         `json:"seenAt"`
}

// Ports probed on every live address. Chosen for AV, security and IT identification.
var Ports = []int{22, 23, 80, 443, 445, 554, 1515, 1710, 3389, 4352, 5000, 5555, 7142, 8000, 8080, 8443, 9100, 37777, 41794, 41796}

// Options control a scan.
type Options struct {
	Subnets     []*net.IPNet  // empty = the /24 of every private IPv4 interface
	Timeout     time.Duration // per TCP probe, default 400 ms
	Concurrency int           // default 128
	Listen      time.Duration // multicast listen time, default 3 s
}

type collector struct {
	mu sync.Mutex
	m  map[string]*Found
}

func (c *collector) get(ip string) *Found {
	c.mu.Lock()
	defer c.mu.Unlock()
	f, ok := c.m[ip]
	if !ok {
		f = &Found{IP: ip, Details: map[string]string{}, SeenAt: time.Now().UTC()}
		c.m[ip] = f
	}
	return f
}

func (c *collector) with(ip string, fn func(*Found)) {
	f := c.get(ip)
	c.mu.Lock()
	defer c.mu.Unlock()
	fn(f)
}

func addUnique(list []string, v string) []string {
	for _, x := range list {
		if x == v {
			return list
		}
	}
	return append(list, v)
}

// Scan runs every method and returns devices sorted by IP.
func Scan(ctx context.Context, o Options) ([]Found, error) {
	if o.Timeout == 0 {
		o.Timeout = 400 * time.Millisecond
	}
	if o.Concurrency == 0 {
		o.Concurrency = 128
	}
	if o.Listen == 0 {
		o.Listen = 3 * time.Second
	}
	if len(o.Subnets) == 0 {
		o.Subnets = LocalSubnets()
	}
	if len(o.Subnets) == 0 {
		return nil, fmt.Errorf("discovery: no private IPv4 network found on this edge")
	}
	self := map[string]bool{}
	for _, ip := range localIPs() {
		self[ip] = true
	}
	inScope := func(ip string) bool {
		p := net.ParseIP(ip)
		if p == nil || self[ip] {
			return false
		}
		for _, n := range o.Subnets {
			if n.Contains(p) {
				return true
			}
		}
		return false
	}
	c := &collector{m: map[string]*Found{}}

	// 1. Multicast announcements, in parallel.
	var wg sync.WaitGroup
	for _, fn := range []func(context.Context, time.Duration, sink){mdnsQuery, ssdpSearch, wsDiscovery} {
		wg.Add(1)
		go func(fn func(context.Context, time.Duration, sink)) {
			defer wg.Done()
			fn(ctx, o.Listen, func(ip string, upd func(*Found)) {
				if inScope(ip) {
					c.with(ip, upd)
				}
			})
		}(fn)
	}

	// 2. TCP probe of control ports across each subnet.
	type job struct {
		ip   string
		port int
	}
	jobs := make(chan job)
	var pw sync.WaitGroup
	for i := 0; i < o.Concurrency; i++ {
		pw.Add(1)
		go func() {
			defer pw.Done()
			d := net.Dialer{Timeout: o.Timeout}
			for j := range jobs {
				conn, err := d.DialContext(ctx, "tcp", net.JoinHostPort(j.ip, fmt.Sprint(j.port)))
				if err == nil {
					conn.Close()
					c.with(j.ip, func(f *Found) {
						f.OpenPorts = append(f.OpenPorts, j.port)
						f.Sources = addUnique(f.Sources, "tcp")
					})
				}
			}
		}()
	}
	for _, n := range o.Subnets {
		for _, ip := range hosts(n) {
			if self[ip] {
				continue
			}
			for _, p := range Ports {
				select {
				case jobs <- job{ip, p}:
				case <-ctx.Done():
				}
			}
		}
	}
	close(jobs)
	pw.Wait()
	wg.Wait()

	// 3. The ARP table is now filled by the sweep: every host that answered ARP is alive.
	for ip, mac := range arpTable() {
		if inScope(ip) {
			c.with(ip, func(f *Found) {
				f.MAC = mac
				f.Sources = addUnique(f.Sources, "arp")
			})
		}
	}

	// 4. Identify: SNMP, PJLink, HTTP/TLS banners, reverse DNS.
	var list []*Found
	c.mu.Lock()
	for _, f := range c.m {
		list = append(list, f)
	}
	c.mu.Unlock()
	snmpQuery(ctx, list, o.Timeout*3)
	sem := make(chan struct{}, 32)
	var iw sync.WaitGroup
	for _, f := range list {
		iw.Add(1)
		sem <- struct{}{}
		go func(f *Found) {
			defer iw.Done()
			defer func() { <-sem }()
			identify(ctx, f, 2*time.Second)
		}(f)
	}
	iw.Wait()

	out := make([]Found, 0, len(list))
	for _, f := range list {
		sort.Ints(f.OpenPorts)
		classify(f)
		out = append(out, *f)
	}
	sort.Slice(out, func(i, j int) bool { return ipLess(out[i].IP, out[j].IP) })
	return out, nil
}

// LocalSubnets returns the /24 around each private IPv4 address of this machine.
// Wider networks are limited to the /24 to keep scans short and polite.
func LocalSubnets() []*net.IPNet {
	var out []*net.IPNet
	seen := map[string]bool{}
	ifaces, _ := net.Interfaces()
	for _, ifc := range ifaces {
		if ifc.Flags&net.FlagUp == 0 || ifc.Flags&net.FlagLoopback != 0 {
			continue
		}
		name := strings.ToLower(ifc.Name)
		if strings.Contains(name, "vethernet") || strings.Contains(name, "virtualbox") || strings.Contains(name, "vmware") || strings.HasPrefix(name, "docker") || strings.HasPrefix(name, "br-") {
			continue
		}
		addrs, _ := ifc.Addrs()
		for _, a := range addrs {
			ipn, ok := a.(*net.IPNet)
			if !ok || ipn.IP.To4() == nil || !ipn.IP.IsPrivate() {
				continue
			}
			ones, _ := ipn.Mask.Size()
			if ones < 24 {
				ones = 24
			}
			n := &net.IPNet{IP: ipn.IP.Mask(net.CIDRMask(ones, 32)).To4(), Mask: net.CIDRMask(ones, 32)}
			if !seen[n.String()] {
				seen[n.String()] = true
				out = append(out, n)
			}
		}
	}
	return out
}

func localIPs() []string {
	var out []string
	addrs, _ := net.InterfaceAddrs()
	for _, a := range addrs {
		if ipn, ok := a.(*net.IPNet); ok && ipn.IP.To4() != nil {
			out = append(out, ipn.IP.String())
		}
	}
	return out
}

func hosts(n *net.IPNet) []string {
	var out []string
	base := n.IP.To4()
	ones, _ := n.Mask.Size()
	size := 1 << (32 - ones)
	start := uint32(base[0])<<24 | uint32(base[1])<<16 | uint32(base[2])<<8 | uint32(base[3])
	for i := 1; i < size-1; i++ {
		v := start + uint32(i)
		out = append(out, fmt.Sprintf("%d.%d.%d.%d", v>>24, v>>16&255, v>>8&255, v&255))
	}
	return out
}

func ipLess(a, b string) bool {
	pa, pb := net.ParseIP(a).To4(), net.ParseIP(b).To4()
	if pa == nil || pb == nil {
		return a < b
	}
	for i := 0; i < 4; i++ {
		if pa[i] != pb[i] {
			return pa[i] < pb[i]
		}
	}
	return false
}
