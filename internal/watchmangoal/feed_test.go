package watchmangoal

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
)

// feedAt is when a pass runs; the goals are handed over at testNow.
var feedAt = testNow.Add(10 * time.Minute)

// feedBoard is a goal handed over by its session, with one task under it.
func feedBoard(t *testing.T) (d *db.DB, goal, task, session int64) {
	t.Helper()
	d, wb := board(t)
	goal = newTarget(t, d, wb, 0)
	task = newTarget(t, d, wb, goal)
	mustSet(t, d, goal, 0, "a")
	session = newSession(t, d, wb, "claude", goal)
	arm(t, d, session, "desktop")
	forgetCreation(t, d)
	return d, goal, task, session
}

func agentMoved(t *testing.T, d *db.DB, target int64, to string, at time.Time) (key string) {
	t.Helper()
	exec(t, d, `INSERT INTO target_status_history (target_id, from_status, to_status, changed_at, actor) VALUES (?, 'todo', ?, ?, 'agent')`,
		target, to, at8601(at))
	return fmt.Sprintf("watchman:status:%d", count(t, d, `SELECT MAX(id) FROM target_status_history`))
}

// allowedCommand is a command of session that Watchman allowed once.
func allowedCommand(t *testing.T, d *db.DB, session, target int64, at time.Time) (key string) {
	t.Helper()
	exec(t, d, `INSERT INTO watchman_items (workbench_id, session_id, target_id, kind, ref_kind, ref_id, state, outcome, choice, question, park_reason, created_at, decided_at)
		VALUES ((SELECT project_id FROM terminal_sessions WHERE id = ?1), ?1, ?2, 'guard', 'guard', (SELECT COALESCE(MAX(id), 0) + 1 FROM watchman_items),
			'done', 'answered', 'allow', 'tag — Bash: make deploy', 'tag', ?3, ?3)`, session, target, at8601(at))
	return fmt.Sprintf("watchman:guard:%d", count(t, d, `SELECT MAX(id) FROM watchman_items`))
}

type note struct{ key, text string }

func goalNotes(t *testing.T, d *db.DB, goal int64) (out []note) {
	t.Helper()
	rows, err := d.Query(`SELECT m.client_key, m.text FROM chat_messages m JOIN chat_conversations c ON c.id = m.conversation_id
		WHERE c.context_type = 'watchman_goal' AND c.context_id = ? ORDER BY m.id`, fmt.Sprint(goal))
	require.NoError(t, err)
	defer rows.Close()
	for rows.Next() {
		var n note
		require.NoError(t, rows.Scan(&n.key, &n.text))
		out = append(out, n)
	}
	require.NoError(t, rows.Err())
	return out
}

func writeNote(t *testing.T, d *db.DB, goal int64, key string) {
	t.Helper()
	require.NoError(t, d.WithTx(func(tx *sql.Tx) error {
		conv, err := ConversationFor(tx, goal)
		if err != nil {
			return err
		}
		_, err = db.InsertWatchmanChatNoteTx(tx, conv, "note", key)
		return err
	}))
}

// between runs step between the pass's read and its first write, and counts
// the write transactions.
func between(d *db.DB, step func()) (inTx func(func(*sql.Tx) error) error, writes *int) {
	writes = new(int)
	return func(fn func(*sql.Tx) error) error {
		if *writes++; *writes == 1 && step != nil {
			step()
		}
		return d.WithTx(fn)
	}, writes
}

func TestWriteFeed_WritesAndIsIdempotent(t *testing.T) {
	d, goal, task, session := feedBoard(t)
	guard := allowedCommand(t, d, session, goal, testNow.Add(time.Minute))
	status := agentMoved(t, d, task, "in_review", testNow.Add(2*time.Minute))
	want := []note{{guard, "**Commands** · 1 allowed once"}, {status, fmt.Sprintf("**In review** · #%d board item", task)}}
	for _, wrote := range []int{2, 0} {
		n, err := WriteFeed(context.Background(), d, feedAt)
		require.NoError(t, err)
		assert.Equal(t, wrote, n)
		assert.Equal(t, want, goalNotes(t, d, goal))
	}
}

