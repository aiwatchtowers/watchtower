package db

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

// creationStampQuery is SavedStateScope.creationStamp's query (WatchtowerDesktop).
const creationStampQuery = `SELECT CAST(tstamp AS TEXT) FROM goose_db_version ORDER BY id LIMIT 1`

func creationStamp(t *testing.T, path string) string {
	t.Helper()
	d, err := OpenExisting(path, compactCheckBusy)
	if err != nil {
		t.Fatalf("OpenExisting: %v", err)
	}
	defer d.Close()
	var stamp string
	if err := d.QueryRow(creationStampQuery).Scan(&stamp); err != nil {
		t.Fatalf("reading the creation stamp: %v", err)
	}
	return stamp
}

// The Desktop tells two databases at the same path apart (Start fresh) by goose's first row. Compaction and encryption
// must keep it, or the Mac would forget its reading places and the Chats panel's project.
func TestCreationStampSurvivesReopenCompactionAndEncryption(t *testing.T) {
	path := compactFixture(t)
	if _, err := time.Parse(time.DateTime, creationStamp(t, path)); err != nil {
		t.Fatalf("a new database's creation stamp: %v", err)
	}
	const made = "2026-01-02 03:04:05"
	compactExec(t, path, `UPDATE goose_db_version SET tstamp = ? WHERE id = (SELECT min(id) FROM goose_db_version)`, made)
	if got := creationStamp(t, path); got != made {
		t.Fatalf("after a reopen: %q, want %q", got, made)
	}
	res, err := Compact(context.Background(), path, CompactOptions{Force: true, Version: "1.0.0"})
	if err != nil || !res.Compacted {
		t.Fatalf("Compact: %v (%+v)", err, res)
	}
	if got := creationStamp(t, path); got != made {
		t.Fatalf("after compaction: %q, want %q", got, made)
	}

	encrypted := filepath.Join(t.TempDir(), "encrypted.db")
	exportFile(t, path, nil, encrypted, testDBKey)
	var got string
	if err := rawOpen(t, encrypted, testDBKey).QueryRow(creationStampQuery).Scan(&got); err != nil || got != made {
		t.Fatalf("after encryption: %q, %v; want %q", got, err, made)
	}
}
