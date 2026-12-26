package db

import (
	"context"
	"database/sql"
	"strconv"
	"testing"

	"watchtower/internal/sqlcipher"
)

// copyConnFixture opens the fixture at path on a private connection, as
// the encryption step opens its copy.
func copyConnFixture(t *testing.T, path string) *sql.Conn {
	t.Helper()
	d := sql.OpenDB(&sqlcipher.Connector{Path: path})
	t.Cleanup(func() { _ = d.Close() })
	c, err := d.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

func TestWriteCopyRecord_RecordsAndClearsTheCounter(t *testing.T) {
	path := compactFixture(t)
	compactExec(t, path, `INSERT INTO db_maintenance (key, value) VALUES ('encrypt_failures', '2'), ('encrypt_failures_version', '1.0.0')`)
	c := copyConnFixture(t, path)
	if err := WriteCopyRecord(context.Background(), c); err != nil {
		t.Fatalf("WriteCopyRecord: %v", err)
	}
	var want int64
	if err := c.QueryRowContext(context.Background(), `SELECT max(version_id) FROM goose_db_version WHERE is_applied = 1`).Scan(&want); err != nil {
		t.Fatal(err)
	}
	got := maintenanceRows(t, c)
	if got[maintLastCompactedVersion] != strconv.FormatInt(want, 10) {
		t.Errorf("last_compacted_version = %q, want %d", got[maintLastCompactedVersion], want)
	}
	if got[maintCompactedAt] == "" {
		t.Error("compacted_at not written")
	}
	for _, k := range []string{maintEncryptFailures, maintEncryptFailuresVersion} {
		if _, ok := got[k]; ok {
			t.Errorf("%s still present", k)
		}
	}
}

func maintenanceRows(t *testing.T, c *sql.Conn) map[string]string {
	t.Helper()
	rows, err := c.QueryContext(context.Background(), `SELECT key, value FROM db_maintenance`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	got := map[string]string{}
	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err != nil {
			t.Fatal(err)
		}
		got[k] = v
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return got
}

func TestWriteCopyRecord_NoMaintenanceTableIsAnError(t *testing.T) {
	path := compactFixture(t)
	compactExec(t, path, `DROP TABLE db_maintenance`)
	if err := WriteCopyRecord(context.Background(), copyConnFixture(t, path)); err == nil {
		t.Fatal("WriteCopyRecord on a copy without db_maintenance: nil error")
	}
}

func TestCountEncryptFailure_CapPerVersion(t *testing.T) {
	path := compactFixture(t)
	d, err := OpenExistingRW(path, compactCheckBusy)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	for i := 1; i <= EncryptMaxFailures; i++ {
		gave, err := EncryptGaveUp(d, "1.0.0")
		if err != nil || gave {
			t.Fatalf("before failure %d: gave up = %v, %v", i, gave, err)
		}
		n, err := CountEncryptFailure(d, "1.0.0")
		if err != nil || n != i {
			t.Fatalf("CountEncryptFailure = %d, %v; want %d", n, err, i)
		}
	}
	if gave, err := EncryptGaveUp(d, "1.0.0"); err != nil || !gave {
		t.Fatalf("after %d failures: gave up = %v, %v", EncryptMaxFailures, gave, err)
	}
	if n, err := EncryptFailures(d, "1.0.0"); err != nil || n != EncryptMaxFailures {
		t.Fatalf("EncryptFailures = %d, %v", n, err)
	}
	if gave, err := EncryptGaveUp(d, "1.1.0"); err != nil || gave {
		t.Fatalf("a new version: gave up = %v, %v", gave, err)
	}
	if n, err := EncryptFailures(d, "1.1.0"); err != nil || n != 0 {
		t.Fatalf("EncryptFailures under a new version = %d, %v", n, err)
	}
	if n, err := CountEncryptFailure(d, "1.1.0"); err != nil || n != 1 {
		t.Fatalf("a new version restarts at 1: %d, %v", n, err)
	}
	// The compaction counter is a different key.
	if gave, err := gaveUp(d, maintCompactFailures, maintCompactFailuresVersion, "1.0.0", compactMaxFailures); err != nil || gave {
		t.Fatalf("compaction counter touched: %v, %v", gave, err)
	}
}
