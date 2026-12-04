package driver

import (
	"encoding/hex"
	"strings"
	"testing"
)

func TestRepoDriversLoad(t *testing.T) {
	ds, err := LoadDir("../../../drivers")
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"generic.pjlink.class1", "samsung.mdc.display"} {
		if ds[id] == nil {
			t.Fatalf("driver %s not loaded", id)
		}
	}
}

func TestSamsungFrameAndParse(t *testing.T) {
	d, err := Load("../../../drivers/samsung/mdc-display.json")
	if err != nil {
		t.Fatal(err)
	}
	r, err := Render(d.Polls[0].Send, map[string]any{"displayId": 1})
	if err != nil {
		t.Fatal(err)
	}
	b, err := d.Encode(r)
	if err != nil {
		t.Fatal(err)
	}
	// AA 11 01 00 + checksum(11+01+00 = 12)
	if got := strings.ToUpper(hex.EncodeToString(b)); got != "AA11010012" {
		t.Fatalf("frame = %s", got)
	}
	// ACK: AA FF 01 03 41 11 01 <cs>
	pts, ok := d.Polls[0].Extract(d.Decode([]byte{0xAA, 0xFF, 0x01, 0x03, 0x41, 0x11, 0x01, 0x57}))
	if !ok || pts["power"] != "on" {
		t.Fatalf("parse = %v %v", pts, ok)
	}
}

func TestRenderMissingParam(t *testing.T) {
	if _, err := Render("%1INPT {input}", map[string]any{}); err == nil {
		t.Fatal("expected error for missing input")
	}
}

func TestUnknownFieldRejected(t *testing.T) {
	_, err := Parse([]byte(`{"id":"x.y","transport":{"type":"tcp"},"bogus":1}`))
	if err == nil {
		t.Fatal("unknown field should be rejected")
	}
}
