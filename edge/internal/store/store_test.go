package store

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/pixora/vigil/edge/internal/model"
)

func TestAppendReadCursorPrune(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir, 30*24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	old := time.Now().UTC().Add(-40 * 24 * time.Hour)
	s.Append(model.Record{Kind: "event", Code: "old", Time: old})
	for i := 0; i < 5; i++ {
		s.Append(model.Record{Kind: "state", Device: "d", Points: map[string]any{"i": i}})
	}

	recs, cur, err := s.Read(Cursor{}, 3)
	if err != nil || len(recs) != 3 || recs[0].Code != "old" {
		t.Fatalf("first read: %v %d %+v", err, len(recs), recs)
	}
	cp := filepath.Join(dir, "cursor")
	SaveCursor(cp, cur)
	recs, cur, _ = s.Read(LoadCursor(cp), 10)
	if len(recs) != 3 {
		t.Fatalf("second read got %d, want 3", len(recs))
	}
	recs, _, _ = s.Read(cur, 10)
	if len(recs) != 0 {
		t.Fatalf("nothing should be left, got %d", len(recs))
	}

	if err := s.Prune(); err != nil {
		t.Fatal(err)
	}
	recs, _, _ = s.Read(Cursor{}, 10)
	if len(recs) != 5 {
		t.Fatalf("after prune want 5 records, got %d", len(recs))
	}
}
