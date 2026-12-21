package daemon

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/fsutil"
	"watchtower/internal/orchestrator"
)

func newOrchestratorDaemon(t *testing.T, consent *fakeConsent) (*Daemon, *db.DB) {
	t.Helper()
	d, database, _ := newBackfillDaemon(t)
	d.SetConsent(consent.read)
	return d, database
}

func TestOrchestratorDaemon_RetentionRunsDaily(t *testing.T) {
	fc := newFakeConsent(consentPausedByOwner) // a mechanical phase: runs paused too
	d, database := newOrchestratorDaemon(t, fc)
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	wb, err := database.CreateWorkbench("acme-web", t.TempDir())
	require.NoError(t, err)
	res, err := database.Exec(`INSERT INTO chat_conversations (title, context_type, context_id, created_at, updated_at)
		VALUES ('', ?, ?, 0, 0)`, db.OrchestratorContextType, strconv.FormatInt(wb, 10))
	require.NoError(t, err)
	conv, err := res.LastInsertId()
	require.NoError(t, err)
	message := func(text string, at time.Time) {
		_, err := database.Exec(`INSERT INTO chat_messages (conversation_id, role, text, created_at) VALUES (?, 'user', ?, ?)`,
			conv, text, float64(at.Unix()))
		require.NoError(t, err)
	}
	texts := func() []string {
		rows, err := database.Query(`SELECT text FROM chat_messages ORDER BY id`)
		require.NoError(t, err)
		defer rows.Close()
		var out []string
		for rows.Next() {
			var s string
			require.NoError(t, rows.Scan(&s))
			out = append(out, s)
		}
		require.NoError(t, rows.Err())
		return out
	}
	cutoff := now.Add(-14 * 24 * time.Hour)
	message("older", cutoff.Add(-time.Minute))
	message("newer", now.Add(-24*time.Hour))

	d.orchestratorPhases(context.Background(), now)
	assert.Equal(t, []string{"newer"}, texts(), "the delete runs with now − 14 days")

	message("older 2", cutoff.Add(-time.Minute))
	d.orchestratorPhases(context.Background(), now.Add(23*time.Hour))
	assert.Equal(t, []string{"newer", "older 2"}, texts(), "once a day")

	d.orchestratorPhases(context.Background(), now.Add(24*time.Hour))
	assert.Equal(t, []string{"newer"}, texts(), "a day later it runs again")
}

// A failed retention run is tried again the next cycle, not a day later.
func TestOrchestratorDaemon_RetentionRetriesAfterFailure(t *testing.T) {
	d, database := newOrchestratorDaemon(t, newFakeConsent(consentPausedByOwner))
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	wb, err := database.CreateWorkbench("acme-web", t.TempDir())
	require.NoError(t, err)
	res, err := database.Exec(`INSERT INTO chat_conversations (title, context_type, context_id, created_at, updated_at)
		VALUES ('', ?, ?, 0, 0)`, db.OrchestratorContextType, strconv.FormatInt(wb, 10))
	require.NoError(t, err)
	conv, err := res.LastInsertId()
	require.NoError(t, err)
	tx, err := database.Begin()
	require.NoError(t, err)
	require.NoError(t, db.InsertOrchestratorTurnTx(tx, "hub-old", conv, 1, db.OrchestratorTurnAccess{}, now.Add(-15*24*time.Hour)))
	require.NoError(t, tx.Commit())
	turns := func() int {
		var n int
		require.NoError(t, database.QueryRow(`SELECT COUNT(*) FROM orchestrator_turns`).Scan(&n))
		return n
	}
	_, err = database.Exec(`CREATE TRIGGER fail_turn_delete BEFORE DELETE ON orchestrator_turns
		BEGIN SELECT RAISE(ABORT, 'forced'); END`)
	require.NoError(t, err)

	d.orchestratorPhases(context.Background(), now)
	assert.Equal(t, 1, turns(), "the failed run deleted nothing")

	_, err = database.Exec(`DROP TRIGGER fail_turn_delete`)
	require.NoError(t, err)
	d.orchestratorPhases(context.Background(), now.Add(time.Hour))
	assert.Zero(t, turns(), "the next cycle runs it again")
}

// The retention clock is wall time: a monotonic reading stops while the Mac
// sleeps, so a day measured on it can last several.
func TestOrchestratorDaemon_RetentionWallClock(t *testing.T) {
	d, _ := newOrchestratorDaemon(t, newFakeConsent(consentPausedByOwner))
	now := time.Now() // carries a monotonic reading
	d.orchestratorPhases(context.Background(), now)
	assert.Equal(t, now.Round(0), d.orchestratorRetain, "stored without the monotonic reading")
	assert.NotContains(t, d.orchestratorRetain.String(), "m=")
}

// settleFx is an orchestrator daemon over a database file (the sweep locks
// beside it) with one executing action of a Watchman chat.
func settleFx(t *testing.T) (d *Daemon, database *db.DB, conv, id int64) {
	t.Helper()
	d, _ = newOrchestratorDaemon(t, newFakeConsent(consentPausedByOwner)) // mechanical: runs paused too
	database, err := db.Open(filepath.Join(t.TempDir(), "w.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = database.Close() })
	d.SetDB(database)
	wb, err := database.CreateWorkbench("acme-web", t.TempDir())
	require.NoError(t, err)
	res, err := database.Exec(`INSERT INTO chat_conversations (title, context_type, context_id, created_at, updated_at)
		VALUES ('', ?, ?, 0, 0)`, db.OrchestratorContextType, strconv.FormatInt(wb, 10))
	require.NoError(t, err)
	conv, err = res.LastInsertId()
	require.NoError(t, err)
	res, err = database.Exec(`INSERT INTO agent_actions (tool, args_json, reason, surface, conversation_id, context_type, context_id,
		turn_id, status) VALUES ('set_project_goal', '{"text":"Ship billing"}', 'asked', 'orchestrator', ?, ?, ?, 't1', 'executing')`,
		conv, db.OrchestratorContextType, strconv.FormatInt(wb, 10))
	require.NoError(t, err)
	id, err = res.LastInsertId()
	require.NoError(t, err)
	return d, database, conv, id
}

func actionState(t *testing.T, database *db.DB, id int64) (status, reason string) {
	t.Helper()
	require.NoError(t, database.QueryRow(`SELECT status, error FROM agent_actions WHERE id = ?`, id).Scan(&status, &reason))
	return status, reason
}

// The cycle settles an orchestrator action whose process went away; a live
// turn holding its turn lock keeps it (the lock's path is held equal to
// chatstore's by the orchestrator package's external test).
func TestOrchestratorDaemon_SettlesInterrupted(t *testing.T) {
	d, database, conv, id := settleFx(t)
	dir, err := orchestrator.DatabaseDir(context.Background(), database)
	require.NoError(t, err)
	lock := filepath.Join(dir, "chat_turns", strconv.FormatInt(conv, 10)+".lock")
	require.NoError(t, os.MkdirAll(filepath.Dir(lock), 0o700))
	unlock, err := fsutil.LockFile(context.Background(), lock)
	require.NoError(t, err)
	d.orchestratorPhases(context.Background(), time.Now())
	status, _ := actionState(t, database, id)
	assert.Equal(t, "executing", status, "the turn is alive")
	unlock()

	d.orchestratorPhases(context.Background(), time.Now())
	status, reason := actionState(t, database, id)
	assert.Equal(t, "failed", status)
	assert.Equal(t, orchestrator.InterruptedReason, reason)
}
