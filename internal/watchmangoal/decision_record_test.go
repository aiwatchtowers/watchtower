package watchmangoal

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/tools"
)

// ownerSays stores text as the owner's message of turn and makes turn the
// chat's own (origin mac).
func (e *chatEnv) ownerSays(t *testing.T, turn, text string) {
	t.Helper()
	e.turn(t, turn, "user", text, "mac")
}

// turn stores a message of role and the turn it opened, from origin.
func (e *chatEnv) turn(t *testing.T, turn, role, text, origin string) {
	t.Helper()
	say(t, e.d, e.b.ConversationID, turn, role, text, 1)
	require.NoError(t, e.d.WithTx(func(tx *sql.Tx) error {
		var id int64
		if err := tx.QueryRow(`SELECT MAX(id) FROM chat_messages`).Scan(&id); err != nil {
			return err
		}
		return db.InsertOrchestratorTurnTx(tx, turn, e.b.ConversationID, id, db.OrchestratorTurnAccess{Origin: origin}, testNow)
	}))
	e.b.TurnID = turn
}

func decisionArgs(decision, quote string) map[string]any {
	return map[string]any{"decision": decision, "owner_quote": quote, "reason": "the owner decided it"}
}

// refusedDecision proposes a decision that must write nothing: no row, no
// card.
func (e *chatEnv) refusedDecision(t *testing.T, quote, want string) {
	t.Helper()
	rows := count(t, e.d, `SELECT COUNT(*) FROM session_decisions`)
	_, err := e.try(t, decisionRecordName, decisionArgs("keep task 8", quote))
	var verr *tools.ValidationError
	require.ErrorAs(t, err, &verr, quote)
	assert.Contains(t, verr.Msg, want)
	assert.Equal(t, rows, count(t, e.d, `SELECT COUNT(*) FROM session_decisions`))
	assert.Zero(t, count(t, e.d, `SELECT COUNT(*) FROM agent_actions WHERE status <> 'applied'`), "no card, no failed row")
}

// TestDecisionRecord_LiveSlackChat (LIVE-01): the decision is the model's
// wording, so a chat marked as built on Live Slack answers records none.
func TestDecisionRecord_LiveSlackChat(t *testing.T) {
	e := newActingChatEnv(t)
	const text = "keep task 8 for now"
	e.ownerSays(t, "t1", text)
	exec(t, e.d, `UPDATE chat_conversations SET live_slack_since = (SELECT MAX(id) + 1 FROM chat_messages) WHERE id = ?`, e.b.ConversationID)
	e.refusedDecision(t, text, "Live Slack")
}

func TestDecisionRecord_RefusedInACheckin(t *testing.T) {
	e := newActingChatEnv(t)
	const text = "keep task 8 for now"
	e.turn(t, "checkin", "user", text, checkinOrigin)
	e.refusedDecision(t, text, "owner's own turn")
	e.ownerSays(t, "mac", text)
	e.b.Unattended, e.b.TurnRunning = true, func() error { return nil }
	e.refusedDecision(t, text, "owner's own turn")
	e.b.Unattended, e.b.TurnRunning = false, nil

	// The owner's rerun of a check-in: its message is the trigger, which the
	// owner did not write. A note of Watchman's is none either.
	e.turn(t, "rerun", "user", text, "mac")
	exec(t, e.d, `UPDATE chat_messages SET client_key = ? WHERE turn_id = 'rerun'`, db.CheckinTriggerKey(e.target, testNow))
	e.refusedDecision(t, text, "owner's own turn")
	e.turn(t, "reply", "assistant", text, "mac")
	e.refusedDecision(t, text, "owner's own turn")
	e.b.TurnID = "unknown"
	e.refusedDecision(t, text, "owner's own turn")
}

