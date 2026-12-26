package state

import (
	"context"
	"database/sql"
	"maps"
	"path/filepath"
	"testing"
	"time"
)

func TestSliceCounts(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "hub"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	if got, err := s.SliceCounts(); err != nil || got == nil || len(got) != 0 {
		t.Fatalf("SliceCounts of an empty table = %v %v, want an empty map", got, err)
	}
	if err := s.WithTx(context.Background(), func(tx *sql.Tx) error {
		for _, name := range []string{"digest-1", "digest-2-x", "digest_topic-1", "heartbeat"} {
			if err := SetSliceState(tx, name, "w-"+name, "h", time.Unix(1_800_000_000, 0)); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	got, err := s.SliceCounts()
	if want := map[string]int{"digest": 2, "digest_topic": 1, "heartbeat": 1}; err != nil || !maps.Equal(got, want) {
		t.Fatalf("SliceCounts = %v %v, want %v", got, err, want)
	}
	for kind, n := range got {
		if h, err := s.SliceHashes(kind); err != nil || len(h) != n {
			t.Fatalf("SliceHashes(%s) = %d rows %v, SliceCounts %d", kind, len(h), err, n)
		}
	}
}
