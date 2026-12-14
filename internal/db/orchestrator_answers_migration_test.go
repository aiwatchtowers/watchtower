package db

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Migration 00226 backfills the chat's answers made before it from their
// applied answer_ask actions (a lost compare-and-set failed its action, so
// applied means the chat's answer was stored); an executing, failed or
// other surface's action, or an ask gone, writes no row. Down drops it.
func TestMigration00226_BackfillsAppliedChatAnswers(t *testing.T) {
	d := openTestDB(t)
	require.NoError(t, gooseDownTo(d.DB, "migrations", 225))
	wb := newTestWorkbench(t, d)
	ask := func() int64 {
		res, err := d.Exec(`INSERT INTO owner_asks (project_id, kind, title, status, answer) VALUES (?, 'question', 'Q', 'answered', '{}')`, wb)
		require.NoError(t, err)
		id, err := res.LastInsertId()
		require.NoError(t, err)
		return id
	}
	action := func(askID int64, surface, status, appliedAt string) int64 {
		res, err := d.Exec(`INSERT INTO agent_actions (tool, args_json, reason, surface, conversation_id, context_type, context_id, status, applied_at)
			VALUES ('answer_ask', ?, 'asked', ?, 1, 'orchestrator', '1', ?, ?)`,
			fmt.Sprintf(`{"ask_id":%d,"answer":{},"reason":"asked"}`, askID), surface, status, appliedAt)
		require.NoError(t, err)
		id, err := res.LastInsertId()
		require.NoError(t, err)
		return id
	}
	won, executing, failed, other := ask(), ask(), ask(), ask()
	wonAction := action(won, "orchestrator", "applied", "2026-12-01T10:00:00Z")
	action(executing, "orchestrator", "executing", "")
	action(failed, "orchestrator", "failed", "2026-12-01T10:01:00Z")
	action(other, "desktop", "applied", "2026-12-01T10:02:00Z")
	action(987654, "orchestrator", "applied", "2026-12-01T10:03:00Z") // its ask is gone

	require.NoError(t, gooseUpTo(d.DB, "migrations", 226))
	rows, err := d.Query(`SELECT ask_id, action_id, answered_at FROM orchestrator_answers ORDER BY ask_id`)
	require.NoError(t, err)
	defer rows.Close()
	var got []string
	for rows.Next() {
		var a, x int64
		var at string
		require.NoError(t, rows.Scan(&a, &x, &at))
		got = append(got, fmt.Sprintf("%d/%d/%s", a, x, at))
	}
	require.NoError(t, rows.Err())
	assert.Equal(t, []string{fmt.Sprintf("%d/%d/2026-12-01T10:00:00Z", won, wonAction)}, got)

	require.NoError(t, gooseDownTo(d.DB, "migrations", 225))
	var n int
	require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE name = 'orchestrator_answers'`).Scan(&n))
	assert.Zero(t, n)
}