func TestDecisionRecord_SameDecisionOnce(t *testing.T) {
	e := newActingChatEnv(t)
	const text = "keep task 8 for now"
	e.ownerSays(t, "t1", text)
	// A session's own row with the same text is another row, also when its
	// session is gone.
	sessionRow, _, err := e.d.InsertSessionDecision(context.Background(), db.SessionDecisionInsert{WorkbenchID: e.wb, SessionID: e.session,
		TargetID: sql.NullInt64{Int64: e.target, Valid: true}, DecidedBy: "owner", Decision: text, Why: "asked"})
	require.NoError(t, err)
	exec(t, e.d, `UPDATE session_decisions SET session_id = NULL WHERE id = ?`, sessionRow)

	first := e.acted(t, decisionRecordName, decisionArgs(text, text))
	assert.NotEqualValues(t, sessionRow, first["decision_id"])
	// The turn was killed after the write; its rerun and a later turn say it
	// again, in other case and spacing.
	e.ownerSays(t, "t2", "KEEP task 8 for now")
	again := e.acted(t, decisionRecordName, decisionArgs("  Keep  TASK 8 for\tnow", text))
	assert.Equal(t, first["decision_id"], again["decision_id"])
	assert.Equal(t, true, again["already_recorded"])
	assert.Equal(t, text, again["decision"], "as first written")
	assert.Equal(t, 2, count(t, e.d, `SELECT COUNT(*) FROM session_decisions`))

	// Another goal keeps its own row.
	id, created, err := e.d.RecordOwnerChatDecision(context.Background(), e.wb, newTarget(t, e.d, e.wb, 0), text, text)
	require.NoError(t, err)
	assert.True(t, created)
	assert.NotEqualValues(t, first["decision_id"], id)
}

// TestDecisionRecord_SameDecisionAtOnce: two connections record one decision
// at the same moment: one row, and both get its id.
func TestDecisionRecord_SameDecisionAtOnce(t *testing.T) {
	path := filepath.Join(t.TempDir(), "watchtower.db")
	open := func() *db.DB {
		d, err := db.Open(path)
		require.NoError(t, err)
		t.Cleanup(func() { _ = d.Close() })
		return d
	}
	one, two := open(), open()
	wb, err := one.CreateWorkbench("acme", t.TempDir())
	require.NoError(t, err)
	target := newTarget(t, one, wb, 0)
	var ids [8]int64
	var created [8]bool
	var errs [8]error
	var wg sync.WaitGroup
	for i := range ids {
		wg.Go(func() {
			d := []*db.DB{one, two}[i%2]
			ids[i], created[i], errs[i] = d.RecordOwnerChatDecision(context.Background(), wb, target, "keep task 8", "keep task 8")
		})
	}
	wg.Wait()
	made := 0
	for i := range ids {
		require.NoError(t, errs[i])
		assert.Equal(t, ids[0], ids[i])
		if created[i] {
			made++
		}
	}
	assert.Equal(t, 1, made)
	assert.Equal(t, 1, count(t, one, `SELECT COUNT(*) FROM session_decisions`))
}

// TestDecisionRecord_FailedWriteIsNotShown: a write that failed counts
// nowhere, and its row says so without the database's own words.
func TestDecisionRecord_FailedWriteIsNotShown(t *testing.T) {
	e := newActingChatEnv(t)
	e.ownerSays(t, "t1", "keep task 8 for now")
	refuse(t, e.d, "INSERT", "session_decisions")
	rc, err := e.try(t, decisionRecordName, decisionArgs("keep task 8", "keep task 8 for now"))
	require.NoError(t, err)
	assert.Equal(t, "failed", rc.Status)
	assert.Equal(t, "the decision was not recorded", rc.Error)
	p := progress(t, e.d, e.wb, e.session, time.Now())
	assert.Zero(t, p.Decisions)
	assert.Empty(t, p.Timeline)
	_, _, data := composed(t, e.d, e.b.ConversationID, "t2", "Hi", true)
	assert.Empty(t, data.OwnerDecisions)
}

