package db

import (
	"context"
	"slices"
	"testing"
)

// Compaction keeps every rowid: VACUUM may renumber the rowids of a table
// without an INTEGER PRIMARY KEY, and the saved cursors would then skip or
// repeat rows. If this fails after a driver upgrade, compaction must reset
// those cursors (spec D2.8) — do not relax the test.
func TestCompact_PreservesRowids(t *testing.T) {
	checkCompactPreservesRowids(t, compactFixture(t))
}

// checkCompactPreservesRowids seeds RowidTablesForTest in the database at
// path, compacts it and fails the test when a rowid changed.
func checkCompactPreservesRowids(t *testing.T, path string) {
	t.Helper()
	d, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if err := SeedRowidTablesForTest(d); err != nil {
		t.Fatal(err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}

	before := rowidSnapshot(t, path)
	res, err := Compact(context.Background(), path, CompactOptions{Force: true, Version: "1.0.0"})
	if err != nil || !res.Compacted {
		t.Fatalf("Compact: (%+v, %v)", res, err)
	}
	after := rowidSnapshot(t, path)
	for table, rows := range before {
		if len(rows) == 0 {
			t.Fatalf("%s: no rows seeded", table)
		}
		if !slices.Equal(rows, after[table]) {
			t.Errorf("%s rowids changed:\nbefore %v\nafter  %v", table, rows, after[table])
		}
	}
}

// rowidSnapshot is RowidSnapshotForTest over the database at path.
func rowidSnapshot(t *testing.T, path string) map[string][]string {
	t.Helper()
	d, err := OpenExisting(path, compactCheckBusy)
	if err != nil {
		t.Fatalf("OpenExisting: %v", err)
	}
	defer d.Close()
	snap, err := RowidSnapshotForTest(d)
	if err != nil {
		t.Fatal(err)
	}
	return snap
}
