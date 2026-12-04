package discovery

import (
	"bufio"
	"context"
	"crypto/tls"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// ---------- ARP table ----------

var macRe = regexp.MustCompile(`(?i)([0-9a-f]{2}[:-]){5}[0-9a-f]{2}`)
var ipRe = regexp.MustCompile(`\b(\d{1,3}\.){3}\d{1,3}\b`)

// ARPTable returns IP -> MAC from this machine's ARP cache.
func ARPTable() map[string]string { return arpTable() }

func arpTable() map[string]string {
	out := map[string]string{}
	var text string
	if runtime.GOOS == "linux" {
		b, _ := os.ReadFile("/proc/net/arp")
		text = string(b)
	} else {
		b, _ := exec.Command("arp", "-a").Output()
		text = string(b)
	}
	for _, line := range strings.Split(text, "\n") {
		ip, mac := ipRe.FindString(line), macRe.FindString(line)
		if ip == "" || mac == "" {
			continue
		}
		mac = strings.ToUpper(strings.ReplaceAll(mac, "-", ":"))
		if mac == "00:00:00:00:00:00" || mac == "FF:FF:FF:FF:FF:FF" || strings.HasPrefix(mac, "01:00:5E") {
			continue
		}
		out[ip] = mac
	}
	return out
}

// ---------- SNMP v2c (community "public", read-only GET of sysDescr, sysObjectID, sysName) ----------

var snmpOIDs = map[string]string{
	"1.3.6.1.2.1.1.1.0": "sysDescr",
	"1.3.6.1.2.1.1.2.0": "sysObjectID",
	"1.3.6.1.2.1.1.5.0": "sysName",
}

func tlv(tag byte, content []byte) []byte {
	l := len(content)
	if l < 128 {
		return append([]byte{tag, byte(l)}, content...)
	}
	return append([]byte{tag, 0x82, byte(l >> 8), byte(l)}, content...)
}

func snmpGetPacket() []byte {
	oid := func(last byte) []byte { return tlv(0x06, []byte{0x2B, 6, 1, 2, 1, 1, last, 0}) }
	var vbs []byte
	for _, last := range []byte{1, 2, 5} {
		vbs = append(vbs, tlv(0x30, append(oid(last), 0x05, 0x00))...)
	}
	pdu := tlv(0xA0, append([]byte{0x02, 0x04, 0x56, 0x49, 0x47, 0x4C, 0x02, 0x01, 0x00, 0x02, 0x01, 0x00}, tlv(0x30, vbs)...))
	return tlv(0x30, append(append([]byte{0x02, 0x01, 0x01}, tlv(0x04, []byte("public"))...), pdu...))
}

func snmpQuery(ctx context.Context, list []*Found, wait time.Duration) {
	conn, err := net.ListenPacket("udp4", ":0")
	if err != nil {
		return
	}
	defer conn.Close()
	byIP := map[string]*Found{}
	pkt := snmpGetPacket()
	for _, f := range list {
		byIP[f.IP] = f
		conn.WriteTo(pkt, &net.UDPAddr{IP: net.ParseIP(f.IP), Port: 161})
	}
	readUntil(ctx, conn, wait+time.Second, func(ip string, b []byte) {
		f := byIP[ip]
		if f == nil {
			return
		}
		vals := parseSNMPVarbinds(b)
		if len(vals) == 0 {
			return
		}
		f.Sources = addUnique(f.Sources, "snmp")
		f.Services = addUnique(f.Services, "snmp")
		for k, v := range vals {
			if name, ok := snmpOIDs[k]; ok && v != "" {
				f.Details[name] = v
			}
		}
		if f.Details["sysName"] != "" && f.Hostname == "" {
			f.Hostname = f.Details["sysName"]
		}
	})
}

// parseSNMPVarbinds walks a BER message and returns OID -> value for every varbind.
func parseSNMPVarbinds(b []byte) map[string]string {
	out := map[string]string{}
	var walk func(b []byte, depth int)
	walk = func(b []byte, depth int) {
		for len(b) >= 2 && depth < 8 {
			tag := b[0]
			l, hdr := int(b[1]), 2
			if l&0x80 != 0 {
				n := l & 0x7F
				if n == 0 || n > 2 || len(b) < 2+n {
					return
				}
				l = 0
				for i := 0; i < n; i++ {
					l = l<<8 | int(b[2+i])
				}
				hdr = 2 + n
			}
			if hdr+l > len(b) {
				return
			}
			content := b[hdr : hdr+l]
			if tag == 0x30 && len(content) > 2 && content[0] == 0x06 {
				ol := int(content[1])
				if 2+ol <= len(content) {
					oid := decodeOID(content[2 : 2+ol])
					rest := content[2+ol:]
					if len(rest) >= 2 && int(rest[1]) <= len(rest)-2 {
						val := rest[2 : 2+int(rest[1])]
						switch rest[0] {
						case 0x04:
							out[oid] = strings.TrimSpace(strings.Map(printable, string(val)))
						case 0x06:
							out[oid] = decodeOID(val)
						}
					}
				}
			} else if tag == 0x30 || tag >= 0xA0 {
				walk(content, depth+1)
			}
			b = b[hdr+l:]
		}
	}
	walk(b, 0)
	return out
}

func printable(r rune) rune {
	if r < 32 || r == 127 {
		return ' '
	}
	return r
}

func decodeOID(b []byte) string {
	if len(b) == 0 {
		return ""
	}
	parts := []string{itoa(int(b[0]) / 40), itoa(int(b[0]) % 40)}
	v := 0
	for _, x := range b[1:] {
		v = v<<7 | int(x&0x7F)
		if x&0x80 == 0 {
			parts = append(parts, itoa(v))
			v = 0
		}
	}
	return strings.Join(parts, ".")
}

func itoa(n int) string { return strconv.Itoa(n) }

// ---------- per-device identification ----------

var titleRe = regexp.MustCompile(`(?is)<title[^>]*>\s*(.*?)\s*</title>`)
var xmlTag = func(tag string) *regexp.Regexp {
	return regexp.MustCompile(`(?is)<` + tag + `>\s*(.*?)\s*</` + tag + `>`)
}
var upnpFields = map[string]*regexp.Regexp{
	"friendlyName": xmlTag("friendlyName"), "manufacturer": xmlTag("manufacturer"),
	"modelName": xmlTag("modelName"), "modelNumber": xmlTag("modelNumber"),
}

func has(ports []int, p int) bool {
	for _, x := range ports {
		if x == p {
			return true
		}
	}
	return false
}

func identify(ctx context.Context, f *Found, timeout time.Duration) {
	rctx, cancel := context.WithTimeout(ctx, timeout)
	if names, err := net.DefaultResolver.LookupAddr(rctx, f.IP); err == nil && len(names) > 0 && f.Hostname == "" {
		f.Hostname = strings.TrimSuffix(names[0], ".")
	}
	cancel()

	client := &http.Client{Timeout: timeout, Transport: &http.Transport{
		TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, // identification only; nothing is sent
		Proxy:           nil,
	}}
	for _, p := range []int{80, 8080} {
		if !has(f.OpenPorts, p) {
			continue
		}
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+net.JoinHostPort(f.IP, itoa(p))+"/", nil)
		req.Header.Set("User-Agent", "VIGIL-discovery/0.1")
		if resp, err := client.Do(req); err == nil {
			body, _ := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
			resp.Body.Close()
			if s := resp.Header.Get("Server"); s != "" {
				f.Details["httpServer"] = s
			}
			if a := resp.Header.Get("WWW-Authenticate"); a != "" {
				f.Details["httpAuth"] = a
			}
			if m := titleRe.FindSubmatch(body); m != nil {
				f.Details["httpTitle"] = strings.TrimSpace(string(m[1]))
			}
			break
		}
	}
	if has(f.OpenPorts, 443) {
		d := &net.Dialer{Timeout: timeout}
		if c, err := tls.DialWithDialer(d, "tcp", net.JoinHostPort(f.IP, "443"), &tls.Config{InsecureSkipVerify: true}); err == nil {
			if certs := c.ConnectionState().PeerCertificates; len(certs) > 0 {
				f.Details["tlsSubject"] = certs[0].Subject.CommonName
				if len(certs[0].Subject.Organization) > 0 {
					f.Details["tlsOrg"] = certs[0].Subject.Organization[0]
				}
			}
			c.Close()
		}
	}
	if loc := f.Details["upnpLocation"]; loc != "" {
		if resp, err := client.Get(loc); err == nil {
			body, _ := io.ReadAll(io.LimitReader(resp.Body, 128*1024))
			resp.Body.Close()
			for k, re := range upnpFields {
				if m := re.FindSubmatch(body); m != nil {
					f.Details["upnp"+strings.ToUpper(k[:1])+k[1:]] = strings.TrimSpace(string(m[1]))
				}
			}
		}
	}
	if has(f.OpenPorts, 4352) {
		pjlinkInfo(f, timeout)
	}
}

// pjlinkInfo reads manufacturer, model and name from a PJLink device without a password.
func pjlinkInfo(f *Found, timeout time.Duration) {
	c, err := net.DialTimeout("tcp", net.JoinHostPort(f.IP, "4352"), timeout)
	if err != nil {
		return
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(3 * timeout))
	r := bufio.NewReader(c)
	g, err := r.ReadString('\r')
	if err != nil {
		return
	}
	g = strings.TrimSpace(g)
	f.Services = addUnique(f.Services, "pjlink")
	if strings.HasPrefix(g, "PJLINK 1") {
		f.Details["pjlinkAuth"] = "password required"
		return
	}
	ask := func(cmd, key string) {
		c.Write([]byte(cmd + "\r"))
		if line, err := r.ReadString('\r'); err == nil {
			if _, v, ok := strings.Cut(strings.TrimSpace(line), "="); ok && !strings.HasPrefix(v, "ERR") {
				f.Details[key] = v
			}
		}
	}
	ask("%1INF1 ?", "pjlinkManufacturer")
	ask("%1INF2 ?", "pjlinkModel")
	ask("%1NAME ?", "pjlinkName")
}