// TestDecisionRecord_TargetGone: a card approved after its target was deleted
// writes nothing.
func TestDecisionRecord_TargetGone(t *testing.T) {
	e := newChatEnv(t)
	e.ownerSays(t, "t1", "keep task 8 for now")
	id := e.propose(t, decisionRecordName, decisionArgs("keep task 8", "keep task 8 for now"))
	assert.Zero(t, count(t, e.d, `SELECT COUNT(*) FROM session_decisions`), "a card writes nothing before Approve")
	require.NoError(t, e.d.DeleteTarget(int(e.target)))
	row := e.decide(t, id)
	assert.Equal(t, "failed", row.Status)
	assert.Contains(t, row.Error, "deleted")
	_, _, err := e.d.RecordOwnerChatDecision(context.Background(), e.wb, e.target, "keep task 8", "")
	require.ErrorIs(t, err, db.ErrOwnerDecisionTarget)
	assert.Zero(t, count(t, e.d, `SELECT COUNT(*) FROM session_decisions`))
}

func TestDecisionRecord_Validates(t *testing.T) {
	e := newActingChatEnv(t)
	long := strings.TrimSpace(strings.Repeat("word ", 61))
	e.ownerSays(t, "t1", long)
	for want, args := range map[string]map[string]any{
		"the decision is empty":       decisionArgs(" \n ", long[:20]),
		"the decision has 304":        decisionArgs(long, long[:19]),
		"the owner_quote is empty":    decisionArgs("keep task 8", " \n "),
		"control or invisible charac": decisionArgs("keep\u202e task 8", long[:19]),
	} {
		_, err := e.try(t, decisionRecordName, args)
		require.ErrorContains(t, err, want)
	}
	assert.Zero(t, count(t, e.d, `SELECT COUNT(*) FROM session_decisions`))
}

func TestWatchmanData_OwnerDecisions(t *testing.T) {
	e := newActingChatEnv(t)
	record := func(target int64, decision string) {
		t.Helper()
		_, created, err := e.d.RecordOwnerChatDecision(context.Background(), e.wb, target, decision, "said so")
		require.NoError(t, err)
		require.True(t, created)
	}
	for n := range maxOwnerDecisions + 1 {
		record(e.target, fmt.Sprintf("decision %d", n))
	}
	record(e.target, strings.Repeat("ж", 300))
	exec(t, e.d, `UPDATE session_decisions SET created_at = '2026-12-10T08:00:00Z'`)
	_, _, err := e.d.InsertSessionDecision(context.Background(), db.SessionDecisionInsert{WorkbenchID: e.wb, SessionID: e.session,
		TargetID: sql.NullInt64{Int64: e.target, Valid: true}, DecidedBy: "owner", Decision: "the session's own"})
	require.NoError(t, err)
	record(newTarget(t, e.d, e.wb, 0), "another goal's")

	_, prompt, data := composed(t, e.d, e.b.ConversationID, "t2", "Hi", true)
	require.Len(t, data.OwnerDecisions, 50)
	assert.Equal(t, strings.Repeat("ж", 200), data.OwnerDecisions[0].Decision)
	for i, d := range data.OwnerDecisions[1:] {
		assert.Equal(t, fmt.Sprintf("decision %d", maxOwnerDecisions-i), d.Decision, "newest first")
		assert.True(t, utc("2026-12-10T08:00:00Z").Equal(d.At))
	}
	assert.NotContains(t, prompt, "the session's own")
	assert.NotContains(t, prompt, "another goal's")

	empty := newActingChatEnv(t)
	_, prompt, _ = composed(t, empty.d, empty.b.ConversationID, "t1", "Hi", true)
	assert.Contains(t, prompt, `"owner_decisions":[]`)
}

