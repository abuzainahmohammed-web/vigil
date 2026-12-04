//go:build !linux && !windows

package transport

import (
	"errors"
	"io"
	"time"
)

// Serial ports are supported on Linux (VIGIL Edge) and Windows (VIGIL Agent).
func openSerial(path string, baud int, timeout time.Duration) (io.ReadWriteCloser, error) {
	return nil, errors.New("serial: not supported on this platform yet")
}
