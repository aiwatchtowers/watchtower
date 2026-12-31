package chatengine

import (
	"encoding/json"
	"fmt"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
)

// addLine queues a message row and an applied card that names it.
func addLine(t *testing.T, d *db.DB, conv int64, tool, surface string) (message int64) {
	t.Helper()
	wb, err := d.CreateWorkbench("acme", t.TempDir())
	require.NoError(t, err)
	message, err = d.InsertSessionMessage(t.Context(), db.SessionMessage{WorkbenchID: wb, Kind: "message", Text: "run the tests"})
	require.NoError(t, err)
	mustExec(t, d, `INSERT INTO agent_actions (tool, args_json, surface, conversation_id, turn_id, status, result_json)
		VALUES (?, '{"session_id":12,"text":"run the tests"}', ?, ?, 't1', 'applied', ?)`, tool, surface, conv,
		fmt.Sprintf(`{"session_id":12,"message_id":%d,"state":"queued"}`, message))
	return message
}

// newGoalChat is a Watchman goal's chat: the only kind whose turns queue
// lines to agents.
func newGoalChat(t *testing.T, d *db.DB) int64 {
	t.Helper()
	mustExec(t, d, `INSERT INTO chat_conversations (title, context_type, context_id, created_at, updated_at) VALUES ('', ?, '7', 1, 1)`,
		db.WatchmanGoalContextType)
	var id int64
	require.NoError(t, d.QueryRow(`SELECT MAX(id) FROM chat_conversations`).Scan(&id))
	return id
}

// goalProposal is the goal chat's one proposal.
func goalProposal(t *testing.T, d *db.DB, conv int64) TuneProposal {
	t.Helper()
	f, err := ReadTuneFeed(t.Context(), d, conv, 20, time.Now())
	require.NoError(t, err)
	require.Len(t, f.Proposals, 1)
	return f.Proposals[0]
}

// TestAgentLineCard_ShowsTheLineState: the card of a line to an agent says
// what became of the line, in the goal chat, in a feed and in the approval part; no other
// tool's card does, and one whose message row is gone keeps its status word.
func TestAgentLineCard_ShowsTheLineState(t *testing.T) {
	d := openDB(t)
	conv := newConversation(t, d)
	addTurnAnswer(t, d, conv)
	id := addLine(t, d, conv, agentLineTool, "watchman")
	// The chat the lines really live in, read as the phone gets it.
	goal := newGoalChat(t, d)
	mustExec(t, d, `INSERT INTO agent_actions (tool, args_json, surface, conversation_id, turn_id, status, result_json)
		SELECT tool, args_json, surface, ?, turn_id, status, result_json FROM agent_actions WHERE conversation_id = ?`, goal, conv)
	at := time.Date(2026, 5, 4, 12, 31, 20, 0, time.UTC)
	for _, c := range []struct{ state, reason, hold, kind, want string }{
		{"queued", "", "", "waiting", "waiting"},
		{"delivering", "", "agent_busy", "waiting", "waiting: the agent is busy"},
		{"queued", "", "agent_busy", "waiting", "waiting: the agent is busy"},
		{"queued", "", "needs_approval", "waiting", "waiting: the agent asks for a permission"},
		{"queued", "", "held_dialog", "waiting", "waiting: the agent asks for a permission"},
		{"queued", "", "prompt_has_text", "waiting", "waiting: the session's input holds unsent text"},
		{"delivered", "", "", "done", "delivered " + at.Local().Format("15:04")},
		{"delivered", "typed_not_submitted", "", "waiting", "typed, not sent"},
		{"failed", "not_running", "", "failed", "not delivered: the session is not running"},
		{"failed", "not_found", "", "failed", "not delivered: the session is closed"},
		{"failed", "not_a_peer", "", "failed", "not delivered: the session is closed"},
		{"failed", "left_goal: the session left this goal", "", "failed", "not delivered: the session left this goal"},
		{"failed", "prompt_not_cleared", "", "failed", "not delivered: the session's input held unsent text"},
		{"failed", "expired", "", "failed", "not delivered: the session could not take it in time"},
		{"failed", "folder_gone", "", "failed", "not delivered: the session's folder is gone"},
		{"failed", "too_large", "", "failed", "not delivered: the line is too long"},
		{"failed", "cannot_type", "", "failed", "not delivered: the session cannot take typed lines"},
		{"failed", "delivery_unknown", "", "failed", "delivery not confirmed"},
		{"failed", "unknown_after_restart", "", "failed", "delivery not confirmed"},
	} {
		mustExec(t, d, `UPDATE session_messages SET state = ?1, reason = ?2, hold_reason = ?3,
			delivered_at = CASE ?1 WHEN 'delivered' THEN '2026-05-04T12:31:20.000Z' END WHERE id = ?4`, c.state, c.reason, c.hold, id)
		a := onlyAction(t, d, conv)
		assert.Equal(t, c.want, a.StateText, "%s %s %s", c.state, c.reason, c.hold)
		assert.Equal(t, "applied", a.Status)
		part := approvalPart(a)
		var payload map[string]any
		require.NoError(t, json.Unmarshal(part.Payload, &payload))
		assert.Equal(t, c.want, payload["state_text"])
		assert.Equal(t, c.kind, payload["state_kind"], c.want)
		assert.Equal(t, c.want, goalProposal(t, d, goal).StateText, "the goal chat on the phone")
		assert.Contains(t, part.Fallback.Text, c.want, "a client that draws no card does not say done")
	}

	mustExec(t, d, `DELETE FROM session_messages WHERE id = ?`, id)
	a := onlyAction(t, d, conv)
	assert.Empty(t, a.StateText)
	b, err := json.Marshal(approvalPart(a))
	require.NoError(t, err)
	assert.NotContains(t, string(b), "state_text")
	assert.NotContains(t, string(b), "state_kind")
	assert.Empty(t, goalProposal(t, d, goal).StateText)

	for _, other := range [][2]string{{"message_session", "watchman"}, {agentLineTool, "main"}} {
		conv := newConversation(t, d)
		addTurnAnswer(t, d, conv)
		addLine(t, d, conv, other[0], other[1])
		assert.Empty(t, onlyAction(t, d, conv).StateText, other)
	}
}

