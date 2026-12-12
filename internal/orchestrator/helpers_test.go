package orchestrator

import (
	"context"
	"fmt"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
)

// Fixtures planted with raw SQL: the read models only read these tables.

func newWorkbench(t *testing.T, d *db.DB) int64 {
	t.Helper()
	id, err := d.CreateWorkbench("acme-web", t.TempDir())
	require.NoError(t, err)
	return id
}

func exec(t *testing.T, d *db.DB, q string, args ...any) int64 {
	t.Helper()
	res, err := d.Exec(q, args...)
	require.NoError(t, err)
	id, err := res.LastInsertId()
	require.NoError(t, err)
	return id
}

func stamp(at time.Time) string { return at.UTC().Format(time.RFC3339) }

func newTarget(t *testing.T, d *db.DB, wb int64, text, status string) int64 {
	t.Helper()
	return exec(t, d, `INSERT INTO targets (text, period_start, period_end, status, project_id)
		VALUES (?, '2026-12-01', '2026-12-31', ?, ?)`, text, status, wb)
}

var sessionSeq int

func newSession(t *testing.T, d *db.DB, wb int64, title string, target int64) int64 {
	t.Helper()
	sessionSeq++
	var tgt any
	if target > 0 {
		tgt = target
	}
	return exec(t, d, `INSERT INTO terminal_sessions (project_id, kind, title, target_id, folder_path, claude_session_id, last_active_at)
		VALUES (?, 'claude', ?, ?, '/repo/acme-web', ?, ?)`, wb, title, tgt, fmt.Sprintf("cs-%d", sessionSeq),
		stamp(time.Date(2026, 12, 1, 0, 0, sessionSeq, 0, time.UTC)))
}

func newAsk(t *testing.T, d *db.DB, wb, session int64, title, summary string) int64 {
	t.Helper()
	return exec(t, d, `INSERT INTO owner_asks (project_id, session_id, kind, title, summary) VALUES (?, ?, 'question', ?, ?)`,
		wb, session, title, summary)
}

func newChat(t *testing.T, d *db.DB, wb int64) int64 {
	t.Helper()
	return exec(t, d, `INSERT INTO chat_conversations (title, context_type, context_id, created_at, updated_at)
		VALUES ('', ?, ?, 0, 0)`, db.OrchestratorContextType, strconv.FormatInt(wb, 10))
}

func newMessage(t *testing.T, d *db.DB, conv int64, role, text, turn string, at time.Time) int64 {
	t.Helper()
	return exec(t, d, `INSERT INTO chat_messages (conversation_id, role, text, created_at, turn_id) VALUES (?, ?, ?, ?, ?)`,
		conv, role, text, float64(at.UnixNano())/1e9, turn)
}

// newOwnerTurn is an owner message with its turn key, as a composed turn
// writes it.
func newOwnerTurn(t *testing.T, d *db.DB, conv int64, text, turn string, at time.Time) int64 {
	t.Helper()
	id := newMessage(t, d, conv, "user", text, turn, at)
	exec(t, d, `INSERT INTO orchestrator_turns (turn_id, conversation_id, owner_message_id, created_at) VALUES (?, ?, ?, ?)`,
		turn, conv, id, stamp(at))
	return id
}

func newAction(t *testing.T, d *db.DB, conv, wb int64, tool, turn string, at time.Time) int64 {
	t.Helper()
	return exec(t, d, `INSERT INTO agent_actions (tool, args_json, reason, surface, conversation_id, context_type, context_id,
		turn_id, status, created_at) VALUES (?, '{}', 'asked', 'orchestrator', ?, ?, ?, ?, 'applied', ?)`,
		tool, conv, db.OrchestratorContextType, strconv.FormatInt(wb, 10), turn, stamp(at))
}

func newItem(t *testing.T, d *db.DB, wb, session int64, question string, at time.Time) int64 {
	t.Helper()
	ref := exec(t, d, `INSERT INTO owner_asks (project_id, session_id, kind, title, status, answer, answered_at)
		VALUES (?, ?, 'question', 'q', 'answered', '{}', '')`, wb, nullID(session))
	return exec(t, d, `INSERT INTO watchman_items (workbench_id, session_id, kind, ref_kind, ref_id, state, outcome,
		question, choice, created_at, decided_at) VALUES (?, ?, 'ask', 'ask', ?, 'done', 'answered', ?, 'yes', ?, ?)`,
		wb, nullID(session), ref, question, stamp(at), stamp(at))
}

func newDecision(t *testing.T, d *db.DB, wb, session int64, decision string, at time.Time) int64 {
	t.Helper()
	return exec(t, d, `INSERT INTO session_decisions (workbench_id, session_id, decided_by, decision, created_at)
		VALUES (?, ?, 'watchman', ?, ?)`, wb, nullID(session), decision, stamp(at))
}

func newCoach(t *testing.T, d *db.DB, wb int64, title string, at time.Time) int64 {
	t.Helper()
	return exec(t, d, `INSERT INTO coach_proposals (fingerprint, kind, destination, workbench_id, title, why, metric, sources, created_at)
		VALUES (?, 'add', 'session', ?, ?, 'because', 'corrections', 2, ?)`, "fp-"+title, wb, title, stamp(at))
}

func arm(t *testing.T, d *db.DB, scope string, ref int64) {
	t.Helper()
	exec(t, d, `INSERT INTO watchman_arming (scope, ref_id, armed_at, armed_by) VALUES (?, ?, ?, 'cli')`,
		scope, ref, stamp(time.Now()))
}

func nullID(id int64) any {
	if id == 0 {
		return nil
	}
	return id
}

func liveOf(ids ...int64) Live {
	return func(context.Context) (map[int64]bool, error) {
		out := map[int64]bool{}
		for _, id := range ids {
			out[id] = true
		}
		return out, nil
	}
}
