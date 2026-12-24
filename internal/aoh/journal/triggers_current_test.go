package journal

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
)

func schemaVersion(t *testing.T, d *sql.DB) int {
	t.Helper()
	var v int
	require.NoError(t, d.QueryRow(`PRAGMA schema_version`).Scan(&v))
	return v
}

func triggerCount(t *testing.T, d *sql.DB) int {
	t.Helper()
	var n int
	require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='trigger' AND (name LIKE 'handback\_%' ESCAPE '\' OR name = ?)`, PurgeCaptureTrigger).Scan(&n))
	return n
}

// TestAOHTriggersCurrentSetNotRewritten (#3126 item 7): a runner start
// over a file whose trigger set is already the role's touches nothing: no
// write transaction, no schema change (which would make every process
// re-prepare its statements), the same count returned.
func TestAOHTriggersCurrentSetNotRewritten(t *testing.T) {
	ctx := context.Background()
	for _, role := range []Role{RolePrimary, RoleAOH} {
		d := openLooseDB(t)
		n, err := InstallTriggers(ctx, d, role)
		require.NoError(t, err)
		v := schemaVersion(t, d)
		again, err := InstallTriggers(ctx, d, role)
		require.NoError(t, err)
		assert.Equal(t, n, again)
		assert.Equal(t, v, schemaVersion(t, d), "role %v: a current set is left as it is", role)
	}
}

// TestAOHTriggersStaleSetReinstalled: any difference from the role's set
// (another role, a trigger dropped by a table rebuild, a stray trigger an
// older build left, a changed body) takes the full install.
func TestAOHTriggersStaleSetReinstalled(t *testing.T) {
	ctx := context.Background()
	for name, spoil := range map[string]func(d *sql.DB) error{
		"another role": func(d *sql.DB) error { _, err := InstallTriggers(ctx, d, RoleAOH); return err },
		"one dropped": func(d *sql.DB) error {
			_, err := d.Exec(`DROP TRIGGER "` + TriggerName("targets", "insert") + `"`)
			return err
		},
		"a stray one": func(d *sql.DB) error {
			_, err := d.Exec(`CREATE TRIGGER handback_stray AFTER INSERT ON targets BEGIN SELECT 1; END`)
			return err
		},
		"capture dropped": func(d *sql.DB) error {
			_, err := d.Exec(`DROP TRIGGER "` + PurgeCaptureTrigger + `"`)
			return err
		},
		"a changed body": func(d *sql.DB) error {
			name := TriggerName("targets", "insert")
			if _, err := d.Exec(`DROP TRIGGER "` + name + `"`); err != nil {
				return err
			}
			_, err := d.Exec(`CREATE TRIGGER "` + name + `" AFTER INSERT ON targets BEGIN SELECT 1; END`)
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			d := openLooseDB(t)
			n, err := InstallTriggers(ctx, d, RolePrimary)
			require.NoError(t, err)
			want := triggerCount(t, d)
			require.NoError(t, spoil(d))
			v := schemaVersion(t, d)
			again, err := InstallTriggers(ctx, d, RolePrimary)
			require.NoError(t, err)
			assert.Equal(t, n, again)
			assert.NotEqual(t, v, schemaVersion(t, d), "reinstalled")
			assert.Equal(t, want, triggerCount(t, d))
			fresh := openLooseDB(t)
			_, err = InstallTriggers(ctx, fresh, RolePrimary)
			require.NoError(t, err)
			assert.Equal(t, triggerSet(t, fresh), triggerSet(t, d), "the role's set, byte for byte")
		})
	}
}

func triggerSet(t *testing.T, d *sql.DB) map[string]string {
	t.Helper()
	rows, err := d.Query(`SELECT name, sql FROM sqlite_master WHERE type='trigger'`)
	require.NoError(t, err)
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var n, s string
		require.NoError(t, rows.Scan(&n, &s))
		out[n] = s
	}
	require.NoError(t, rows.Err())
	return out
}

// TestAOHTriggersCurrentSetTakesNoWriteLock: on a file another process
// is writing (its write lock held), a runner start over a current set
// returns at once: the check runs in a read-only transaction, never
// behind the writer's lock.
func TestAOHTriggersCurrentSetTakesNoWriteLock(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "wt.db")
	d, err := db.Open(path)
	require.NoError(t, err)
	t.Cleanup(func() { _ = d.Close() })
	_, err = InstallTriggers(ctx, d.DB, RolePrimary)
	require.NoError(t, err)

	other, err := db.Open(path)
	require.NoError(t, err)
	t.Cleanup(func() { _ = other.Close() })
	tx, err := other.Begin() // BEGIN IMMEDIATE: the write lock
	require.NoError(t, err)
	t.Cleanup(func() { _ = tx.Rollback() })

	_, err = InstallTriggers(ctx, d.DB, RolePrimary)
	require.NoError(t, err, "a current set needs no write lock")
}