// TestWatchmanPrompt_DecisionRule: the rule is in the one system prompt both
// providers get, and only where the tool is mounted.
func TestWatchmanPrompt_DecisionRule(t *testing.T) {
	e := newActingChatEnv(t)
	const rule = "When the owner decides something about the work, record it. " +
		"Do not record a decision that `owner_decisions` already holds, in any wording."
	with, _, _ := composed(t, e.d, e.b.ConversationID, "t1", "Hi", true)
	assert.Contains(t, with, rule)
	assert.Contains(t, with, decisionRecordName+": a decision the owner made in the message you answer now, "+
		"with the owner's whole message, or one whole card answer, copied exactly.")
	without, _, _ := composed(t, e.d, e.b.ConversationID, "t1", "Hi", false)
	assert.NotContains(t, without, rule)
}

// recordAt records a decision on target as of at.
func recordAt(t *testing.T, d *db.DB, wb, target int64, decision, at string) {
	t.Helper()
	id, _, err := d.RecordOwnerChatDecision(context.Background(), wb, target, decision, "said so")
	require.NoError(t, err)
	exec(t, d, `UPDATE session_decisions SET created_at = ? WHERE id = ?`, at, id)
}

func TestProgress_OwnerChatDecisionIsInTodaysTimeline(t *testing.T) {
	d, wb := board(t)
	root := newTarget(t, d, wb, 0)
	s := newSession(t, d, wb, "claude", root)
	recordAt(t, d, wb, root, "do all tasks, keep task 8", "2026-12-10T08:00:00Z")
	recordAt(t, d, wb, root, "yesterday's", "2026-12-08T08:00:00Z")
	want := []TimelineEvent{{At: utc("2026-12-10T08:00:00Z"), Kind: "watchman", Text: "You: do all tasks, keep task 8"}}
	p := progress(t, d, wb, s, testNow)
	assert.Equal(t, want, p.Timeline)
	assert.Equal(t, 2, p.Decisions)

	_, created, err := d.RecordOwnerChatDecision(context.Background(), wb, root, "Do all tasks, keep task 8", "said so")
	require.NoError(t, err)
	assert.False(t, created)
	p = progress(t, d, wb, s, testNow)
	assert.Equal(t, want, p.Timeline)
	assert.Equal(t, 2, p.Decisions)
	raw, err := json.Marshal(p.Timeline)
	require.NoError(t, err)
	assert.Contains(t, string(raw), `"ref":""`)
}

func TestProgress_CountsOwnerChatDecisions(t *testing.T) {
	d, wb := board(t)
	root := newTarget(t, d, wb, 0)
	s := newSession(t, d, wb, "claude", root)
	sub := moves(t, d, wb, root, "task")
	dismissed := moves(t, d, wb, root, "gone", step{"dismissed", "2026-12-08T08:00:00Z"})
	at := "2026-12-08T09:00:00Z"
	newItem(t, d, wb, s, "ask", "answered", "", "a", at)
	for _, target := range []int64{root, sub, dismissed, newTarget(t, d, wb, 0)} {
		recordAt(t, d, wb, target, "keep task 8", at)
	}
	// A session's record is the session's journal, not this count, with the
	// session and without it.
	for _, text := range []string{"live", "orphan"} {
		_, _, err := d.InsertSessionDecision(context.Background(), db.SessionDecisionInsert{WorkbenchID: wb, SessionID: s,
			TargetID: sql.NullInt64{Int64: root, Valid: true}, DecidedBy: "owner", Decision: text})
		require.NoError(t, err)
	}
	exec(t, d, `UPDATE session_decisions SET session_id = NULL WHERE decision = 'orphan'`)
	p := progress(t, d, wb, s, testNow)
	assert.Equal(t, 3, p.Decisions, "one of Watchman's, the goal's and its task's")
	assert.Zero(t, p.Corrections)
	assert.Zero(t, progress(t, d, wb, newSession(t, d, wb, "claude", 0), testNow).Decisions, "a session without a target")
}
