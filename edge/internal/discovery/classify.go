package discovery

import "strings"

// ouiVendors maps the first three bytes of a MAC address to its registered owner.
// Only entries checked against the IEEE registry for common AV, security and IT brands.
var ouiVendors = map[string]string{
	"00:10:7F": "Crestron", "C4:42:68": "Crestron", "00:05:A6": "Extron", "00:60:74": "QSC (Q-SYS)", "00:90:5E": "Biamp",
	"00:0E:DD": "Shure", "00:40:8C": "Axis", "AC:CC:8E": "Axis", "B8:A4:4F": "Axis",
	"BC:AD:28": "Hikvision", "C0:56:E3": "Hikvision", "44:19:B6": "Hikvision",
	"3C:EF:8C": "Dahua", "90:02:A9": "Dahua", "E0:50:8B": "Dahua",
	"00:0E:58": "Sonos", "B8:E9:37": "Sonos", "B8:27:EB": "Raspberry Pi", "DC:A6:32": "Raspberry Pi",
	"24:A4:3C": "Ubiquiti", "FC:EC:DA": "Ubiquiti", "78:8A:20": "Ubiquiti",
}

// classify sets Vendor, Kind and a suggested driver from everything that was learned.
func classify(f *Found) {
	d := f.Details
	if f.MAC != "" && len(f.MAC) >= 8 {
		if v, ok := ouiVendors[f.MAC[:8]]; ok && f.Vendor == "" {
			f.Vendor = v
		}
	}
	text := strings.ToLower(strings.Join([]string{d["tlsOrg"], d["tlsSubject"], d["httpServer"], d["httpTitle"], d["httpAuth"],
		d["ssdpServer"], d["upnpManufacturer"], d["upnpModelName"], d["sysDescr"], d["pjlinkManufacturer"], f.Hostname, f.Name}, " "))
	setVendor := func(v string) {
		if f.Vendor == "" {
			f.Vendor = v
		}
	}
	for _, kv := range [][2]string{{"crestron", "Crestron"}, {"extron", "Extron"}, {"q-sys", "QSC (Q-SYS)"}, {"biamp", "Biamp"},
		{"shure", "Shure"}, {"samsung", "Samsung"}, {"lg electronics", "LG"}, {"viewsonic", "ViewSonic"}, {"epson", "Epson"},
		{"panasonic", "Panasonic"}, {"barco", "Barco"}, {"christie", "Christie"}, {"sony", "Sony"}, {"hikvision", "Hikvision"},
		{"dahua", "Dahua"}, {"axis", "Axis"}, {"hanwha", "Hanwha Vision"}, {"cisco", "Cisco"}, {"aruba", "HPE Aruba"},
		{"netgear", "Netgear"}, {"tp-link", "TP-Link"}, {"mikrotik", "MikroTik"}, {"ubiquiti", "Ubiquiti"}, {"huawei", "Huawei"},
		{"yealink", "Yealink"}, {"poly", "Poly"}, {"logitech", "Logitech"}, {"kramer", "Kramer"}, {"lightware", "Lightware"},
		{"apple", "Apple"}, {"sonos", "Sonos"}, {"google", "Google"}, {"hp ", "HP"}, {"brother", "Brother"}, {"canon", "Canon"},
		{"microsoft", "Microsoft"}, {"novastar", "Novastar"}, {"mersive", "Mersive"}, {"barco clickshare", "Barco"}} {
		if strings.Contains(text, kv[0]) {
			setVendor(kv[1])
			break
		}
	}
	if v := d["pjlinkManufacturer"]; v != "" {
		f.Vendor = v
	}
	if m := d["pjlinkModel"]; m != "" {
		f.Model = m
	}
	if n := d["pjlinkName"]; n != "" && f.Name == "" {
		f.Name = n
	}
	if n := d["upnpFriendlyName"]; n != "" && f.Name == "" {
		f.Name = n
	}
	if m := d["upnpModelName"]; m != "" && f.Model == "" {
		f.Model = m
	}

	svc := strings.Join(f.Services, " ")
	p := func(n int) bool { return has(f.OpenPorts, n) }
	switch {
	case p(41794) || p(41796):
		f.Kind = "ControlProcessor"
		f.Driver = "crestron.4series.network"
		if f.Vendor == "" {
			f.Vendor = "Crestron"
		}
	case f.Vendor == "Crestron":
		// Crestron hardware with no control port open: video bars, UC devices, panels
		// managed through XiO Cloud or room software. Monitor presence until a driver exists.
		f.Kind = "Crestron device (no control port open)"
	case strings.Contains(svc, "pjlink"):
		f.Kind = "Projector"
		if strings.Contains(strings.ToLower(f.Model+f.Name), "display") || strings.Contains(strings.ToLower(f.Model), "lcd") {
			f.Kind = "Display"
		}
		f.Driver = "generic.pjlink.class1"
	case p(1515):
		f.Kind = "Display"
		f.Driver = "samsung.mdc.display"
		if f.Vendor == "" {
			f.Vendor = "Samsung (MDC port open)"
		}
	case p(1710):
		f.Kind = "DSP"
		if f.Vendor == "" {
			f.Vendor = "QSC (Q-SYS)"
		}
	case strings.Contains(svc, "onvif") || p(554) || p(37777) || strings.Contains(text, "ipc") || strings.Contains(text, "network camera"):
		f.Kind = "CCTVCamera"
		if strings.Contains(strings.ToLower(d["onvifType"]+text), "nvr") || strings.Contains(text, "recorder") {
			f.Kind = "NVR"
		}
	case strings.Contains(svc, "netaudio") || strings.Contains(svc, "nmos") || strings.Contains(svc, "_ndi."):
		f.Kind = "AVoIPEncoder"
	case p(7142) || p(5000) && f.Vendor == "ViewSonic":
		f.Kind = "Display"
	case strings.Contains(svc, "_airplay.") || strings.Contains(svc, "_googlecast.") || strings.Contains(svc, "MediaRenderer") || strings.Contains(svc, "_sonos."):
		f.Kind = "MediaPlayer"
	case strings.Contains(svc, "_ipp.") || strings.Contains(svc, "_printer.") || p(9100):
		f.Kind = "Printer"
	case strings.Contains(svc, "snmp") && (strings.Contains(text, "switch") || strings.Contains(text, "router") || strings.Contains(text, "ios") || strings.Contains(text, "routeros")):
		f.Kind = "NetworkSwitch"
	case strings.Contains(svc, "InternetGatewayDevice") || strings.Contains(text, "router") || strings.Contains(text, "gateway"):
		f.Kind = "Router"
	case p(3389) || p(445) || strings.Contains(svc, "_smb.") || strings.Contains(svc, "_workstation."):
		f.Kind = "Computer"
	case len(f.OpenPorts) == 0 && len(f.Services) == 0:
		f.Kind = "Unknown (answers ARP only)"
	default:
		f.Kind = "Other"
	}

	// Anything without a specific driver can still be watched for presence (ping, then ARP).
	if f.Driver == "" && f.Kind != "Computer" {
		f.Driver = "generic.presence"
	}
}
