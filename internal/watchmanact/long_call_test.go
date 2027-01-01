package watchmanact

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/watchmangoal"
)

// longCallEnv is stallEnv with a goal and its chat over the session's target
// and a session at work: what its log shows is activity.
type longCallEnv struct {
	*stallEnv
	conv     int64
	activity watchmangoal.Activity
}

func newLongCallEnv(t *testing.T, chat bool) *longCallEnv {
	t.Helper()
	e := &longCallEnv{stallEnv: newStallEnv(t), activity: watchmangoal.Activity{Known: true}}
	e.exec(`INSERT INTO watchman_goals (target_id, goal, updated_at, updated_by) VALUES (?, 'Ship it', ?, 'owner_ui')`,
		e.target, stallT0.Format(time.RFC3339))
	if chat {
		e.openChat()
	}
	e.state("working", stallT0)
	e.restart()
	return e
}

func (e *longCallEnv) exec(q string, args ...any) {
	e.t.Helper()
	_, err := e.db.Exec(q, args...)
	e.must(err)
}

func (e *longCallEnv) openChat() {
	e.t.Helper()
	e.must(e.db.WithTx(func(tx *sql.Tx) (err error) {
		e.conv, err = watchmangoal.ConversationFor(tx, e.target)
		return err
	}))
}

// restart is a new daemon over the same database: nothing in memory is left.
func (e *longCallEnv) restart() {
	e.twin = e.newTwin()
	e.twin.d.Activity = func(_ context.Context, id int64) watchmangoal.Activity {
		if id != e.session {
			return watchmangoal.Activity{}
		}
		return e.activity
	}
}

// run opens a test run's call at `at`; the zero time ends the call.
func (e *longCallEnv) run(at time.Time) {
	e.activity = watchmangoal.Activity{Known: true}
	if !at.IsZero() {
		e.activity.Text, e.activity.Tool, e.activity.Since = "Running go test ./...", "Bash", at
	}
}

// cards are the chat's restart cards, oldest first.
func (e *longCallEnv) cards() []db.AgentAction {
	e.t.Helper()
	rows, err := e.db.ListAgentActions(db.AgentActionFilter{})
	e.must(err)
	return rows
}

func (e *longCallEnv) count(q string) int {
	e.t.Helper()
	var n int
	e.must(e.db.QueryRow(q).Scan(&n))
	return n
}

// TestStallWatch_LongCallFilesOneCard: no check-in runs here at all; the
// question comes from the stall watch's tick, once per call.
func TestStallWatch_LongCallFilesOneCard(t *testing.T) {
	e := newLongCallEnv(t, true)
	e.run(stallT0)
	e.check(stallT0.Add(watchmangoal.LongCallAfter - time.Second))
	require.Empty(t, e.cards(), "under 2 h")

	e.check(stallT0.Add(130 * time.Minute))
	cards := e.cards()
	require.Len(t, cards, 1)
	c := cards[0]
	want := fmt.Sprintf("#%d: tests run 2 h 10 min. Restart?", e.session)
	assert.Equal(t, []any{"restart_session", "pending", "ask", "watchman", e.conv, db.WatchmanGoalContextType, fmt.Sprint(e.target), want},
		[]any{c.Tool, c.Status, c.TrustAtCreate, c.Surface, c.ConversationID, c.ContextType, c.ContextID, c.Reason})
	assert.NotEmpty(t, c.TurnID, "a card of the empty turn is hidden by the chat's decision lines")
	assert.NotContains(t, c.ArgsJSON, "go test", "never the command")
	var args struct {
		SessionID int64     `json:"session_id"`
		Reason    string    `json:"reason"`
		Started   time.Time `json:"long_call_started_at"`
	}
	require.NoError(t, json.Unmarshal([]byte(c.ArgsJSON), &args))
	assert.Equal(t, e.session, args.SessionID)
	assert.Equal(t, want, args.Reason)
	assert.True(t, args.Started.Equal(stallT0))

	e.check(stallT0.Add(131 * time.Minute))
	e.restart()
	e.check(stallT0.Add(5 * time.Hour))
	require.Len(t, e.cards(), 1, "the next pass and a restarted daemon ask nothing more")
	assert.Zero(t, len(e.port.delivered()), "a working session is not pinged")
}

