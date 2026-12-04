package discovery

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"fmt"
	"net"
	"regexp"
	"strings"
	"time"
)

type sink func(ip string, upd func(*Found))

// ---------- mDNS / DNS-SD (Bonjour) ----------

// Service types asked for directly. Responders answer a "legacy unicast" query (sent
// from a port other than 5353) straight back to the sender, so no multicast join is needed.
var mdnsTypes = []string{
	"_services._dns-sd._udp.local", "_airplay._tcp.local", "_raop._tcp.local", "_googlecast._tcp.local",
	"_http._tcp.local", "_https._tcp.local", "_ipp._tcp.local", "_printer._tcp.local", "_smb._tcp.local",
	"_workstation._tcp.local", "_device-info._tcp.local", "_rtsp._tcp.local", "_hap._tcp.local",
	"_sonos._tcp.local", "_spotify-connect._tcp.local", "_netaudio-arc._udp.local", "_netaudio-chan._udp.local",
	"_nmos-node._tcp.local", "_nmos-register._tcp.local", "_ndi._tcp.local", "_crestron._tcp.local",
	"_qsys._tcp.local", "_ssh._tcp.local", "_mqtt._tcp.local", "_onvif._tcp.local",
}

func mdnsQuery(ctx context.Context, wait time.Duration, add sink) {
	conn, err := net.ListenPacket("udp4", ":0")
	if err != nil {
		return
	}
	defer conn.Close()
	q := buildDNSQuery(mdnsTypes)
	dst := &net.UDPAddr{IP: net.IPv4(224, 0, 0, 251), Port: 5353}
	conn.WriteTo(q, dst)
	time.Sleep(200 * time.Millisecond)
	conn.WriteTo(q, dst) // second try: multicast is lossy
	readUntil(ctx, conn, wait, func(ip string, b []byte) {
		names := parseDNSNames(b)
		add(ip, func(f *Found) {
			f.Sources = addUnique(f.Sources, "mdns")
			for _, n := range names {
				n = strings.TrimSuffix(n, ".")
				if svc := serviceOf(n); svc != "" {
					f.Services = addUnique(f.Services, "mdns:"+svc)
					if inst := strings.TrimSuffix(n, "."+svc+".local"); inst != n && inst != "" && !strings.HasPrefix(inst, "_") && f.Name == "" {
						f.Name = cleanName(inst)
					}
				} else if strings.HasSuffix(n, ".local") && !strings.HasPrefix(n, "_") && f.Hostname == "" && !strings.Contains(strings.TrimSuffix(n, ".local"), ".") {
					f.Hostname = n
				}
			}
		})
	})
}

var svcRe = regexp.MustCompile(`(_[A-Za-z0-9-]+\._(tcp|udp))\.local$`)

func serviceOf(name string) string {
	m := svcRe.FindStringSubmatch(name)
	if m == nil {
		return ""
	}
	return m[1]
}

func cleanName(s string) string {
	s = strings.ReplaceAll(s, `\032`, " ")
	if len(s) > 80 {
		s = s[:80]
	}
	return s
}

func buildDNSQuery(names []string) []byte {
	b := make([]byte, 12)
	binary.BigEndian.PutUint16(b[4:], uint16(len(names)))
	for _, n := range names {
		for _, label := range strings.Split(n, ".") {
			b = append(b, byte(len(label)))
			b = append(b, label...)
		}
		b = append(b, 0, 0, 12, 0x80, 1) // type PTR, class IN with unicast-response bit
	}
	return b
}

// parseDNSNames returns every owner and target name in a DNS response (PTR/SRV/A owners).
func parseDNSNames(b []byte) []string {
	if len(b) < 12 {
		return nil
	}
	qd := int(binary.BigEndian.Uint16(b[4:]))
	rr := int(binary.BigEndian.Uint16(b[6:])) + int(binary.BigEndian.Uint16(b[8:])) + int(binary.BigEndian.Uint16(b[10:]))
	off := 12
	var out []string
	for i := 0; i < qd; i++ {
		_, n, ok := readName(b, off)
		if !ok {
			return out
		}
		off = n + 4
	}
	for i := 0; i < rr && off < len(b); i++ {
		name, n, ok := readName(b, off)
		if !ok || n+10 > len(b) {
			return out
		}
		typ := binary.BigEndian.Uint16(b[n:])
		rdlen := int(binary.BigEndian.Uint16(b[n+8:]))
		rdata := n + 10
		if rdata+rdlen > len(b) {
			return out
		}
		out = append(out, name)
		switch typ {
		case 12: // PTR
			if t, _, ok := readName(b, rdata); ok {
				out = append(out, t)
			}
		case 33: // SRV: priority, weight, port, target
			if t, _, ok := readName(b, rdata+6); ok {
				out = append(out, t)
			}
		}
		off = rdata + rdlen
	}
	return out
}

func readName(b []byte, off int) (string, int, bool) {
	var parts []string
	end := -1
	for jumps := 0; jumps < 20; {
		if off >= len(b) {
			return "", 0, false
		}
		l := int(b[off])
		switch {
		case l == 0:
			if end < 0 {
				end = off + 1
			}
			return strings.Join(parts, "."), end, true
		case l&0xC0 == 0xC0:
			if off+1 >= len(b) {
				return "", 0, false
			}
			if end < 0 {
				end = off + 2
			}
			off = int(binary.BigEndian.Uint16(b[off:]) & 0x3FFF)
			jumps++
		default:
			if off+1+l > len(b) {
				return "", 0, false
			}
			parts = append(parts, string(b[off+1:off+1+l]))
			off += 1 + l
		}
	}
	return "", 0, false
}

