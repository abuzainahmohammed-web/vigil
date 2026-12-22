package discovery

import (
	"bufio"
	"bytes"
	"compress/gzip"
	_ "embed"
	"encoding/json"
	"regexp"
	"strings"
	"sync"
)

// Manufacturer names for every MAC address block registered with the IEEE (MA-L, MA-M, MA-S),
// built from the IEEE public registry via the oui-data project (see OUI-NOTICE.txt).
//
//go:embed oui.txt.gz
var ouiGz []byte

// The initial device database (contracts/device-db.json): brands, their usual device type,
// and rules that refine the type from ports, services and names.
//
//go:embed device-db.json
var deviceDBJSON []byte

type brandEntry struct {
	Brand string `json:"brand"`
	Match string `json:"match"`
	Type  string `json:"type"`
	Group string `json:"group"`
	re    *regexp.Regexp
}

type typeRule struct {
	Type     string `json:"type"`
	Ports    []int  `json:"ports"`
	Services string `json:"services"`
	Text     string `json:"text"`
	NotText  string `json:"notText"`
	Brand    string `json:"brand"`
	NotBrand string `json:"notBrand"`
	NoPorts  bool   `json:"noPorts"`
	Mac      string `json:"mac"`

	svc, text, notText, mac *regexp.Regexp
}

type deviceDB struct {
	Types  map[string]string `json:"types"`
	Brands []*brandEntry     `json:"brands"`
	Rules  []*typeRule       `json:"rules"`
	// MAC blocks of chip and module makers, which say nothing about the device's brand.
	ModuleMakers string `json:"moduleMakers"`
	// Web server names that are software, not the device's maker.
	Software string `json:"software"`
	// SNMP private enterprise numbers -> brand.
	Enterprises      map[string]string `json:"enterprises"`
	oui              map[string]string
	module, software *regexp.Regexp
}

var (
	dbOnce sync.Once
	db     *deviceDB
)

func loadDB() *deviceDB {
	dbOnce.Do(func() {
		d := &deviceDB{oui: map[string]string{}}
		if err := json.Unmarshal(deviceDBJSON, d); err != nil {
			panic("device-db.json: " + err.Error())
		}
		ci := func(s string) *regexp.Regexp {
			if s == "" {
				return nil
			}
			return regexp.MustCompile("(?i)" + s)
		}
		for _, b := range d.Brands {
			b.re = ci(b.Match)
		}
		for _, r := range d.Rules {
			r.svc, r.text, r.notText, r.mac = ci(r.Services), ci(r.Text), ci(r.NotText), ci(r.Mac)
		}
		d.module, d.software = ci(d.ModuleMakers), ci(d.Software)
		if zr, err := gzip.NewReader(bytes.NewReader(ouiGz)); err == nil {
			sc := bufio.NewScanner(zr)
			for sc.Scan() {
				if k, v, ok := strings.Cut(sc.Text(), "\t"); ok {
					d.oui[k] = v
				}
			}
		}
		db = d
	})
	return db
}

// MACVendor returns the registered owner of a MAC address ("" if unknown or randomised).
func MACVendor(mac string) string {
	h := strings.ToUpper(strings.NewReplacer(":", "", "-", "", ".", "").Replace(mac))
	if len(h) < 6 {
		return ""
	}
	d := loadDB()
	for _, n := range []int{9, 7, 6} {
		if len(h) >= n {
			if v, ok := d.oui[h[:n]]; ok {
				return v
			}
		}
	}
	return ""
}

func brandFor(texts ...string) *brandEntry {
	d := loadDB()
	for _, t := range texts {
		if strings.TrimSpace(t) == "" {
			continue
		}
		for _, b := range d.Brands {
			if b.re.MatchString(t) {
				return b
			}
		}
	}
	return nil
}

// TypeLabel is the readable name of a device type.
func TypeLabel(t string) string {
	if l, ok := loadDB().Types[t]; ok {
		return l
	}
	return "Unidentified"
}

