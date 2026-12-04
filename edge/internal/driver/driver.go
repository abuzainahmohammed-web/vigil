// Package driver loads VIGIL declarative drivers and turns their templates into
// bytes on the wire and responses into data points.
package driver

import (
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Driver mirrors contracts/driver.schema.json.
type Driver struct {
	ID        string              `json:"id"`
	Vendor    string              `json:"vendor"`
	Family    string              `json:"family"`
	Models    []string            `json:"models"`
	Class     string              `json:"class"`
	Version   string              `json:"version"`
	Status    string              `json:"status"`
	Firmware  string              `json:"firmware"`
	Sources   []string            `json:"sources"`
	Params    map[string]Param    `json:"params"`
	Transport Transport           `json:"transport"`
	Checksum  *Checksum           `json:"checksum"`
	Polls     []Poll              `json:"polls"`
	Commands  map[string]*Command `json:"commands"`
}

type Param struct {
	Type    string `json:"type"`
	Default any    `json:"default"`
	Label   string `json:"label"`
}

type Transport struct {
	Type       string `json:"type"`
	Port       int    `json:"port"`
	Baud       int    `json:"baud"`
	Encoding   string `json:"encoding"`
	EOL        string `json:"eol"`
	Read       string `json:"read"`
	TimeoutMs  int    `json:"timeoutMs"`
	Auth       string `json:"auth"`
	Persistent *bool  `json:"persistent"`
	// tcpcheck only: ports to probe and how often
	Ports    []int  `json:"ports"`
	Interval string `json:"interval"`
}

type Checksum struct {
	Type string `json:"type"`
	From int    `json:"from"`
}

type Poll struct {
	Every  string             `json:"every"`
	Send   string             `json:"send"`
	Expect string             `json:"expect"`
	Map    map[string]Mapping `json:"map"`

	interval time.Duration
	re       *regexp.Regexp
}

type Mapping struct {
	Group int               `json:"group"`
	Type  string            `json:"type"`
	Enum  map[string]string `json:"enum"`
}

type Command struct {
	Send   string         `json:"send"`
	Expect string         `json:"expect"`
	Args   map[string]any `json:"args"`

	re *regexp.Regexp
}

// Load reads and validates one driver file.
func Load(path string) (*Driver, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return Parse(b)
}

// Parse decodes and prepares a driver.
func Parse(b []byte) (*Driver, error) {
	var d Driver
	dec := json.NewDecoder(strings.NewReader(string(b)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&d); err != nil {
		return nil, fmt.Errorf("driver json: %w", err)
	}
	if d.ID == "" || d.Transport.Type == "" {
		return nil, fmt.Errorf("driver: id and transport.type are required")
	}
	if d.Transport.Encoding == "" {
		d.Transport.Encoding = "ascii"
	}
	if d.Transport.Read == "" {
		d.Transport.Read = "line"
		if d.Transport.Encoding == "hex" {
			d.Transport.Read = "idle"
		}
	}
	if d.Transport.TimeoutMs == 0 {
		d.Transport.TimeoutMs = 2000
	}
	for i := range d.Polls {
		p := &d.Polls[i]
		iv, err := time.ParseDuration(p.Every)
		if err != nil || iv < time.Second {
			return nil, fmt.Errorf("driver %s poll %d: bad interval %q", d.ID, i, p.Every)
		}
		p.interval = iv
		if p.re, err = regexp.Compile(p.Expect); err != nil {
			return nil, fmt.Errorf("driver %s poll %d: %w", d.ID, i, err)
		}
	}
	for name, c := range d.Commands {
		if c.Expect != "" {
			re, err := regexp.Compile(c.Expect)
			if err != nil {
				return nil, fmt.Errorf("driver %s command %s: %w", d.ID, name, err)
			}
			c.re = re
		}
	}
	return &d, nil
}

// LoadDir loads every *.json driver under dir (recursively), keyed by id.
func LoadDir(dir string) (map[string]*Driver, error) {
	out := map[string]*Driver{}
	err := filepath.WalkDir(dir, func(p string, e os.DirEntry, err error) error {
		if err != nil || e.IsDir() || !strings.HasSuffix(p, ".json") {
			return err
		}
		d, err := Load(p)
		if err != nil {
			return fmt.Errorf("%s: %w", p, err)
		}
		out[d.ID] = d
		return nil
	})
	return out, err
}

// Interval returns the poll interval.
func (p *Poll) Interval() time.Duration { return p.interval }

var placeholder = regexp.MustCompile(`\{([a-zA-Z0-9_]+)(?::([0-9]*[xXd]))?\}`)

// Render fills {name} and {name:02X} placeholders from values.
func Render(tmpl string, values map[string]any) (string, error) {
	var missing []string
	out := placeholder.ReplaceAllStringFunc(tmpl, func(m string) string {
		sub := placeholder.FindStringSubmatch(m)
		v, ok := values[sub[1]]
		if !ok {
			missing = append(missing, sub[1])
			return m
		}
		if sub[2] == "" {
			return fmt.Sprint(v)
		}
		n, err := toInt(v)
		if err != nil {
			missing = append(missing, sub[1]+" (not a number)")
			return m
		}
		return fmt.Sprintf("%"+sub[2], n)
	})
	if len(missing) > 0 {
		return "", fmt.Errorf("missing values: %s", strings.Join(missing, ", "))
	}
	return out, nil
}

func toInt(v any) (int64, error) {
	switch t := v.(type) {
	case int:
		return int64(t), nil
	case int64:
		return t, nil
	case float64:
		return int64(t), nil
	case string:
		return strconv.ParseInt(t, 0, 64)
	}
	return 0, fmt.Errorf("not a number")
}

// Encode turns a rendered template into the bytes to send.
func (d *Driver) Encode(rendered string) ([]byte, error) {
	if d.Transport.Encoding == "hex" {
		b, err := hex.DecodeString(strings.NewReplacer(" ", "", ":", "").Replace(rendered))
		if err != nil {
			return nil, fmt.Errorf("hex template: %w", err)
		}
		if d.Checksum != nil && d.Checksum.Type == "sum8" {
			var sum byte
			for _, x := range b[d.Checksum.From:] {
				sum += x
			}
			b = append(b, sum)
		}
		return b, nil
	}
	return []byte(rendered + d.Transport.EOL), nil
}

// Decode turns response bytes into the string regexes run against.
func (d *Driver) Decode(b []byte) string {
	if d.Transport.Encoding == "hex" {
		return strings.ToUpper(hex.EncodeToString(b))
	}
	return strings.TrimRight(string(b), "\r\n"+d.Transport.EOL)
}

// Extract applies a poll's regex and mapping. ok is false when the response did not match.
func (p *Poll) Extract(resp string) (map[string]any, bool) {
	m := p.re.FindStringSubmatch(resp)
	if m == nil {
		return nil, false
	}
	out := map[string]any{}
	for name, mp := range p.Map {
		if mp.Group >= len(m) {
			continue
		}
		raw := m[mp.Group]
		if mp.Enum != nil {
			if v, ok := mp.Enum[raw]; ok {
				out[name] = v
			} else {
				out[name] = "unknown"
			}
			continue
		}
		switch mp.Type {
		case "int":
			if n, err := strconv.ParseInt(raw, 10, 64); err == nil {
				out[name] = n
			}
		case "bool":
			out[name] = raw == "1" || strings.EqualFold(raw, "true") || strings.EqualFold(raw, "on")
		default:
			out[name] = raw
		}
	}
	return out, true
}

// Matches reports whether a command response is the expected one (true if no expectation).
func (c *Command) Matches(resp string) bool {
	return c.re == nil || c.re.MatchString(resp)
}
