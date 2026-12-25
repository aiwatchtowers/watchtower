package journal

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
)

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
			// notifications migrations above them (00252, 00253),
			// owner_asks.line_unknown (00254), the transcripts' prefix
			// index (00255) and the sign-ins (00256): goose refuses to
			// apply versions below the file's current one.
			_, err = d.Exec(`ALTER TABLE automations DROP COLUMN inputs_json`)
			require.NoError(t, err)
			_, err = d.Exec(`ALTER TABLE owner_asks DROP COLUMN line_unknown`)
			require.NoError(t, err)
			for _, trg := range []string{"meeting_transcripts_prefix_ai", "meeting_transcripts_prefix_ad", "meeting_transcripts_prefix_au"} {
				_, err = d.Exec(`DROP TRIGGER ` + trg)
				require.NoError(t, err)
			}
			for _, tbl := range []string{"notification_events", "notification_settings", "notification_routes", "transcripts_prefix_fts", "account_secrets"} {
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