// Watchman manager D16: a helper session bound to its parent's target is in
// the goal's lines; before that its command is in none.
func TestWriteFeed_ChildOfArmedIsCovered(t *testing.T) {
	d, goal, _, session := feedBoard(t)
	child := newSession(t, d, int64(count(t, d, `SELECT project_id FROM terminal_sessions WHERE id = ?`, session)), "claude", 0)
	exec(t, d, `UPDATE terminal_sessions SET target_id = NULL, parent_session_id = ? WHERE id = ?`, session, child)
	exec(t, d, `INSERT INTO watchman_arming (scope, ref_id, armed_at, armed_by) VALUES ('target', ?, ?, 'cli') ON CONFLICT DO NOTHING`, goal, at8601(testNow))
	guard := allowedCommand(t, d, child, goal, testNow.Add(time.Minute))
	exec(t, d, `UPDATE watchman_items SET target_id = NULL WHERE session_id = ?`, child)
	_, err := WriteFeed(context.Background(), d, feedAt)
	require.NoError(t, err)
	require.Empty(t, goalNotes(t, d, goal))

	n, err := d.BindArmedChildren(context.Background())
	require.NoError(t, err)
	require.Equal(t, 1, n)
	_, err = WriteFeed(context.Background(), d, feedAt)
	require.NoError(t, err)
	assert.Equal(t, []note{{guard, "**Commands** · 1 allowed once"}}, goalNotes(t, d, goal))
}

func TestWriteFeed_NothingNewWritesNothing(t *testing.T) {
	d, _, _, _ := feedBoard(t)
	inTx, writes := between(d, nil)
	n, err := writeFeed(context.Background(), d, feedAt, inTx)
	require.NoError(t, err)
	assert.Zero(t, n)
	assert.Zero(t, *writes, "no write transaction")
	assert.Zero(t, count(t, d, `SELECT COUNT(*) FROM chat_conversations`))
}

func TestWriteFeed_TakeBackBetweenReadAndWrite(t *testing.T) {
	d, goal, task, session := feedBoard(t)
	allowedCommand(t, d, session, goal, testNow.Add(time.Minute))
	agentMoved(t, d, task, "in_review", testNow.Add(2*time.Minute))
	deps, _ := fakeDeps(d)
	inTx, writes := between(d, func() {
		_, err := TakeBack(context.Background(), deps, session, "owner_ui")
		require.NoError(t, err)
	})
	n, err := writeFeed(context.Background(), d, feedAt, inTx)
	require.NoError(t, err)
	assert.Zero(t, n)
	assert.Equal(t, 1, *writes)
	assert.Empty(t, goalNotes(t, d, goal))
}

// Another pass covered some of the commands: this pass's count is wrong now,
// the next one counts again.
func TestWriteFeed_CursorMovedDropsTheGuardLine(t *testing.T) {
	d, goal, task, session := feedBoard(t)
	first := allowedCommand(t, d, session, goal, testNow.Add(time.Minute))
	last := allowedCommand(t, d, session, goal, testNow.Add(time.Minute))
	status := agentMoved(t, d, task, "in_review", testNow.Add(2*time.Minute))
	inTx, _ := between(d, func() { writeNote(t, d, goal, first) })
	n, err := writeFeed(context.Background(), d, feedAt, inTx)
	require.NoError(t, err)
	assert.Equal(t, 1, n)
	want := []note{{first, "note"}, {status, fmt.Sprintf("**In review** · #%d board item", task)}}
	assert.Equal(t, want, goalNotes(t, d, goal))

	n, err = WriteFeed(context.Background(), d, feedAt)
	require.NoError(t, err)
	assert.Equal(t, 1, n)
	assert.Equal(t, append(want, note{last, "**Commands** · 1 allowed once"}), goalNotes(t, d, goal))
}

