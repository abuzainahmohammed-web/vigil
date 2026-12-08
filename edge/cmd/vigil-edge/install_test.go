package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestImportLabConfig(t *testing.T) {
	dir := t.TempDir()
	old := filepath.Join(dir, "edge.json")
	os.WriteFile(old, []byte("\xef\xbb\xbf"+`{"edgeId":"edge-lab-01","dataDir":"C:\\old\\data","localToken":"lt",
	 "uplink":{"url":"http://127.0.0.1:8443","token":"tok"},
	 "controllers":{"listen":"0.0.0.0:47800","agents":{"rmc4-lab":"s3cret"},"plainListen":"0.0.0.0:47801","plainAgents":{"rmc4-lab":"192.168.1.102"}},
	 "devices":[{"id":"rmc4","name":"RMC4","room":"Lab","driver":"crestron.4series.network","host":"192.168.1.102"}]}`), 0o600)
	cfg := &config{EdgeID: "edge-newpc"}
	if err := importOld(cfg, old, dir); err != nil {
		t.Fatal(err)
	}
	if cfg.EdgeID != "edge-lab-01" || cfg.Uplink.Token != "tok" || cfg.Controllers.Agents["rmc4-lab"] != "s3cret" ||
		cfg.Controllers.PlainAgents["rmc4-lab"] != "192.168.1.102" || len(cfg.Devices) != 1 || cfg.LocalToken != "lt" {
		t.Fatalf("import incomplete: %+v", cfg)
	}
	cfg.DataDir = filepath.Join(dir, "new")
	cfg.Uplink.CursorFile = ""
	cfg.defaults()
	p := filepath.Join(dir, "out.json")
	if err := writeConfig(p, cfg); err != nil {
		t.Fatal(err)
	}
	back, err := loadConfig(p)
	if err != nil || back.Uplink.EdgeID != "edge-lab-01" || !strings.HasPrefix(back.Uplink.CursorFile, cfg.DataDir) {
		t.Fatalf("round trip: %v %+v", err, back)
	}
}

func TestSlugAndTaskXML(t *testing.T) {
	if s := slugify("MOHD-LAPTOP"); s != "mohd-laptop" {
		t.Fatal(s)
	}
	b := utf16LE("<a>é</a>")
	if b[0] != 0xFF || b[1] != 0xFE || len(b) != 2+2*8 {
		t.Fatalf("utf16: %v", b)
	}
	if xmlEsc(`C:\a & "b"`) != `C:\a &amp; &quot;b&quot;` {
		t.Fatal("xml escape")
	}
}
