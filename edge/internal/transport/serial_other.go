//go:build !linux

package transport

import (
	"errors"
	"io"
	"time"
)

// Serial ports are supported on the Linux-based VIGIL Edge. The Windows Agent
// polls IP devices only until a Windows serial backend is added.
func openSerial(path string, baud int, timeout time.Duration) (io.ReadWriteCloser, error) {
	return nil, errors.New("serial: not supported on this platform yet")
}