func TestLongCallCard_ClosesWhenTheCallEnds(t *testing.T) {
	e := newLongCallEnv(t, true)
	e.run(stallT0)
	e.check(stallT0.Add(2 * time.Hour))
	ended := stallT0.Add(150 * time.Minute)
	e.run(time.Time{})
	e.check(ended)
	c := e.cards()[0]
	assert.Equal(t, "failed", c.Status)
	assert.Equal(t, "the call ended at "+ended.Local().Format("15:04")+", nothing to restart", c.Error)
}

// The agent exited with its call: that ends the call too.
func TestLongCallCard_ClosesWhenTheRunExits(t *testing.T) {
	e := newLongCallEnv(t, true)
	e.run(stallT0)
	e.check(stallT0.Add(2 * time.Hour))
	e.port.live[e.session] = false
	e.check(stallT0.Add(3 * time.Hour))
	assert.Equal(t, "failed", e.cards()[0].Status)
}

// A host or a log that cannot be read files nothing and closes nothing.
func TestLongCallCard_UnreadableNeitherFilesNorCloses(t *testing.T) {
	e := newLongCallEnv(t, true)
	e.run(stallT0)
	open := e.activity
	e.activity = watchmangoal.Activity{}
	e.check(stallT0.Add(2 * time.Hour))
	require.Empty(t, e.cards())
	e.activity = open
	e.check(stallT0.Add(2 * time.Hour))
	require.Len(t, e.cards(), 1)
	e.activity = watchmangoal.Activity{}
	e.check(stallT0.Add(3 * time.Hour))
	assert.Equal(t, "pending", e.cards()[0].Status, "the log is not read")
	e.activity = open
	e.port.liveErr = errors.New("no host")
	e.check(stallT0.Add(3 * time.Hour))
	assert.Equal(t, "pending", e.cards()[0].Status, "the host is not read")
}

// A call at a permission prompt waits for the owner: it does not run.
func TestLongCallCard_NotAtAPermissionPrompt(t *testing.T) {
	e := newLongCallEnv(t, true)
	e.run(stallT0)
	e.state("approval", stallT0)
	e.check(stallT0.Add(3 * time.Hour))
	assert.Empty(t, e.cards())
}

// TestLongCallCard_IsNoStallItem: the stall journal and the goal's session
// line do not know of the call.
func TestLongCallCard_IsNoStallItem(t *testing.T) {
	e := newLongCallEnv(t, true)
	e.run(stallT0)
	e.check(stallT0.Add(2 * time.Hour))
	require.Len(t, e.cards(), 1)
	assert.Empty(t, e.stallItems())
	assert.Zero(t, e.count(`SELECT COUNT(*) FROM watchman_items`))
	assert.Nil(t, e.row(), "no stall row")
	p, err := watchmangoal.LoadProgress(t.Context(), e.db, e.wb, e.session, stallT0.Add(2*time.Hour),
		func(context.Context, int64) watchmangoal.Activity { return e.activity })
	require.NoError(t, err)
	for _, it := range p.Items {
		assert.False(t, it.Stalled)
	}
}

func TestLongCallCard_SessionDeletedClosesTheCard(t *testing.T) {
	e := newLongCallEnv(t, true)
	e.run(stallT0)
	e.check(stallT0.Add(2 * time.Hour))
	e.exec(`DELETE FROM terminal_sessions WHERE id = ?`, e.session)
	require.Zero(t, e.count(`SELECT COUNT(*) FROM watchman_long_calls`), "gone by cascade")
	e.check(stallT0.Add(121 * time.Minute))
	c := e.cards()[0]
	assert.Equal(t, "failed", c.Status)
	assert.Equal(t, fmt.Sprintf("session #%d is gone, nothing to restart", e.session), c.Error)
}

