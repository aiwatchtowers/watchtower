package watchmangoal

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
)

var digestSince = time.Date(2026, 12, 10, 8, 0, 0, 0, time.UTC)

func at8601(t time.Time) string { return t.UTC().Format(time.RFC3339) }

func addHistory(t *testing.T, d *db.DB, target int64, from, to string, at time.Time) {
	t.Helper()
	exec(t, d, `INSERT INTO target_status_history (target_id, from_status, to_status, changed_at, actor) VALUES (?, ?, ?, ?, 'owner')`,
		target, from, to, at8601(at))
}

// forgetCreation drops the history rows target creation wrote at the real
// clock, so a test sets every change time itself.
func forgetCreation(t *testing.T, d *db.DB) {
	t.Helper()
	exec(t, d, `DELETE FROM target_status_history`)
}

func readDigest(t *testing.T, d *db.DB, goal int64, limit int) CheckinDigest {
	t.Helper()
	c, err := ReadCheckinDigest(context.Background(), d, goal, digestSince, limit)
	require.NoError(t, err)
	return c
}

func TestReadCheckinDigest_SinceFilters(t *testing.T) {
	d, wb := board(t)
	goal := newTarget(t, d, wb, 0)
	forgetCreation(t, d)
	old, fresh := newTarget(t, d, wb, goal), newTarget(t, d, wb, goal)
	forgetCreation(t, d)
	addHistory(t, d, old, "todo", "in_progress", digestSince.Add(-time.Hour))
	addHistory(t, d, fresh, "in_progress", "done", digestSince.Add(time.Hour))

	c := readDigest(t, d, goal, 10)
	require.Len(t, c.Targets, 1)
	assert.Equal(t, fresh, c.Targets[0].ID)
	assert.Equal(t, "in_progress", c.Targets[0].From)
	assert.Equal(t, "done", c.Targets[0].To)
	assert.Contains(t, c.Render(), "in_progress → done")
}

func TestReadCheckinDigest_GoalSubtreeOnly(t *testing.T) {
	d, wb := board(t)
	goal := newTarget(t, d, wb, 0)
	forgetCreation(t, d)
	inside := newTarget(t, d, wb, goal)
	outside := newTarget(t, d, wb, 0)
	forgetCreation(t, d)
	for _, id := range []int64{inside, outside} {
		addHistory(t, d, id, "todo", "done", digestSince.Add(time.Hour))
		exec(t, d, `UPDATE targets SET pr = '42', updated_at = ? WHERE id = ?`, at8601(digestSince.Add(time.Hour)), id)
		exec(t, d, `INSERT INTO owner_asks (project_id, target_id, kind, title, payload) VALUES (?, ?, 'question', 'Which?', '{}')`, wb, id)
	}
	c := readDigest(t, d, goal, 10)
	require.Len(t, c.Targets, 1)
	assert.Equal(t, inside, c.Targets[0].ID)
	require.Len(t, c.PRs, 1)
	assert.Equal(t, inside, c.PRs[0].TargetID)
	require.Len(t, c.Asks, 1)
	assert.Equal(t, inside, c.Asks[0].TargetID)
}

func TestReadCheckinDigest_AnsweredAskCarriesAnswer(t *testing.T) {
	d, wb := board(t)
	goal := newTarget(t, d, wb, 0)
	forgetCreation(t, d)
	exec(t, d, `INSERT INTO owner_asks (project_id, target_id, kind, title, payload, status, answer, answered_at, created_at)
		VALUES (?, ?, 'question', 'Which?', ?, 'answered', ?, ?, ?)`, wb, goal,
		`{"questions":[{"id":"q1","question":"Which one?","options":[{"label":"Red"},{"label":"Blue"}]}]}`,
		`{"answers":[{"id":"q1","labels":["Blue"],"other":""}],"note":"go on"}`,
		at8601(digestSince.Add(time.Hour)), at8601(digestSince.Add(-time.Hour)))
	c := readDigest(t, d, goal, 10)
	require.Len(t, c.Asks, 1)
	assert.Contains(t, c.Asks[0].Answer, "Blue")
	assert.Contains(t, c.Render(), "Blue")
}

func TestReadCheckinDigest_SessionsAndDecisions(t *testing.T) {
	d, wb := board(t)
	goal := newTarget(t, d, wb, 0)
	forgetCreation(t, d)
	exec(t, d, `INSERT INTO terminal_sessions (project_id, kind, title, target_id, folder_path, claude_session_id, last_active_at, finish_summary)
		VALUES (?, 'claude', 'Fix it', ?, '/tmp/x', 'abc', ?, 'done the fix')`, wb, goal, at8601(digestSince.Add(time.Hour)))
	exec(t, d, `INSERT INTO session_decisions (workbench_id, target_id, decided_by, decision, created_at) VALUES (?, ?, 'owner', 'use sqlite', ?)`,
		wb, goal, at8601(digestSince.Add(time.Hour)))
	c := readDigest(t, d, goal, 10)
	require.Len(t, c.Sessions, 1)
	assert.Equal(t, "done the fix", c.Sessions[0].Summary)
	assert.Equal(t, []string{"owner: use sqlite"}, c.Decisions)
}

func TestReadCheckinDigest_TopN(t *testing.T) {
	d, wb := board(t)
	goal := newTarget(t, d, wb, 0)
	forgetCreation(t, d)
	for i := range 30 {
		addHistory(t, d, goal, "todo", "in_progress", digestSince.Add(time.Duration(i+1)*time.Minute))
	}
	c := readDigest(t, d, goal, 10)
	assert.Len(t, c.Targets, 10)
	assert.Equal(t, 20, c.MoreTargets)
	assert.Contains(t, c.Render(), "… and 20 more")
}

func TestCheckinDigest_RenderEmpty(t *testing.T) {
	assert.Equal(t, "Ничего не изменилось.", CheckinDigest{}.Render())
	d, wb := board(t)
	goal := newTarget(t, d, wb, 0)
	forgetCreation(t, d)
	assert.Equal(t, "Ничего не изменилось.", readDigest(t, d, goal, 10).Render())
}

func TestCheckinDigest_RenderHeadings(t *testing.T) {
	c := CheckinDigest{Targets: []DigestTarget{{ID: 1, Text: "a", To: "done"}},
		Sessions: []DigestSession{{ID: 2, Title: "s"}}, PRs: []DigestPR{{TargetID: 1, PR: "7"}},
		Asks: []DigestAsk{{ID: 3, Title: "q"}}, Decisions: []string{"x"}}
	out := c.Render()
	for _, h := range []string{"Targets:", "Sessions:", "PRs:", "Asks:", "Decisions:"} {
		assert.Contains(t, out, h)
	}
}
