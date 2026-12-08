package main

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// logSink keeps the last lines in memory for the console and writes a rotating log file
// (edge.log, edge.log.1 … edge.log.3, 5 MB each).
type logSink struct {
	mu    sync.Mutex
	lines []string
	part  string
	path  string
	f     *os.File
	size  int64
	echo  io.Writer
}

const (
	logKeep    = 600
	logMaxSize = 5 << 20
	logFiles   = 3
)

func newLogSink(path string, echo io.Writer) *logSink {
	l := &logSink{path: path, echo: echo}
	if path != "" {
		os.MkdirAll(filepath.Dir(path), 0o755)
		l.open()
	}
	return l
}

func (l *logSink) open() {
	f, err := os.OpenFile(l.path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o640)
	if err != nil {
		return
	}
	st, _ := f.Stat()
	l.f, l.size = f, st.Size()
}

func (l *logSink) rotate() {
	l.f.Close()
	for i := logFiles - 1; i >= 1; i-- {
		os.Rename(l.path+"."+itoa(i), l.path+"."+itoa(i+1))
	}
	os.Rename(l.path, l.path+".1")
	l.open()
}

func itoa(i int) string { return string(rune('0' + i)) }

func (l *logSink) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.echo != nil {
		l.echo.Write(p)
	}
	if l.f != nil {
		if l.size+int64(len(p)) > logMaxSize {
			l.rotate()
		}
		if l.f != nil {
			n, _ := l.f.Write(p)
			l.size += int64(n)
		}
	}
	text := l.part + string(p)
	parts := strings.Split(text, "\n")
	l.part = parts[len(parts)-1]
	for _, s := range parts[:len(parts)-1] {
		l.lines = append(l.lines, s)
	}
	if over := len(l.lines) - logKeep; over > 0 {
		l.lines = append([]string(nil), l.lines[over:]...)
	}
	return len(p), nil
}

// Tail returns up to n recent lines, oldest first.
func (l *logSink) Tail(n int) []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	if n <= 0 || n > len(l.lines) {
		n = len(l.lines)
	}
	return append([]string(nil), l.lines[len(l.lines)-n:]...)
}