func TestLongCallCard_GoalWithoutAChatWaits(t *testing.T) {
	e := newLongCallEnv(t, false)
	e.run(stallT0)
	e.check(stallT0.Add(2 * time.Hour))
	assert.Empty(t, e.cards())
	assert.Zero(t, e.count(`SELECT (SELECT COUNT(*) FROM watchman_long_calls) + (SELECT COUNT(*) FROM chat_conversations)`), "no row, no chat opened")
	e.openChat()
	e.check(stallT0.Add(121 * time.Minute))
	assert.Len(t, e.cards(), 1)
}

func TestStallWatch_SecondLongCallOfASessionGetsItsCard(t *testing.T) {
	e := newLongCallEnv(t, true)
	e.run(stallT0)
	e.check(stallT0.Add(2 * time.Hour))
	e.run(time.Time{})
	e.check(stallT0.Add(150 * time.Minute))
	require.Equal(t, 1, e.count(`SELECT COUNT(*) FROM watchman_long_calls`), "the first call's row stays")

	second := stallT0.Add(3 * time.Hour)
	e.run(second)
	e.check(second.Add(time.Hour))
	require.Len(t, e.cards(), 1)
	e.check(second.Add(2 * time.Hour))
	cards := e.cards()
	require.Len(t, cards, 2)
	assert.Equal(t, "failed", cards[0].Status)
	assert.Equal(t, "pending", cards[1].Status)
	carded, err := e.db.WatchmanLongCallCarded(e.session)
	require.NoError(t, err)
	assert.True(t, carded.Equal(second))
}

func TestStallWatch_CardedCallIsSkippedWithoutAnError(t *testing.T) {
	e := newLongCallEnv(t, true)
	e.run(stallT0)
	now := stallT0.Add(2 * time.Hour)
	out := captureLog(t)
	e.check(now)
	e.check(now.Add(time.Minute))
	require.Len(t, e.cards(), 1)

	// The other pass read the session before the first one wrote: its own
	// read of the row is behind it, the write is not.
	e.exec(`DELETE FROM watchman_long_calls`)
	e.exec(`DELETE FROM agent_actions`)
	sessions, err := e.db.WatchmanArmedSessions()
	require.NoError(t, err)
	e.exec(`CREATE TRIGGER other_pass AFTER INSERT ON agent_actions BEGIN
		INSERT INTO watchman_long_calls (session_id, call_started_at, card_at) VALUES (` +
		fmt.Sprintf("%d, '%s', 'x'", e.session, db.WatchmanLongCallTime(stallT0)) + `); END`)
	require.ErrorIs(t, e.twin.askLongCall(t.Context(), sessions[0], e.activity, now), errLongCallCarded)
	assert.Empty(t, e.cards(), "the loser's card rolled back")
	e.check(now)
	assert.Empty(t, out.String(), "a loser is no failure")
}

// The session is taken back between the pass's read and its write.
func TestLongCallCard_TakenBackMeanwhileAsksNothing(t *testing.T) {
	e := newLongCallEnv(t, true)
	e.run(stallT0)
	sessions, err := e.db.WatchmanArmedSessions()
	require.NoError(t, err)
	e.exec(`DELETE FROM watchman_arming`)
	require.ErrorIs(t, e.twin.askLongCall(t.Context(), sessions[0], e.activity, stallT0.Add(2*time.Hour)), errLongCallReleased)
	assert.Empty(t, e.cards())
}

func TestLongCallCard_InsertFailsLeavesNoRow(t *testing.T) {
	e := newLongCallEnv(t, true)
	e.run(stallT0)
	out := captureLog(t)
	e.exec(`CREATE TRIGGER no_cards BEFORE INSERT ON agent_actions BEGIN SELECT RAISE(ABORT, 'disk'); END`)
	e.check(stallT0.Add(2 * time.Hour))
	assert.Zero(t, e.count(`SELECT COUNT(*) FROM watchman_long_calls`))
	assert.Contains(t, out.String(), "watchman long call: session")
	e.exec(`DROP TRIGGER no_cards`)
	e.check(stallT0.Add(121 * time.Minute))
	assert.Len(t, e.cards(), 1)
}

