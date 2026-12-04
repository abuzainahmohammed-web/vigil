//go:build linux

package transport

import (
	"errors"
	"fmt"
	"io"
	"os"
	"syscall"
	"time"
	"unsafe"
)

var baudRates = map[int]uint32{
	1200: syscall.B1200, 2400: syscall.B2400, 4800: syscall.B4800, 9600: syscall.B9600,
	19200: syscall.B19200, 38400: syscall.B38400, 57600: syscall.B57600, 115200: syscall.B115200,
	230400: syscall.B230400,
}

// serialPort is a raw 8N1 serial port. RS-485 adapters that handle direction
// switching in hardware (the VIGIL Edge's isolated ports do) look the same.
type serialPort struct {
	f       *os.File
	timeout time.Duration
}

func openSerial(path string, baud int, timeout time.Duration) (*serialPort, error) {
	speed, ok := baudRates[baud]
	if !ok {
		return nil, fmt.Errorf("serial: unsupported baud %d", baud)
	}
	f, err := os.OpenFile(path, syscall.O_RDWR|syscall.O_NOCTTY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	t := syscall.Termios{
		Iflag:  syscall.IGNPAR,
		Cflag:  speed | syscall.CS8 | syscall.CLOCAL | syscall.CREAD,
		Ispeed: speed,
		Ospeed: speed,
	}
	t.Cc[syscall.VMIN] = 0
	t.Cc[syscall.VTIME] = 1 // 100 ms read granularity
	if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, f.Fd(), uintptr(syscall.TCSETS), uintptr(unsafe.Pointer(&t))); e != 0 {
		f.Close()
		return nil, fmt.Errorf("serial: configure %s: %v", path, e)
	}
	if err := syscall.SetNonblock(int(f.Fd()), false); err != nil {
		f.Close()
		return nil, err
	}
	return &serialPort{f: f, timeout: timeout}, nil
}

func (p *serialPort) Read(b []byte) (int, error) {
	deadline := time.Now().Add(p.timeout)
	for time.Now().Before(deadline) {
		n, err := p.f.Read(b)
		if n > 0 || (err != nil && !errors.Is(err, io.EOF)) {
			return n, err
		}
	}
	return 0, timeoutError{}
}

func (p *serialPort) Write(b []byte) (int, error) { return p.f.Write(b) }
func (p *serialPort) Close() error                { return p.f.Close() }

type timeoutError struct{}

func (timeoutError) Error() string   { return "serial: read timeout" }
func (timeoutError) Timeout() bool   { return true }
func (timeoutError) Temporary() bool { return true }
