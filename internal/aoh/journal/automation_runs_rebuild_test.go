package journal

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"
	"testing/fstest"

	"github.com/pressly/goose/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
)

// downHarnessRebuilds takes the file from the current version to 254 with the
// Down of migrations 00255-00258.
func downHarnessRebuilds(t *testing.T, d *sql.DB) {
	t.Helper()
	dir := filepath.Join("..", "..", "db", "migrations")
	files, err := filepath.Glob(filepath.Join(dir, "0025[5-8]_*.sql"))
	require.NoError(t, err)
	require.Len(t, files, 4)
	only := fstest.MapFS{}
	for _, f := range files {
		b, err := os.ReadFile(f)
		require.NoError(t, err)
		only[filepath.Base(f)] = &fstest.MapFile{Data: b}
	}
	p, err := goose.NewProvider(goose.DialectSQLite3, d, only, goose.WithDisableGlobalRegistry(true))
	require.NoError(t, err)
	_, err = p.DownTo(context.Background(), 254)
	require.NoError(t, err)
}

// TestAOHTriggersSurviveAutomationRunsRebuild: main's migration 00250
// rebuilds automation_runs on a file whose journal triggers are installed.
// Several of them name the table in their bodies, so the rebuild must not
// fail on them, must keep every one, and they must still fire.
func TestAOHTriggersSurviveAutomationRunsRebuild(t *testing.T) {
	ctx := context.Background()
	for name, role := range map[string]Role{"primary": RolePrimary, "aoh": RoleAOH} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "wt.db")
			d, err := db.Open(path)
			require.NoError(t, err)
			// Back to a file before 00250 and 00251, so also before the
			// notifications migrations above them (00252, 00253) and
			// owner_asks.line_unknown (00254): goose refuses to apply
			// versions below the file's current one. The harness rebuilds
			// (00255-00258) go back by their own Down, so the reopen runs
			// them over the installed triggers too.
			downHarnessRebuilds(t, d.DB)
			_, err = d.Exec(`ALTER TABLE automations DROP COLUMN inputs_json`)
			require.NoError(t, err)
			_, err = d.Exec(`ALTER TABLE owner_asks DROP COLUMN line_unknown`)
			require.NoError(t, err)
			for _, tbl := range []string{"notification_events", "notification_settings", "notification_routes"} {
				_, err = d.Exec(`DROP TABLE ` + tbl)
				require.NoError(t, err)
			}
			_, err = d.Exec(`DELETE FROM goose_db_version WHERE version_id >= 250`)
			require.NoError(t, err)
			_, err = InstallTriggers(ctx, d.DB, role)
			require.NoError(t, err)
			before := triggerCount(t, d.DB)
			require.NoError(t, d.Close())

			d, err = db.Open(path)
			require.NoError(t, err, "the rebuild runs over the installed triggers")
			t.Cleanup(func() { _ = d.Close() })
			assert.Equal(t, before, triggerCount(t, d.DB))

			res, err := d.Exec(`INSERT INTO automations (slug, scope, path, name) VALUES ('digest', 'personal', '/acme/digest.md', 'Digest')`)
			require.NoError(t, err)
			a, err := res.LastInsertId()
			require.NoError(t, err)
			res, err = d.Exec(`INSERT INTO automation_runs (automation_id, trigger, status) VALUES (?, 'manual', 'queued')`, a)
			require.NoError(t, err)
			run, err := res.LastInsertId()
			require.NoError(t, err)
			_, err = d.Exec(`INSERT INTO automation_run_steps (run_id, seq, kind, status) VALUES (?, 1, 'llm', 'ok')`, run)
			require.NoError(t, err)
			for _, tbl := range []string{"automation_runs", "automation_run_steps"} {
				assert.Equal(t, 1, count(t, d.DB, `SELECT COUNT(*) FROM handback_log WHERE tbl = '`+tbl+`'`), "the %s trigger fires", tbl)
			}
		})
	}
}