// A replacement whose start failed is a session row the host runs nothing of,
// covered by the armed target: the watch asks, pings and parks nothing for it.
func TestStallWatch_FailedReplacementUnderAnArmedTargetIsQuiet(t *testing.T) {
	e := newLongCallEnv(t, true)
	e.must(e.db.UpsertWatchmanArming(db.WatchmanArming{Scope: "target", RefID: e.target, ArmedAt: stallT0, ArmedBy: "cli"}))
	res, err := e.db.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path, target_id, agent_failed_at)
		VALUES (?, 'claude', 'Replacement', '/tmp/acme', ?, ?)`, e.wb, e.target, db.AgentStateStamp(stallT0))
	e.must(err)
	id, err := res.LastInsertId()
	e.must(err)
	armed, err := e.db.WatchmanSessionArmed(id)
	e.must(err)
	require.True(t, armed)
	out := captureLog(t)
	e.check(stallT0.Add(6 * time.Hour))
	assert.Empty(t, e.port.delivered())
	assert.Empty(t, e.cards())
	assert.Zero(t, e.count(`SELECT (SELECT COUNT(*) FROM watchman_items) + (SELECT COUNT(*) FROM watchman_stalls)`))
	assert.Empty(t, out.String())
}

// parallel opens calls ids, all begun at `at`; the last is the current one.
func (e *longCallEnv) parallel(at time.Time, ids ...string) {
	e.run(at)
	last := len(ids) - 1
	e.activity.CallID = ids[last]
	for _, id := range ids[:last] {
		e.activity.Others = append(e.activity.Others, watchmangoal.OpenCall{ID: id, Since: at})
	}
}

func (e *longCallEnv) waiting() int {
	e.t.Helper()
	return e.count(`SELECT COUNT(*) FROM agent_actions WHERE ` + db.AwaitingOwnerClause())
}

// TestLongCallCard_EndedCallWaitsOnNobody: the closed card is no approval of
// the owner's any more and stays readable in the chat.
func TestLongCallCard_EndedCallWaitsOnNobody(t *testing.T) {
	e := newLongCallEnv(t, true)
	e.run(stallT0)
	e.check(stallT0.Add(2 * time.Hour))
	require.Equal(t, 1, e.waiting())
	e.run(time.Time{})
	e.check(stallT0.Add(3 * time.Hour))
	assert.Zero(t, e.waiting())
	cards := e.cards()
	require.Len(t, cards, 1)
	assert.Contains(t, cards[0].Error, "the call ended at")
}

// TestLongCallCard_NamesOneOfParallelCalls: calls of one reply share their
// start, so the card names its call by id. Its end closes the card though a
// sibling runs, and the sibling is asked about on its own.
func TestLongCallCard_NamesOneOfParallelCalls(t *testing.T) {
	e := newLongCallEnv(t, true)
	e.parallel(stallT0, "toolu_a", "toolu_b")
	e.check(stallT0.Add(2 * time.Hour))
	cards := e.cards()
	require.Len(t, cards, 1)
	assert.Contains(t, cards[0].ArgsJSON, `"long_call_id":"toolu_b"`)

	e.parallel(stallT0, "toolu_b", "toolu_c")
	e.check(stallT0.Add(121 * time.Minute))
	require.Len(t, e.cards(), 1)
	assert.Equal(t, "pending", e.cards()[0].Status, "still open beside a newer call")

	e.parallel(stallT0, "toolu_a")
	e.check(stallT0.Add(122 * time.Minute))
	cards = e.cards()
	require.Len(t, cards, 2)
	assert.Equal(t, "failed", cards[0].Status)
	assert.Contains(t, cards[0].Error, "the call ended at")
	assert.Equal(t, "pending", cards[1].Status)
	assert.Contains(t, cards[1].ArgsJSON, `"long_call_id":"toolu_a"`)
}

// TestLongCallCard_TakeBackClosesTheCard: the owner took the session back, so
// Watchman asks nothing about it; handed over again, the call is asked about
// again. An arming that cannot be read closes nothing.
func TestLongCallCard_TakeBackClosesTheCard(t *testing.T) {
	e := newLongCallEnv(t, true)
	e.run(stallT0)
	e.check(stallT0.Add(2 * time.Hour))
	require.Len(t, e.cards(), 1)

	card, err := e.db.PendingLongCallCards()
	require.NoError(t, err)
	require.Len(t, card, 1)
	open := func(int64) openCall { return openCall{known: true, Activity: e.activity} }
	e.exec(`ALTER TABLE watchman_arming RENAME TO arming_away`)
	closeErr := e.twin.closeLongCall(t.Context(), card[0], open)
	e.exec(`ALTER TABLE arming_away RENAME TO watchman_arming`)
	require.Error(t, closeErr)
	require.Equal(t, "pending", e.cards()[0].Status)

	e.exec(`DELETE FROM watchman_arming`)
	e.check(stallT0.Add(121 * time.Minute))
	c := e.cards()[0]
	assert.Equal(t, "failed", c.Status)
	assert.Equal(t, fmt.Sprintf("you took session #%d back, Watchman no longer asks about it", e.session), c.Error)
	assert.Zero(t, e.waiting())
	assert.Zero(t, e.count(`SELECT COUNT(*) FROM watchman_long_calls`))

	e.must(e.db.UpsertWatchmanArming(db.WatchmanArming{Scope: "session", RefID: e.session, ArmedAt: stallT0, ArmedBy: "cli"}))
	e.check(stallT0.Add(122 * time.Minute))
	cards := e.cards()
	require.Len(t, cards, 2)
	assert.Equal(t, "pending", cards[1].Status)
}

// TestLongCallCard_MovedToAnotherGoalMeanwhile: the session changes its target
// between the pass's read of the goal and its write: nothing is filed, and the
// next pass asks in the new goal's chat.
func TestLongCallCard_MovedToAnotherGoalMeanwhile(t *testing.T) {
	e := newLongCallEnv(t, true)
	e.run(stallT0)
	res, err := e.db.Exec(`INSERT INTO targets (text, level, custom_label, period_start, period_end, source_type, project_id)
		VALUES ('Another goal', 'custom', 'project', '2026-11-21', '2026-11-21', 'chat', ?)`, e.wb)
	require.NoError(t, err)
	other, err := res.LastInsertId()
	require.NoError(t, err)
	e.exec(`INSERT INTO watchman_goals (target_id, goal, updated_at, updated_by) VALUES (?, 'Other', ?, 'owner_ui')`,
		other, stallT0.Format(time.RFC3339))
	var otherConv int64
	e.must(e.db.WithTx(func(tx *sql.Tx) (err error) {
		otherConv, err = watchmangoal.ConversationFor(tx, other)
		return err
	}))
	sessions, err := e.db.WatchmanArmedSessions()
	require.NoError(t, err)
	e.exec(`UPDATE terminal_sessions SET target_id = ? WHERE id = ?`, other, e.session)
	now := stallT0.Add(2 * time.Hour)
	require.ErrorIs(t, e.twin.askLongCall(t.Context(), sessions[0], e.activity, now), errLongCallMoved)
	assert.Empty(t, e.cards())
	assert.Zero(t, e.count(`SELECT COUNT(*) FROM watchman_long_calls`))

	e.check(now)
	cards := e.cards()
	require.Len(t, cards, 1)
	assert.Equal(t, otherConv, cards[0].ConversationID)
	assert.Equal(t, fmt.Sprint(other), cards[0].ContextID)
}

// TestLongCallCard_DeletedMeanwhile: a delete of the session was asked for
// between the pass's read and its write: nothing is filed.
func TestLongCallCard_DeletedMeanwhile(t *testing.T) {
	e := newLongCallEnv(t, true)
	e.run(stallT0)
	sessions, err := e.db.WatchmanArmedSessions()
	require.NoError(t, err)
	e.exec(`UPDATE terminal_sessions SET delete_requested_at = '2026-11-21T12:00:00Z' WHERE id = ?`, e.session)
	require.ErrorIs(t, e.twin.askLongCall(t.Context(), sessions[0], e.activity, stallT0.Add(2*time.Hour)), errLongCallReleased)
	assert.Empty(t, e.cards())
	assert.Zero(t, e.count(`SELECT COUNT(*) FROM watchman_long_calls`))
}

// A yes that could not be checked deletes the call's row (restart_session):
// the next pass asks again.
func TestLongCallCard_AskedAgainOnceItsRowIsGone(t *testing.T) {
	e := newLongCallEnv(t, true)
	e.run(stallT0)
	e.check(stallT0.Add(2 * time.Hour))
	e.exec(`UPDATE agent_actions SET status = 'failed', dismissed_at = 'x'`)
	e.check(stallT0.Add(121 * time.Minute))
	require.Len(t, e.cards(), 1)
	e.exec(`DELETE FROM watchman_long_calls`)
	e.check(stallT0.Add(122 * time.Minute))
	require.Len(t, e.cards(), 2)
	assert.Equal(t, "pending", e.cards()[1].Status)
}

// A call the run before left open in the log is not this run's.
func TestStallWatch_CallOfAnEarlierRunIsNotOpen(t *testing.T) {
	e := newLongCallEnv(t, true)
	e.run(e.port.startedAt.Add(-time.Minute))
	e.check(stallT0.Add(3 * time.Hour))
	assert.Empty(t, e.cards())
}

// TestLongCallCard_CloseTellsNeedsApproval: the pass's close of a long-call
// card is an approval write outside the registry (db.SettleAgentActionsTx), so
// each path that closes one fires the approval hook once, after the commit; a
// close that closed nothing fires none.
func TestLongCallCard_CloseTellsNeedsApproval(t *testing.T) {
	for name, tc := range map[string]struct {
		before func(e *longCallEnv)
		closed bool
	}{
		"the call ended":      {func(e *longCallEnv) { e.run(time.Time{}) }, true},
		"the session is gone": {func(e *longCallEnv) { e.exec(`DELETE FROM terminal_sessions WHERE id = ?`, e.session) }, true},
		"taken back":          {func(e *longCallEnv) { e.exec(`DELETE FROM watchman_arming`) }, true},
		"the owner's answer came first": {func(e *longCallEnv) {
			e.run(time.Time{})
			e.exec(`UPDATE agent_actions SET status = 'approved'`)
		}, false},
		"the close rolled back": {func(e *longCallEnv) {
			e.exec(`DELETE FROM watchman_arming`)
			e.exec(`CREATE TRIGGER keep_call BEFORE DELETE ON watchman_long_calls BEGIN SELECT RAISE(ABORT, 'disk'); END`)
		}, false},
	} {
		t.Run(name, func(t *testing.T) {
			e := newLongCallEnv(t, true)
			e.run(stallT0)
			e.check(stallT0.Add(2 * time.Hour))
			cards, err := e.db.PendingLongCallCards()
			require.NoError(t, err)
			require.Len(t, cards, 1)

			heard := e.hear(t)
			tc.before(e)
			// The card as the pass read it, before the owner's answer.
			open := func(id int64) openCall { return e.twin.openCall(t.Context(), id) }
			err = e.twin.closeLongCall(t.Context(), cards[0], open)
			assert.Equal(t, name == "the close rolled back", err != nil, "%v", err)

			if tc.closed {
				assert.Equal(t, []string{db.ActionRef(cards[0].ActionID) + " failed"}, *heard)
			} else {
				assert.Empty(t, *heard)
				assert.NotEqual(t, "failed", e.cards()[0].Status)
			}
		})
	}
}

// hear sets the approval hook and returns what it heard: each ref with the
// status its row has at that moment.
func (e *longCallEnv) hear(t *testing.T) *[]string {
	t.Helper()
	heard := new([]string)
	e.db.SetApprovalHook(func(ref string) {
		// The one connection is free only once the transaction ended; a read
		// inside it would hang the test.
		if !assert.Zero(t, e.db.Stats().InUse, "the hook ran inside the transaction") {
			return
		}
		status := "no row"
		for _, c := range e.cards() {
			if db.ActionRef(c.ID) == ref {
				status = c.Status
			}
		}
		*heard = append(*heard, ref+" "+status)
	})
	t.Cleanup(func() { e.db.SetApprovalHook(nil) })
	return heard
}

// TestLongCallCard_FilingTellsNeedsApproval: the pass files the card with
// db.InsertAgentAction outside the registry, so a filed card fires the
// approval hook once, after the commit; a pass that files none fires none.
func TestLongCallCard_FilingTellsNeedsApproval(t *testing.T) {
	now := stallT0.Add(2 * time.Hour)
	for name, tc := range map[string]struct {
		noChat  bool
		before  func(e *longCallEnv) // after the pass read its sessions
		wantErr error
		filed   int
	}{
		"filed": {before: func(*longCallEnv) {}, filed: 1},
		"asked about already": {before: func(e *longCallEnv) {
			e.exec(`INSERT INTO watchman_long_calls (session_id, call_started_at, card_at) VALUES (?, ?, 'x')`,
				e.session, db.WatchmanLongCallTime(stallT0))
		}},
		"another pass was first": {before: func(e *longCallEnv) {
			e.exec(`CREATE TRIGGER other_pass AFTER INSERT ON agent_actions BEGIN
				INSERT INTO watchman_long_calls (session_id, call_started_at, card_at) VALUES (` +
				fmt.Sprintf("%d, '%s', 'x'", e.session, db.WatchmanLongCallTime(stallT0)) + `); END`)
		}, wantErr: errLongCallCarded},
		"taken back":            {before: func(e *longCallEnv) { e.exec(`DELETE FROM watchman_arming`) }, wantErr: errLongCallReleased},
		"moved out of the goal": {before: func(e *longCallEnv) { e.exec(`UPDATE terminal_sessions SET target_id = NULL`) }, wantErr: errLongCallMoved},
		"the goal has no chat":  {noChat: true, before: func(*longCallEnv) {}},
	} {
		t.Run(name, func(t *testing.T) {
			e := newLongCallEnv(t, !tc.noChat)
			e.run(stallT0)
			sessions, err := e.db.WatchmanArmedSessions()
			require.NoError(t, err)
			require.Len(t, sessions, 1)
			tc.before(e)
			heard := e.hear(t)

			require.ErrorIs(t, e.twin.askLongCall(t.Context(), sessions[0], e.activity, now), tc.wantErr)

			cards := e.cards()
			require.Len(t, cards, tc.filed)
			if tc.filed == 0 {
				assert.Empty(t, *heard)
				return
			}
			assert.Equal(t, []string{db.ActionRef(cards[0].ID) + " pending"}, *heard)
		})
	}
}

// The owner's yes landed first: the close leaves it alone.
func TestLongCallCard_AYesBeforeTheCloseStands(t *testing.T) {
	e := newLongCallEnv(t, true)
	e.run(stallT0)
	e.check(stallT0.Add(2 * time.Hour))
	cards, err := e.db.PendingLongCallCards()
	require.NoError(t, err)
	require.Len(t, cards, 1)
	e.exec(`UPDATE agent_actions SET status = 'approved'`)
	require.NoError(t, e.twin.closeLongCall(t.Context(), cards[0], func(int64) openCall { return openCall{known: true} }))
	assert.Equal(t, "approved", e.cards()[0].Status)
}
