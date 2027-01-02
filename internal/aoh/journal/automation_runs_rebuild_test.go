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

// downHarnessRebuilds takes the file from the current version to 261 with the
// Down of migrations 00262-00265 and of 00268 (permission_requests' terminal_*
// columns), 00271 (terminal_sessions' hook_plugin_at and held_prompt), 00275
// (automation_pushes), 00276 (terminal_sessions' agent_open_tools), 00277
// (workbench_folders' protection_accepted_at), 00278 (Watchman's channel
// cursors), 00279 (the board writes' trust), 00280 (the check-in's digest
// columns), 00281 (the start turn's columns), 00282 (targets'
// blocked_by_plan), 00284 (the criteria's tasks), 00285 (the trust of the
// owner's decision from the chat), 00286 (watchman_goals' merge_cap), 00287
// (terminal_sessions' target_inherited), 00288 (the link and the Undo copy of
// replaced sessions), 00289 (the taken messages of a Watchman chat), 00290
// (the quiet start tables and columns) and 00291 (the saved owner's lines,
// terminal_sessions' start_prompt_sha256 and restarted_from) above them.
func downHarnessRebuilds(t *testing.T, d *sql.DB) {
	t.Helper()
	dir := filepath.Join("..", "..", "db", "migrations")
	files, err := filepath.Glob(filepath.Join(dir, "0026[2-5]_*.sql"))
	require.NoError(t, err)
	for _, name := range []string{"00268_*.sql", "00271_*.sql", "00275_*.sql", "00276_*.sql", "00277_*.sql", "00278_*.sql",
		"00279_*.sql", "00280_*.sql", "00281_*.sql", "00282_*.sql", "00284_*.sql", "00285_*.sql", "00286_*.sql", "00287_*.sql", "00288_*.sql", "00289_*.sql",
		"00290_*.sql", "00291_*.sql"} {
		above, err := filepath.Glob(filepath.Join(dir, name))
		require.NoError(t, err)
		files = append(files, above...)
	}
	require.Len(t, files, 22)
	only := fstest.MapFS{}
	for _, f := range files {
		b, err := os.ReadFile(f)
		require.NoError(t, err)
		only[filepath.Base(f)] = &fstest.MapFile{Data: b}
	}
	p, err := goose.NewProvider(goose.DialectSQLite3, d, only, goose.WithDisableGlobalRegistry(true))
	require.NoError(t, err)
	_, err = p.DownTo(context.Background(), 261)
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
			// notifications migrations above them (00252, 00253),
			// owner_asks.line_unknown (00254) and Watchman's guard passes
			// and blocks (00259): goose refuses to apply versions below
			// the file's current one. ai_local_state (00272), the marks of
			// merged ideas (00273), ai_local_outage with ai_local_sent
			// (00274), the state of a line to an agent (00283), the sign-ins (00270) and the
			// transcripts' prefix index (00269) go first, by hand; then the
			// harness rebuilds (00262-00265), 00268, 00271, 00275-00282 and 00284-00291 go
			// back by their own Down, so the reopen runs them over the
			// installed triggers too.
			for _, stmt := range []string{
				`DROP TABLE ai_local_state`, `DROP TABLE ai_local_outage`, `DROP TABLE ai_local_sent`,
				`DROP TABLE account_secrets`,
				`DROP TRIGGER meeting_transcripts_prefix_ai`, `DROP TRIGGER meeting_transcripts_prefix_ad`,
				`DROP TRIGGER meeting_transcripts_prefix_au`, `DROP TABLE transcripts_prefix_fts`,
				`DROP TABLE watchman_long_calls`, `ALTER TABLE session_messages DROP COLUMN hold_reason`,
				`ALTER TABLE session_messages DROP COLUMN failed_at`,
				`DELETE FROM goose_db_version WHERE version_id IN (269, 270, 272, 273, 274, 283)`,
			} {
				_, err = d.Exec(stmt)
				require.NoError(t, err, stmt)
			}
			downHarnessRebuilds(t, d.DB)
			for _, stmt := range []string{
				`DROP TABLE watchman_lines`, `DROP TRIGGER targets_clear_block`,
				`DROP INDEX idx_watchman_items_guard_open`, `DROP INDEX idx_watchman_items_guard_key`,
			} {
				_, err = d.Exec(stmt)
				require.NoError(t, err, stmt)
			}
			for tbl, cols := range map[string][]string{
				"watchman_items": {"guard_key", "guard_text", "guard_branch", "pass_until", "pass_used_at", "pass_by",
					"merge_pr", "push_refs", "push_used_at", "guard_task", "prompt_used_at"},
				"targets": {"blocked_who", "blocked_on", "blocked_step", "blocked_why", "blocked_until", "blocked_at",
					"blocked_asked_at", "needs_owner_at", "needs_owner_text"},
			} {
				for _, col := range cols {
					_, err = d.Exec(`ALTER TABLE ` + tbl + ` DROP COLUMN ` + col)
					require.NoError(t, err, col)
				}
			}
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
