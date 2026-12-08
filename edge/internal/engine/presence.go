package engine

import (
	"context"
	"fmt"
	"os/exec"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/pixora/vigil/edge/internal/discovery"
)

var pingTime = regexp.MustCompile(`(?i)time[=<]\s*([0-9.]+)\s*ms`)

// pingOnce runs the system ping (no administrator rights needed) and reports success and latency.
func pingOnce(ctx context.Context, host string) (bool, int64) {
	var cmd *exec.Cmd
	if runtime.GOOS == "windows" {
		cmd = exec.CommandContext(ctx, "ping", "-n", "1", "-w", "1000", host)
	} else {
		cmd = exec.CommandContext(ctx, "ping", "-c", "1", "-W", "1", host)
	}
	out, _ := cmd.Output()
	text := string(out)
	// Windows prints "Reply from <gateway>: Destination host unreachable" with exit code 0,
	// so success is judged by a TTL in a reply from the host itself.
	if !strings.Contains(strings.ToLower(text), "ttl=") {
		return false, 0
	}
	var ms int64
	if m := pingTime.FindStringSubmatch(text); m != nil {
		f, _ := strconv.ParseFloat(m[1], 64)
		ms = int64(f)
	}
	return true, ms
}

// runPresence watches a device that offers no control port: ping first, then the ARP
// cache (devices that block ping still answer ARP on the local network).
func (d *Device) runPresence(ctx context.Context) {
	iv, err := time.ParseDuration(d.drv.Transport.Interval)
	if err != nil || iv < 10*time.Second {
		iv = 30 * time.Second
	}
	for {
		d.presenceOnce(ctx)
		select {
		case <-ctx.Done():
			return
		case <-time.After(iv):
		}
	}
}

func (d *Device) presenceOnce(ctx context.Context) {
	if ok, ms := pingOnce(ctx, d.cfg.Host); ok {
		d.update(map[string]any{"reachableBy": "ping", "latencyMs": ms})
	} else if mac := discovery.ARPTable()[d.cfg.Host]; mac != "" {
		d.update(map[string]any{"reachableBy": "arp", "mac": mac})
	} else {
		d.setOffline(fmt.Errorf("no reply to ping or ARP"))
	}
}