// classify sets Vendor, Type, Kind, Group and a suggested driver from everything that was learned.
func classify(f *Found) {
	d := f.Details
	if d == nil {
		d = map[string]string{}
		f.Details = d
	}
	registered := ""
	if f.MAC != "" {
		registered = MACVendor(f.MAC)
		if registered != "" {
			d["macVendor"] = registered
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
	dbx := loadDB()
	isModule := registered != "" && dbx.module != nil && dbx.module.MatchString(registered)
	webServer := d["httpServer"]
	if dbx.software != nil && dbx.software.MatchString(webServer) {
		webServer = ""
	}
	snmpBrand := ""
	if oid := strings.TrimPrefix(d["sysObjectID"], "."); strings.HasPrefix(oid, "1.3.6.1.4.1.") {
		n, _, _ := strings.Cut(strings.TrimPrefix(oid, "1.3.6.1.4.1."), ".")
		snmpBrand = dbx.Enterprises[n]
	}
	text := strings.Join([]string{d["tlsOrg"], d["tlsSubject"], d["httpServer"], d["httpTitle"], d["httpAuth"], d["ssdpServer"],
		d["upnpManufacturer"], d["upnpModelName"], d["sysDescr"], d["onvifType"], f.Hostname, f.Name, f.Model}, " ")

	// Brand: what the device says about itself first, then its MAC registration, then any name.
	b := brandFor(f.Vendor, d["upnpManufacturer"], snmpBrand, d["sysDescr"], d["tlsOrg"], d["httpTitle"], webServer, f.Model, f.Name, f.Hostname, registered)
	switch {
	case b != nil:
		f.Vendor, f.Group = b.Brand, b.Group
	case f.Vendor == "" && snmpBrand != "":
		f.Vendor = snmpBrand
	case f.Vendor == "" && registered != "" && !isModule:
		f.Vendor = registered
	}
	if isModule && (b == nil || !b.re.MatchString(registered)) {
		d["networkChip"] = registered
	}

	// Ports that only one manufacturer uses.
	if b == nil {
		for port, name := range map[int]string{41794: "Crestron", 41796: "Crestron", 1710: "Q-SYS", 1515: "Samsung"} {
			if has(f.OpenPorts, port) {
				for _, e := range loadDB().Brands {
					if e.Brand == name {
						b = e
						f.Vendor, f.Group = e.Brand, e.Group
					}
				}
				break
			}
		}
	}

	svc := strings.ToLower(strings.Join(f.Services, " "))
	brand := ""
	if b != nil {
		brand = b.Brand
	}
	f.Type = ""
	for _, r := range loadDB().Rules {
		if r.Brand != "" && r.Brand != brand {
			continue
		}
		if r.NotBrand != "" && r.NotBrand == brand {
			continue
		}
		if r.NoPorts && (len(f.OpenPorts) > 0 || len(f.Services) > 0) {
			continue
		}
		if len(r.Ports) > 0 && !anyPort(f.OpenPorts, r.Ports) {
			continue
		}
		if r.svc != nil && !r.svc.MatchString(svc) {
			continue
		}
		if r.text != nil && !r.text.MatchString(text) {
			continue
		}
		if r.notText != nil && r.notText.MatchString(text) {
			continue
		}
		if r.mac != nil && (registered == "" || !r.mac.MatchString(registered)) {
			continue
		}
		f.Type = r.Type
		break
	}
	if f.Type == "" && b != nil {
		f.Type = b.Type
	}
	private := registered == "" && len(f.MAC) >= 2 && strings.ContainsRune("26AEae", rune(f.MAC[1]))
	if f.Type == "" && private && len(f.OpenPorts) == 0 {
		f.Type = "phone" // phones and laptops use a random ("private") Wi-Fi address
	}
	if f.Type == "" {
		f.Type = "unknown"
	}
	f.Kind = TypeLabel(f.Type)
	if private && b == nil {
		d["privateMAC"] = "yes"
		if f.Type == "phone" {
			f.Kind = "Phone or laptop (private Wi-Fi address)"
		}
	}
	if brand == "Crestron" && len(f.OpenPorts) == 0 && len(f.Services) == 0 {
		// Crestron hardware with no control port open: video bars and UC devices managed through
		// XiO Cloud or room software. Monitored by presence until a driver exists.
		f.Kind = "Crestron UC / video bar (no control port open)"
	}
	if f.Group == "" {
		f.Group = groupOf(f.Type)
	}

	p := func(n int) bool { return has(f.OpenPorts, n) }
	switch {
	case p(41794) || p(41796):
		f.Driver = "crestron.4series.network"
	case strings.Contains(svc, "pjlink"):
		f.Driver = "generic.pjlink.class1"
	case p(1515):
		f.Driver = "samsung.mdc.display"
	}
	// Anything without a specific driver can still be watched for presence (ping, then ARP).
	if f.Driver == "" && f.Type != "computer" && f.Type != "phone" {
		f.Driver = "generic.presence"
	}
}

func anyPort(open, want []int) bool {
	for _, w := range want {
		if has(open, w) {
			return true
		}
	}
	return false
}

func groupOf(t string) string {
	switch t {
	case "display", "videowall", "projector":
		return "Displays"
	case "controller", "touchpanel", "matrix":
		return "Control & AV"
	case "dsp", "amp", "speaker", "microphone":
		return "Audio"
	case "camera", "ptz", "nvr", "intercom":
		return "Security"
	case "switch", "router", "ap":
		return "Network"
	case "videobar":
		return "Collaboration"
	case "encoder":
		return "AV over IP"
	case "computer", "phone", "printer":
		return "IT"
	case "lighting":
		return "Building"
	}
	return "Other"
}