// One goal's failed write costs no other goal its lines, and the next pass
// writes what is missing.
func TestWriteFeed_AFailedGoalKeepsTheOthers(t *testing.T) {
	d, goal, task, session := feedBoard(t)
	wb := int64(count(t, d, `SELECT project_id FROM terminal_sessions WHERE id = ?`, session))
	other := newTarget(t, d, wb, 0)
	otherTask := newTarget(t, d, wb, other)
	mustSet(t, d, other, 0, "a")
	arm(t, d, newSession(t, d, wb, "claude", other), "desktop")
	forgetCreation(t, d)
	agentMoved(t, d, task, "done", testNow.Add(time.Minute))
	agentMoved(t, d, otherTask, "done", testNow.Add(time.Minute))

	calls := 0
	n, err := writeFeed(context.Background(), d, feedAt, func(fn func(*sql.Tx) error) error {
		if calls++; calls > 1 {
			return d.WithTx(fn)
		}
		return d.WithTx(func(tx *sql.Tx) error {
			if err := fn(tx); err != nil {
				return err
			}
			return errors.New("disk full")
		})
	})
	require.ErrorContains(t, err, "disk full")
	assert.Equal(t, 1, n)
	assert.Empty(t, goalNotes(t, d, goal))
	assert.Len(t, goalNotes(t, d, other), 1)

	n, err = WriteFeed(context.Background(), d, feedAt)
	require.NoError(t, err)
	assert.Equal(t, 1, n)
	assert.Len(t, goalNotes(t, d, goal), 1)
}

// The unreadable goal comes first in the pass, and the other one is written.
func TestWriteFeed_AnUnreadableGoalKeepsTheOthers(t *testing.T) {
	d, goal, _, session := feedBoard(t)
	wb := int64(count(t, d, `SELECT project_id FROM terminal_sessions WHERE id = ?`, session))
	other := newTarget(t, d, wb, 0)
	otherTask := newTarget(t, d, wb, other)
	mustSet(t, d, other, 0, "a")
	arm(t, d, newSession(t, d, wb, "claude", other), "desktop")
	forgetCreation(t, d)
	key := agentMoved(t, d, otherTask, "done", testNow.Add(time.Minute))
	exec(t, d, `UPDATE watchman_arming SET armed_at = 'soon' WHERE scope = 'session' AND ref_id = ?`, session)

	n, err := WriteFeed(context.Background(), d, feedAt)
	require.ErrorContains(t, err, fmt.Sprintf("goal %d", goal))
	assert.Equal(t, 1, n)
	assert.Equal(t, []note{{key, fmt.Sprintf("**Done** · #%d board item", otherTask)}}, goalNotes(t, d, other))
	assert.Empty(t, goalNotes(t, d, goal))
}

func TestWriteFeed_RedactsRowText(t *testing.T) {
	d, goal, task, _ := feedBoard(t)
	exec(t, d, `UPDATE targets SET text = ? WHERE id = ?`, "use\nghp_abcdefghijklmnopqrstuvwxyz0123", task) // leak-check:allow
	agentMoved(t, d, task, "in_review", testNow.Add(time.Minute))
	_, err := WriteFeed(context.Background(), d, feedAt)
	require.NoError(t, err)
	got := goalNotes(t, d, goal)
	require.Len(t, got, 1)
	assert.NotContains(t, got[0].text, "ghp_")
	assert.NotContains(t, got[0].text, "\n")
	assert.Contains(t, got[0].text, fmt.Sprintf("**In review** · #%d use ", task))
}

func TestWriteFeed_RedactsAgentError(t *testing.T) {
	d, goal, _, session := feedBoard(t)
	reason := "bad gateway\nghp_abcdefghijklmnopqrstuvwxyz0123 " // leak-check:allow
	reason += strings.Repeat("x", 2000-len(reason))
	at := db.AgentStateStamp(testNow.Add(time.Minute))
	exec(t, d, `UPDATE terminal_sessions SET agent_state = 'waiting', agent_state_at = ?1, agent_failed_at = ?1, agent_error = ?2 WHERE id = ?3`,
		at, reason, session)
	n, err := WriteFeed(context.Background(), d, feedAt)
	require.NoError(t, err)
	assert.Equal(t, 1, n)
	got := goalNotes(t, d, goal)
	require.Len(t, got, 1)
	assert.Equal(t, fmt.Sprintf("watchman:session:%d:failed:%s", session, at), got[0].key)
	assert.NotContains(t, got[0].text, "ghp_")
	assert.NotContains(t, got[0].text, "\n")
	shown, ok := strings.CutPrefix(got[0].text, "**Session stopped with an error** · New session · ")
	require.True(t, ok, got[0].text)
	assert.Contains(t, shown, "bad gateway ")
	assert.LessOrEqual(t, utf8.RuneCountInString(shown), 600)
}
