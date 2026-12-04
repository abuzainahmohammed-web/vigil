// Package store is the edge's store-and-forward log.
//
// Records are appended to daily JSON-lines files. The uplink reads from a saved
// cursor and advances it only after the platform confirms receipt, so nothing is
// lost while the internet is down. Files older than the retention period are deleted.
package store

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/pixora/vigil/edge/internal/model"
)

// Store is safe for concurrent use.
type Store struct {
	dir       string
	retention time.Duration
	mu        sync.Mutex
	file      *os.File
	fileDay   string
	now       func() time.Time
}

// Cursor marks how far the uplink has delivered: a file name and a line number.
type Cursor struct {
	File string `json:"file"`
	Line int    `json:"line"`
}

// Open creates the directory if needed.
func Open(dir string, retention time.Duration) (*Store, error) {
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return nil, err
	}
	return &Store{dir: dir, retention: retention, now: time.Now}, nil
}

// Put appends one record. Errors are printed, never fatal: monitoring must continue.
func (s *Store) Put(r model.Record) {
	if err := s.Append(r); err != nil {
		fmt.Fprintln(os.Stderr, "store:", err)
	}
}

// Append writes one record to today's file.
func (s *Store) Append(r model.Record) error {
	if r.Time.IsZero() {
		r.Time = s.now().UTC()
	}
	b, err := json.Marshal(r)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	day := r.Time.UTC().Format("2006-01-02")
	if s.file == nil || s.fileDay != day {
		if s.file != nil {
			s.file.Close()
		}
		f, err := os.OpenFile(filepath.Join(s.dir, day+".jsonl"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o640)
		if err != nil {
			return err
		}
		s.file, s.fileDay = f, day
	}
	_, err = s.file.Write(append(b, '\n'))
	return err
}

// Read returns up to max records after the cursor, and the cursor after them.
func (s *Store) Read(c Cursor, max int) ([]model.Record, Cursor, error) {
	s.mu.Lock()
	if s.file != nil {
		s.file.Sync()
	}
	s.mu.Unlock()
	files, err := s.files()
	if err != nil {
		return nil, c, err
	}
	var out []model.Record
	next := c
	for _, name := range files {
		if c.File != "" && name < c.File {
			continue
		}
		skip := 0
		if name == c.File {
			skip = c.Line
		}
		f, err := os.Open(filepath.Join(s.dir, name))
		if err != nil {
			return out, next, err
		}
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 64*1024), 1024*1024)
		line := 0
		for sc.Scan() {
			line++
			if line <= skip {
				continue
			}
			var r model.Record
			if err := json.Unmarshal(sc.Bytes(), &r); err == nil {
				out = append(out, r)
			}
			next = Cursor{File: name, Line: line}
			if len(out) >= max {
				f.Close()
				return out, next, nil
			}
		}
		f.Close()
	}
	return out, next, nil
}

// Prune deletes files older than the retention period.
func (s *Store) Prune() error {
	files, err := s.files()
	if err != nil {
		return err
	}
	cutoff := s.now().UTC().Add(-s.retention).Format("2006-01-02")
	for _, name := range files {
		if strings.TrimSuffix(name, ".jsonl") < cutoff {
			if err := os.Remove(filepath.Join(s.dir, name)); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
	}
	return nil
}

func (s *Store) files() ([]string, error) {
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".jsonl") {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)
	return names, nil
}

// LoadCursor reads a saved cursor; a missing file means "from the start".
func LoadCursor(path string) Cursor {
	var c Cursor
	b, err := os.ReadFile(path)
	if err == nil {
		json.Unmarshal(b, &c)
	}
	return c
}

// SaveCursor writes the cursor atomically.
func SaveCursor(path string, c Cursor) error {
	b, _ := json.Marshal(c)
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o640); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// Close closes the current file.
func (s *Store) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.file != nil {
		return s.file.Close()
	}
	return nil
}
