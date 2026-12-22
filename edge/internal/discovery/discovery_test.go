package discovery

import (
	"bufio"
	"context"
	"net"
	"strings"
	"testing"
	"time"
)

func listen(t *testing.T, addr string, serve func(net.Conn)) {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		t.Skipf("cannot listen on %s: %v", addr, err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go serve(c)
		}
	}()
}

func TestScanFindsAndClassifies(t *testing.T) {
	// A PJLink projector without password on 127.0.0.2, a Crestron processor on 127.0.0.3.
	listen(t, "127.0.0.2:4352", func(c net.Conn) {
		defer c.Close()
		c.Write([]byte("PJLINK 0\r"))
		r := bufio.NewReader(c)
		for {
			l, err := r.ReadString('\r')
			if err != nil {
				return
			}
			switch strings.TrimSpace(l) {
			case "%1INF1 ?":
				c.Write([]byte("%1INF1=EPSON\r"))
			case "%1INF2 ?":
				c.Write([]byte("%1INF2=EB-PU2010\r"))
			case "%1NAME ?":
				c.Write([]byte("%1NAME=Hall projector\r"))
			}
		}
	})
	listen(t, "127.0.0.3:41794", func(c net.Conn) { c.Close() })

	_, n, _ := net.ParseCIDR("127.0.0.0/29")
	got, err := Scan(context.Background(), Options{Subnets: []*net.IPNet{n}, Timeout: 200 * time.Millisecond, Listen: 300 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	by := map[string]Found{}
	for _, f := range got {
		by[f.IP] = f
	}
	p := by["127.0.0.2"]
	if p.Kind != "Projector" || p.Type != "projector" || p.Driver != "generic.pjlink.class1" || p.Vendor != "Epson" || p.Model != "EB-PU2010" || p.Name != "Hall projector" {
		t.Fatalf("projector = %+v", p)
	}
	c := by["127.0.0.3"]
	if c.Type != "controller" || c.Driver != "crestron.4series.network" || c.Vendor != "Crestron" {
		t.Fatalf("crestron = %+v", c)
	}
}

func TestSNMPRoundTrip(t *testing.T) {
	// A response varbind list as an agent would send it: sysDescr and sysName.
	vb := func(last byte, val string) []byte {
		return tlv(0x30, append(tlv(0x06, []byte{0x2B, 6, 1, 2, 1, 1, last, 0}), tlv(0x04, []byte(val))...))
	}
	pdu := tlv(0xA2, append([]byte{0x02, 0x01, 0x01, 0x02, 0x01, 0x00, 0x02, 0x01, 0x00}, tlv(0x30, append(vb(1, "Cisco IOS Software, C2960 switch"), vb(5, "core-sw-01")...))...))
	msg := tlv(0x30, append(append([]byte{0x02, 0x01, 0x01}, tlv(0x04, []byte("public"))...), pdu...))
	v := parseSNMPVarbinds(msg)
	if v["1.3.6.1.2.1.1.1.0"] != "Cisco IOS Software, C2960 switch" || v["1.3.6.1.2.1.1.5.0"] != "core-sw-01" {
		t.Fatalf("parsed %v", v)
	}
	if len(parseSNMPVarbinds(snmpGetPacket())) != 0 {
		// the request carries NULL values, which are ignored
		t.Fatal("request should have no string values")
	}
	f := &Found{IP: "10.0.0.2", Services: []string{"snmp"}, Details: map[string]string{"sysDescr": v["1.3.6.1.2.1.1.1.0"]}}
	classify(f)
	if f.Type != "switch" || f.Vendor != "Cisco" {
		t.Fatalf("switch classified as %+v", f)
	}
}

func TestDNSNames(t *testing.T) {
	q := buildDNSQuery([]string{"_airplay._tcp.local"})
	// Answer: _airplay._tcp.local PTR "Lobby TV._airplay._tcp.local" (with a compression pointer).
	ans := []byte{0xC0, 12, 0, 12, 0, 1, 0, 0, 0, 120}
	rdata := append([]byte{8}, []byte("Lobby TV")...)
	rdata = append(rdata, 0xC0, 12)
	ans = append(ans, 0, byte(len(rdata)))
	ans = append(ans, rdata...)
	resp := append([]byte{}, q...)
	resp[2], resp[7] = 0x84, 1 // response, one answer
	resp = append(resp, ans...)
	names := parseDNSNames(resp)
	joined := strings.Join(names, "|")
	if !strings.Contains(joined, "Lobby TV._airplay._tcp.local") {
		t.Fatalf("names = %v", names)
	}
	if serviceOf("Lobby TV._airplay._tcp.local") != "_airplay._tcp" {
		t.Fatal("service type not recognised")
	}
}

func TestCrestronVideoBarWithNoOpenPorts(t *testing.T) {
	// 192.168.1.107 in the IPS lab: answers ARP only, Crestron MAC prefix.
	f := &Found{IP: "192.168.1.107", MAC: "C4:42:68:2D:B6:4C", Sources: []string{"arp"}, Details: map[string]string{}}
	classify(f)
	if f.Vendor != "Crestron" || f.Type != "videobar" || f.Driver != "generic.presence" {
		t.Fatalf("got %+v", f)
	}
}

func TestDeviceDatabase(t *testing.T) {
	if v := MACVendor("00:10:7f:aa:bb:cc"); v != "Crestron Electronics" {
		t.Fatalf("OUI lookup: %q", v)
	}
	cases := []struct {
		f           Found
		vendor, typ string
	}{
		{Found{MAC: "BC:AD:28:01:02:03", OpenPorts: []int{80, 554}}, "Hikvision", "camera"},
		{Found{MAC: "BC:AD:28:01:02:03", Hostname: "NVR-Lobby", OpenPorts: []int{80, 554}}, "Hikvision", "nvr"},
		{Found{MAC: "00:0E:DD:01:02:03", OpenPorts: []int{80}}, "Shure", "microphone"},
		{Found{MAC: "00:60:74:01:02:03", OpenPorts: []int{1710}}, "Q-SYS", "dsp"},
		{Found{MAC: "00:05:A6:01:02:03", OpenPorts: []int{23, 80}}, "Extron", "matrix"},
		{Found{IP: "x", OpenPorts: []int{9100}}, "", "printer"},
		{Found{IP: "x", OpenPorts: []int{5555}}, "", "android"},
		{Found{MAC: "50:41:1C:0F:BE:FE", OpenPorts: []int{5555}}, "", "android"}, // AMPAK Wi-Fi module: not a brand
		{Found{MAC: "C8:15:4E:00:F0:F0", OpenPorts: []int{80}, Details: map[string]string{"httpServer": "Microsoft-IIS/10.0"}}, "", "computer"},
		{Found{MAC: "F4:B5:49:FD:C2:89", OpenPorts: []int{80}}, "Yeastar", "pbx"},
		{Found{Services: []string{"snmp"}, Details: map[string]string{"sysObjectID": "1.3.6.1.4.1.9.1.2134"}}, "Cisco", "switch"},
		{Found{MAC: "C4:42:68:01:02:03", Hostname: "TSW-1070-ABCD", OpenPorts: []int{80, 443}}, "Crestron", "touchpanel"},
		{Found{IP: "x"}, "", "unknown"},
	}
	for _, c := range cases {
		f := c.f
		classify(&f)
		if f.Vendor != c.vendor || f.Type != c.typ || f.Kind != TypeLabel(c.typ) {
			t.Errorf("%+v: got vendor %q type %q kind %q", c.f, f.Vendor, f.Type, f.Kind)
		}
	}
}
