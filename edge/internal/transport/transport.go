// Package transport sends a request to a device and reads its reply over TCP or a serial port.
package transport

import (
	"bufio"
	"bytes"
	"crypto/md5"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"sync"
	"time"
)

// Options describe how to talk to one device.
type Options struct {
	Kind       string // "tcp" or "serial"
	Address    string // host:port for tcp
	SerialPath string // /dev/ttyUSB0 for serial
	Baud       int
	EOL        string // line ending for "line" reads
	ReadMode   string // "line" or "idle"
	Timeout    time.Duration
	Persistent bool
	Auth       string // "none" or "pjlink"
	Password   string
}

// Conn exchanges one request for one reply. It is safe for one caller at a time;
// the engine serialises access per device.
type Conn struct {
	opt    Options
	mu     sync.Mutex
	rw     io.ReadWriteCloser
	reader *bufio.Reader
	prefix string // PJLink auth digest, prepended to every command
}

// New prepares a connection; it dials lazily.
func New(opt Options) *Conn {
	if opt.Timeout == 0 {
		opt.Timeout = 2 * time.Second
	}
	return &Conn{opt: opt}
}

// Exchange sends req and returns the reply bytes (without the line ending for line mode).
func (c *Conn) Exchange(req []byte) ([]byte, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.rw == nil {
		if err := c.open(); err != nil {
			return nil, err
		}
	}
	resp, err := c.roundTrip(req)
	if err != nil || !c.opt.Persistent {
		c.closeLocked()
	}
	return resp, err
}

func (c *Conn) open() error {
	switch c.opt.Kind {
	case "tcp":
		nc, err := net.DialTimeout("tcp", c.opt.Address, c.opt.Timeout)
		if err != nil {
			return err
		}
		c.rw = deadlineConn{nc, c.opt.Timeout}
	case "serial":
		p, err := openSerial(c.opt.SerialPath, c.opt.Baud, c.opt.Timeout)
		if err != nil {
			return err
		}
		c.rw = p
	default:
		return fmt.Errorf("transport: unknown kind %q", c.opt.Kind)
	}
	c.reader = bufio.NewReader(c.rw)
	c.prefix = ""
	if c.opt.Auth == "pjlink" {
		return c.pjlinkGreeting()
	}
	return nil
}

// pjlinkGreeting reads "PJLINK 0" (no auth) or "PJLINK 1 <random>" and prepares the digest.
func (c *Conn) pjlinkGreeting() error {
	line, err := c.readLine()
	if err != nil {
		c.closeLocked()
		return fmt.Errorf("pjlink greeting: %w", err)
	}
	g := strings.TrimSpace(string(line))
	switch {
	case g == "PJLINK 0":
		return nil
	case strings.HasPrefix(g, "PJLINK 1 "):
		sum := md5.Sum([]byte(strings.TrimPrefix(g, "PJLINK 1 ") + c.opt.Password))
		c.prefix = hex.EncodeToString(sum[:])
		return nil
	case g == "PJLINK ERRA":
		c.closeLocked()
		return errors.New("pjlink: authentication failed")
	}
	c.closeLocked()
	return fmt.Errorf("pjlink: unexpected greeting %q", g)
}

func (c *Conn) roundTrip(req []byte) ([]byte, error) {
	if c.prefix != "" {
		req = append([]byte(c.prefix), req...)
	}
	if _, err := c.rw.Write(req); err != nil {
		return nil, err
	}
	if c.opt.ReadMode == "idle" {
		return c.readIdle()
	}
	line, err := c.readLine()
	if err == nil && c.opt.Auth == "pjlink" && string(line) == "PJLINK ERRA" {
		return nil, errors.New("pjlink: authentication failed (check the password)")
	}
	return line, err
}

func (c *Conn) readLine() ([]byte, error) {
	delim := byte('\n')
	if c.opt.EOL != "" {
		delim = c.opt.EOL[len(c.opt.EOL)-1]
	}
	b, err := c.reader.ReadBytes(delim)
	if err != nil && len(b) == 0 {
		return nil, err
	}
	return bytes.TrimRight(b, "\r\n"), nil
}

// readIdle collects bytes until 120 ms pass with no new data (binary protocols).
func (c *Conn) readIdle() ([]byte, error) {
	var out []byte
	buf := make([]byte, 512)
	deadline := time.Now().Add(c.opt.Timeout)
	idle := 120 * time.Millisecond
	for time.Now().Before(deadline) {
		if dc, ok := c.rw.(interface{ SetReadDeadline(time.Time) error }); ok {
			wait := idle
			if len(out) == 0 {
				wait = time.Until(deadline)
			}
			dc.SetReadDeadline(time.Now().Add(wait))
		}
		n, err := c.reader.Read(buf)
		out = append(out, buf[:n]...)
		if err != nil {
			var ne net.Error
			if errors.As(err, &ne) && ne.Timeout() {
				if len(out) > 0 {
					return out, nil
				}
				return nil, err
			}
			if len(out) > 0 {
				return out, nil
			}
			return nil, err
		}
	}
	if len(out) == 0 {
		return nil, errors.New("transport: no reply")
	}
	return out, nil
}

// Close releases the connection.
func (c *Conn) Close() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.closeLocked()
}

func (c *Conn) closeLocked() {
	if c.rw != nil {
		c.rw.Close()
		c.rw, c.reader = nil, nil
	}
}

// deadlineConn applies the timeout to every read and write.
type deadlineConn struct {
	net.Conn
	timeout time.Duration
}

func (d deadlineConn) Read(p []byte) (int, error) {
	return d.Conn.Read(p)
}

func (d deadlineConn) Write(p []byte) (int, error) {
	d.Conn.SetWriteDeadline(time.Now().Add(d.timeout))
	d.Conn.SetReadDeadline(time.Now().Add(d.timeout))
	return d.Conn.Write(p)
}

// timeoutError is returned by serial backends when no byte arrives in time.
type timeoutError struct{}

func (timeoutError) Error() string   { return "serial: read timeout" }
func (timeoutError) Timeout() bool   { return true }
func (timeoutError) Temporary() bool { return true }