// TestEngine_LineStateFromTheDeliverer: the deliverer writes in no turn of
// the chat, so a waiting line's change wakes the chat that shows it, once per
// change; a settled one is watched no more.
func TestEngine_LineStateFromTheDeliverer(t *testing.T) {
	g := newEditRig(t)
	conv, _ := editAnswer(t, g.d, "complete")
	id := addLine(t, g.d, conv, agentLineTool, "watchman")
	f := editFeed(t, g.d, conv, editNow)
	require.Equal(t, map[int64]lineWait{id: {conv: conv, state: "queued"}}, f.lineWaits)
	// It has no reader of its own, so only the test moves its watch.
	sub := &Subscription{e: g.r, t: Target{Conversation: conv}, kick: make(chan struct{}, 1), lineWaits: f.lineWaits}
	g.r.subMu.Lock()
	g.r.subs[sub] = struct{}{}
	g.r.subMu.Unlock()
	t.Cleanup(func() {
		g.r.subMu.Lock()
		delete(g.r.subs, sub)
		g.r.subMu.Unlock()
	})
	check := func(want int, why string) {
		t.Helper()
		require.NoError(t, g.r.checkLineWaits())
		require.NoError(t, g.r.checkLineWaits())
		assert.Equal(t, want, g.woken(conv), why)
	}
	check(0, "nothing changed")
	require.NoError(t, g.other.SetSessionMessageHold(t.Context(), id, "agent_busy"))
	check(1, "held")
	require.NoError(t, g.other.SettleSessionMessage(t.Context(), id, db.SessionMessageDelivered, "", editNow))
	check(2, "delivered")
	assert.Empty(t, sub.lineWaits)
	assert.Empty(t, editFeed(t, g.d, conv, editNow).lineWaits)
}

// A read that finds a waiting line starts the engine's ticker, which ends
// once the line has settled.
func TestEngine_WaitingLineStartsTheTicker(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := newRig(t, fakeOpts{})
		ticking := func() bool { g.r.subMu.Lock(); defer g.r.subMu.Unlock(); return g.r.editRowsTicking }
		conv, _ := editAnswer(t, g.d, "complete")
		id := addLine(t, g.d, conv, agentLineTool, "watchman")
		rec := record(g.r.Subscribe(Target{Conversation: conv}, Client{}))
		synctest.Wait()
		assert.True(t, ticking())
		require.NoError(t, g.d.SettleSessionMessage(t.Context(), id, db.SessionMessageFailed, "not_running", time.Now()))
		time.Sleep(2 * time.Second)
		synctest.Wait()
		snaps := rec.of(EventSnapshot)
		last := snaps[len(snaps)-1].ev.Snapshot
		require.Len(t, last.Actions, 1)
		assert.Equal(t, "not delivered: the session is not running", last.Actions[0].StateText)
		assert.False(t, ticking(), "nothing left to watch")
	})
}
