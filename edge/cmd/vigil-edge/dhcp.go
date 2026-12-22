package main

// DHCP follow-up: devices are remembered by MAC address as well as IP. When a device stops
// answering, or a scan sees its MAC at another address, the edge moves it to the new IP by
// itself and reports device.ip_changed.

import (
	"context"
	"fmt"
	"log"
	"net"
	"strings"
	"sync"
	"time"

	"github.com/pixora/vigil/edge/internal/discovery"
	"github.com/pixora/vigil/edge/internal/model"
)

var (
	sweepMu   sync.Mutex
	lastSweep time.Time
)

// normMAC returns "AA:BB:CC:DD:EE:FF", or "" for anything that is not a MAC address.
func normMAC(s string) string {
	h := strings.Map(func(r rune) rune {
		switch {
		case r >= '0' && r <= '9', r >= 'A' && r <= 'F':
			return r
		case r >= 'a' && r <= 'f':
			return r - 32
		}
		return -1
	}, s)
	if len(h) != 12 || h == "000000000000" || h == "FFFFFFFFFFFF" {
		return ""
	}
	return fmt.Sprintf("%s:%s:%s:%s:%s:%s", h[0:2], h[2:4], h[4:6], h[6:8], h[8:10], h[10:12])
}

// macOf looks up the MAC of an IP in the ARP table, contacting it first so the entry exists.
func (a *app) macOf(host string) string {
	if net.ParseIP(host) == nil {
		return ""
	}
	if c, err := net.DialTimeout("tcp", net.JoinHostPort(host, "80"), 500*time.Millisecond); err == nil {
		c.Close()
	}
	return normMAC(discovery.ARPTable()[host])
}

// followMACs moves devices whose MAC now answers at another IP. arp maps IP -> MAC.
func (a *app) followMACs(arp map[string]string) {
	where := map[string]string{} // MAC -> IP
	dup := map[string]bool{}
	for ip, mac := range arp {
		mac = normMAC(mac)
		if mac == "" {
			continue
		}
		if _, seen := where[mac]; seen {
			dup[mac] = true
		}
		where[mac] = ip
	}
	for _, dc := range a.eng.Configs() {
		mac := normMAC(dc.MAC)
		if mac == "" || dup[mac] || net.ParseIP(dc.Host) == nil {
			continue
		}
		ip, ok := where[mac]
		if !ok || ip == dc.Host {
			continue
		}
		old := dc.Host
		dc.Host = ip
		if err := a.UpdateDevice(dc); err != nil {
			log.Printf("device %s moved to %s but could not be updated: %v", dc.ID, ip, err)
			continue
		}
		log.Printf("device %s: IP changed %s -> %s (MAC %s)", dc.ID, old, ip, mac)
		a.sink.Put(model.Record{Kind: "event", Source: "driver", Device: dc.ID, Severity: model.Info, Code: "device.ip_changed",
			Message: fmt.Sprintf("IP address changed from %s to %s (followed by MAC %s)", old, ip, mac), Time: time.Now().UTC()})
	}
}

// checkMoved looks for devices that stopped answering and may have a new DHCP address.
func (a *app) checkMoved() {
	missing := 0
	for _, s := range a.eng.Snapshots() {
		if s.MAC != "" && !s.Online && time.Since(s.LastSeen) > 2*time.Minute {
			missing++
		}
	}
	if missing == 0 {
		return
	}
	a.followMACs(discovery.ARPTable())
	// Not in the ARP table: knock on every address of the local networks (at most every 10
	// minutes) so the moved device answers ARP, then look again.
	sweepMu.Lock()
	due := time.Since(lastSweep) > 10*time.Minute
	if due {
		lastSweep = time.Now()
	}
	sweepMu.Unlock()
	if !due {
		return
	}
	ctx, cancel := context.WithTimeout(a.ctx, 60*time.Second)
	defer cancel()
	arpSweep(ctx, discovery.LocalSubnets())
	a.followMACs(discovery.ARPTable())
}

func arpSweep(ctx context.Context, nets []*net.IPNet) {
	sem := make(chan struct{}, 64)
	var wg sync.WaitGroup
	d := net.Dialer{Timeout: 300 * time.Millisecond}
	for _, n := range nets {
		base := n.IP.Mask(n.Mask).To4()
		ones, bits := n.Mask.Size()
		if base == nil || bits != 32 || ones < 22 {
			continue
		}
		size := 1 << (32 - ones)
		start := uint32(base[0])<<24 | uint32(base[1])<<16 | uint32(base[2])<<8 | uint32(base[3])
		for i := 1; i < size-1; i++ {
			v := start + uint32(i)
			ip := net.IPv4(byte(v>>24), byte(v>>16), byte(v>>8), byte(v)).String()
			select {
			case <-ctx.Done():
				wg.Wait()
				return
			case sem <- struct{}{}:
			}
			wg.Add(1)
			go func() {
				defer wg.Done()
				defer func() { <-sem }()
				if c, err := d.DialContext(ctx, "tcp", net.JoinHostPort(ip, "80")); err == nil {
					c.Close()
				}
			}()
		}
	}
	wg.Wait()
}