// ---------- SSDP (UPnP) ----------

func ssdpSearch(ctx context.Context, wait time.Duration, add sink) {
	conn, err := net.ListenPacket("udp4", ":0")
	if err != nil {
		return
	}
	defer conn.Close()
	msg := "M-SEARCH * HTTP/1.1\r\nHOST: 239.255.255.250:1900\r\nMAN: \"ssdp:discover\"\r\nMX: 2\r\nST: ssdp:all\r\n\r\n"
	dst := &net.UDPAddr{IP: net.IPv4(239, 255, 255, 250), Port: 1900}
	conn.WriteTo([]byte(msg), dst)
	time.Sleep(200 * time.Millisecond)
	conn.WriteTo([]byte(msg), dst)
	readUntil(ctx, conn, wait, func(ip string, b []byte) {
		h := map[string]string{}
		for _, line := range strings.Split(string(b), "\r\n") {
			if k, v, ok := strings.Cut(line, ":"); ok {
				h[strings.ToUpper(strings.TrimSpace(k))] = strings.TrimSpace(v)
			}
		}
		add(ip, func(f *Found) {
			f.Sources = addUnique(f.Sources, "ssdp")
			if st := h["ST"]; st != "" && !strings.HasPrefix(st, "uuid:") {
				short := st
				if i := strings.Index(st, ":device:"); i >= 0 {
					short = st[i+8:]
				} else if i := strings.Index(st, ":service:"); i >= 0 {
					short = st[i+9:]
				}
				f.Services = addUnique(f.Services, "ssdp:"+short)
			}
			if s := h["SERVER"]; s != "" {
				f.Details["ssdpServer"] = s
			}
			if l := h["LOCATION"]; l != "" && f.Details["upnpLocation"] == "" {
				f.Details["upnpLocation"] = l
			}
		})
	})
}

// ---------- ONVIF WS-Discovery ----------

func wsDiscovery(ctx context.Context, wait time.Duration, add sink) {
	conn, err := net.ListenPacket("udp4", ":0")
	if err != nil {
		return
	}
	defer conn.Close()
	id := make([]byte, 16)
	rand.Read(id)
	uuid := fmt.Sprintf("%x-%x-%x-%x-%x", id[0:4], id[4:6], id[6:8], id[8:10], id[10:])
	probe := `<?xml version="1.0" encoding="UTF-8"?><e:Envelope xmlns:e="http://www.w3.org/2003/05/soap-envelope" xmlns:w="http://schemas.xmlsoap.org/ws/2004/08/addressing" xmlns:d="http://schemas.xmlsoap.org/ws/2005/04/discovery" xmlns:dn="http://www.onvif.org/ver10/network/wsdl"><e:Header><w:MessageID>uuid:` + uuid + `</w:MessageID><w:To e:mustUnderstand="true">urn:schemas-xmlsoap-org:ws:2005:04:discovery</w:To><w:Action e:mustUnderstand="true">http://schemas.xmlsoap.org/ws/2005/04/discovery/Probe</w:Action></e:Header><e:Body><d:Probe><d:Types>dn:NetworkVideoTransmitter</d:Types></d:Probe></e:Body></e:Envelope>`
	dst := &net.UDPAddr{IP: net.IPv4(239, 255, 255, 250), Port: 3702}
	conn.WriteTo([]byte(probe), dst)
	readUntil(ctx, conn, wait, func(ip string, b []byte) {
		s := string(b)
		scopes := between(s, "Scopes>", "</")
		xaddrs := between(s, "XAddrs>", "</")
		add(ip, func(f *Found) {
			f.Sources = addUnique(f.Sources, "onvif")
			f.Services = addUnique(f.Services, "onvif")
			if xaddrs != "" {
				f.Details["onvifXAddrs"] = xaddrs
			}
			for _, sc := range strings.Fields(scopes) {
				switch {
				case strings.Contains(sc, "/name/") && f.Name == "":
					f.Name = unescape(sc[strings.Index(sc, "/name/")+6:])
				case strings.Contains(sc, "/hardware/") && f.Model == "":
					f.Model = unescape(sc[strings.Index(sc, "/hardware/")+10:])
				case strings.Contains(sc, "/type/"):
					f.Details["onvifType"] = sc[strings.Index(sc, "/type/")+6:]
				}
			}
		})
	})
}

func between(s, a, b string) string {
	i := strings.Index(s, a)
	if i < 0 {
		return ""
	}
	s = s[i+len(a):]
	if j := strings.Index(s, b); j >= 0 {
		return s[:j]
	}
	return ""
}

func unescape(s string) string {
	return strings.ReplaceAll(strings.ReplaceAll(s, "%20", " "), "_", " ")
}

func readUntil(ctx context.Context, conn net.PacketConn, wait time.Duration, fn func(ip string, b []byte)) {
	deadline := time.Now().Add(wait)
	buf := make([]byte, 9000)
	for time.Now().Before(deadline) && ctx.Err() == nil {
		conn.SetReadDeadline(deadline)
		n, from, err := conn.ReadFrom(buf)
		if err != nil {
			return
		}
		if ua, ok := from.(*net.UDPAddr); ok {
			fn(ua.IP.String(), append([]byte(nil), buf[:n]...))
		}
	}
}
