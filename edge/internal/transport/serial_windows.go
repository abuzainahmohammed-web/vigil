//go:build windows

package transport

import (
	"fmt"
	"io"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

// Windows serial backend (COM ports, incl. USB-to-RS-232/485 adapters) using kernel32.
// STATUS: cross-compiled only; test with a USB serial adapter on a Windows test PC.

var (
	kernel32           = syscall.NewLazyDLL("kernel32.dll")
	procGetCommState   = kernel32.NewProc("GetCommState")
	procSetCommState   = kernel32.NewProc("SetCommState")
	procSetCommTimeout = kernel32.NewProc("SetCommTimeouts")
	procPurgeComm      = kernel32.NewProc("PurgeComm")
)

// dcb mirrors the Win32 DCB structure (28 bytes).
type dcb struct {
	DCBlength  uint32
	BaudRate   uint32
	Flags      uint32
	wReserved  uint16
	XonLim     uint16
	XoffLim    uint16
	ByteSize   byte
	Parity     byte
	StopBits   byte
	XonChar    byte
	XoffChar   byte
	ErrorChar  byte
	EofChar    byte
	EvtChar    byte
	wReserved1 uint16
}

type commTimeouts struct {
	ReadIntervalTimeout         uint32
	ReadTotalTimeoutMultiplier  uint32
	ReadTotalTimeoutConstant    uint32
	WriteTotalTimeoutMultiplier uint32
	WriteTotalTimeoutConstant   uint32
}

type winSerial struct{ h syscall.Handle }

func openSerial(path string, baud int, timeout time.Duration) (io.ReadWriteCloser, error) {
	name := path
	if !strings.HasPrefix(name, `\\.\`) {
		name = `\\.\` + name // needed for COM10 and above
	}
	p, err := syscall.UTF16PtrFromString(name)
	if err != nil {
		return nil, err
	}
	h, err := syscall.CreateFile(p, syscall.GENERIC_READ|syscall.GENERIC_WRITE, 0, nil, syscall.OPEN_EXISTING, 0, 0)
	if err != nil {
		return nil, fmt.Errorf("serial: open %s: %w", path, err)
	}
	var d dcb
	d.DCBlength = uint32(unsafe.Sizeof(d))
	if r, _, e := procGetCommState.Call(uintptr(h), uintptr(unsafe.Pointer(&d))); r == 0 {
		syscall.CloseHandle(h)
		return nil, fmt.Errorf("serial: GetCommState: %v", e)
	}
	d.BaudRate = uint32(baud)
	d.ByteSize = 8
	d.Parity = 0                       // none
	d.StopBits = 0                     // one
	d.Flags = 0x0001 | 0x0010 | 0x1000 // fBinary, DTR enable, RTS enable
	if r, _, e := procSetCommState.Call(uintptr(h), uintptr(unsafe.Pointer(&d))); r == 0 {
		syscall.CloseHandle(h)
		return nil, fmt.Errorf("serial: SetCommState: %v", e)
	}
	t := commTimeouts{ReadIntervalTimeout: 100, ReadTotalTimeoutConstant: uint32(timeout / time.Millisecond), WriteTotalTimeoutConstant: 2000}
	if r, _, e := procSetCommTimeout.Call(uintptr(h), uintptr(unsafe.Pointer(&t))); r == 0 {
		syscall.CloseHandle(h)
		return nil, fmt.Errorf("serial: SetCommTimeouts: %v", e)
	}
	procPurgeComm.Call(uintptr(h), 0x0008|0x0004) // clear RX and TX buffers
	return &winSerial{h: h}, nil
}

func (s *winSerial) Read(b []byte) (int, error) {
	var n uint32
	if err := syscall.ReadFile(s.h, b, &n, nil); err != nil {
		return int(n), err
	}
	if n == 0 {
		return 0, timeoutError{}
	}
	return int(n), nil
}

func (s *winSerial) Write(b []byte) (int, error) {
	var n uint32
	err := syscall.WriteFile(s.h, b, &n, nil)
	return int(n), err
}

func (s *winSerial) Close() error { return syscall.CloseHandle(s.h) }
