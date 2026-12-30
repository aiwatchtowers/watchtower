package delivery

import (
	"context"
	"database/sql"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/hub/actions/handlers"
	"watchtower/internal/sessionmsg"
	"watchtower/internal/watchmangoal"
)

// chat opens the goal's chat, as the owner's first message does.
func (g goalWorld) chat(t *testing.T) (conv int64) {
	t.Helper()
	require.NoError(t, g.d.WithTx(func(tx *sql.Tx) (err error) {
		conv, err = watchmangoal.ConversationFor(tx, g.goal)
		return err
	}))
	return conv
}

func (g goalWorld) agentLine(t *testing.T) int64 {
	t.Helper()
	id, _, err := sessionmsg.SendOwnerLine(t.Context(), g.d, g.live, g.wb, g.to, "run the billing tests",
		sessionmsg.Goal{TargetID: g.goal, Armed: true})
	require.NoError(t, err)
	return id
}

// holdsText is a prompt the host reads text in.
func holdsText(context.Context) (bool, bool, error) { return true, true, nil }

type chatNote struct{ key, text string }

func (g goalWorld) notes(t *testing.T, conv int64) []chatNote {
	t.Helper()
	rows, err := g.d.Query(`SELECT client_key, text FROM chat_messages WHERE conversation_id = ? ORDER BY id`, conv)
	require.NoError(t, err)
	defer rows.Close()
	var out []chatNote
	for rows.Next() {
		var n chatNote
		require.NoError(t, rows.Scan(&n.key, &n.text))
		out = append(out, n)
	}
	require.NoError(t, rows.Err())
	return out
}

// TestGoalNotes_HeldOverPromptThenTakenBack is #1483: the line waited behind
// unsent text in the session's input while other agents' messages went in by
// the native channel, and was dropped when the owner took the session back.
// The chat hears of both, once each, across a daemon restart.
func TestGoalNotes_HeldOverPromptThenTakenBack(t *testing.T) {
	g := newGoalWorld(t)
	conv := g.chat(t)
	g.port.prompt = holdsText
	id := g.agentLine(t)
	g.port.outcomes = []handlers.DeliverResult{heldOverText}
	g.now = time.Now()
	g.del.Tick(t.Context())
	assert.Empty(t, g.notes(t, conv), "a line that just went in the queue is no news")

	g.now = time.Now().Add(goalHoldTold + time.Second)
	g.del.Tick(t.Context())
	g.del = g.deliverer() // a restart forgets the hold, not the note
	g.port.outcomes = []handlers.DeliverResult{heldOverText}
	g.del.Tick(t.Context())
	notes := g.notes(t, conv)
	require.Len(t, notes, 1)
	assert.Equal(t, db.WatchmanLineChatKey(id, "held:prompt_has_text"), notes[0].key)
	assert.Contains(t, notes[0].text, "holds text that was not sent")
	assert.Contains(t, notes[0].text, "> run the billing tests")

	g.takeBack(t)
	g.del.Tick(t.Context())
	g.del = g.deliverer()
	g.del.Tick(t.Context())
	require.Equal(t, row{state: "failed", reason: sessionmsg.ReasonLeftGoal}, g.row(t, id))
	notes = g.notes(t, conv)
	require.Len(t, notes, 2)
	assert.Equal(t, db.WatchmanLineChatKey(id, "failed"), notes[1].key)
	assert.Contains(t, notes[1].text, "left this goal")
}

// TestGoalNotes_DeliveredAfterAWait: the chat that was told of a wait is told
// of its end; a line that goes straight in leaves no note.
func TestGoalNotes_DeliveredAfterAWait(t *testing.T) {
	g := newGoalWorld(t)
	conv := g.chat(t)
	id := g.agentLine(t)
	g.port.outcomes = []handlers.DeliverResult{heldOverText}
	g.now = time.Now().Add(goalHoldTold + time.Second)
	g.del.Tick(t.Context())
	require.Len(t, g.notes(t, conv), 1)
	g.port.outcomes = nil
	g.del.Tick(t.Context())
	require.Equal(t, "delivered", g.row(t, id).state)
	notes := g.notes(t, conv)
	require.Len(t, notes, 2)
	assert.Equal(t, db.WatchmanLineChatKey(id, "delivered"), notes[1].key)

	h := newGoalWorld(t)
	conv = h.chat(t)
	h.agentLine(t)
	h.now = time.Now()
	h.del.Tick(t.Context())
	assert.Empty(t, h.notes(t, conv))
}

// TestGoalNotes_TypedWithoutReturn: a line left in the input is not sent.
func TestGoalNotes_TypedWithoutReturn(t *testing.T) {
	g := newGoalWorld(t)
	conv := g.chat(t)
	id := g.agentLine(t)
	g.port.outcomes = []handlers.DeliverResult{{Outcome: handlers.DeliverTyped}}
	g.port.prompt = holdsText
	g.now = time.Now()
	g.del.Tick(t.Context())
	notes := g.notes(t, conv)
	require.Len(t, notes, 1)
	assert.Equal(t, db.WatchmanLineChatKey(id, "typed"), notes[0].key)
	assert.Contains(t, notes[0].text, "Return was not pressed")
}

// TestGoalNotes_NoChatNoNote: a goal whose chat is gone gets no new chat, and
// a newer chat hears nothing of the lines before it.
func TestGoalNotes_NoChatNoNote(t *testing.T) {
	g := newGoalWorld(t)
	g.agentLine(t)
	g.takeBack(t)
	g.now = time.Now()
	g.del.Tick(t.Context())
	var n int
	require.NoError(t, g.d.QueryRow(`SELECT COUNT(*) FROM chat_conversations`).Scan(&n))
	assert.Zero(t, n)

	conv := g.chat(t)
	_, err := g.d.Exec(`UPDATE chat_conversations SET created_at = created_at + 10 WHERE id = ?`, conv)
	require.NoError(t, err)
	g.del.Tick(t.Context())
	assert.Empty(t, g.notes(t, conv))
}

// TestGoalNotes_OnlyAnUnknownPasteMayHaveArrived pins the wording's promise.
func TestGoalNotes_OnlyAnUnknownPasteMayHaveArrived(t *testing.T) {
	for reason, unknown := range map[string]bool{
		sessionmsg.ReasonDeliveryUnknown: true, sessionmsg.ReasonUnknownAfterRestart: true,
		sessionmsg.ReasonLeftGoal: false, sessionmsg.ReasonCannotType: false,
		sessionmsg.ReasonExpired: false, sessionmsg.ReasonPromptNotCleared: false, sessionmsg.ReasonTooLarge: false,
	} {
		text := goalFailedText("session #7", reason)
		assert.Equal(t, unknown, strings.Contains(text, "may not have arrived"), reason)
		assert.Equal(t, !unknown, strings.Contains(text, "Nothing was typed"), reason)
	}
}

// TestGoalNotes_ANewHoldIsTold: a wait the owner must end is told also after
// another one was, each once.
func TestGoalNotes_ANewHoldIsTold(t *testing.T) {
	g := newGoalWorld(t)
	conv := g.chat(t)
	id := g.agentLine(t)
	g.now = time.Now().Add(goalHoldTold + time.Second)
	for _, hold := range []string{"", "agent_busy", "needs_approval", "agent_busy", ""} {
		g.del.init()
		g.del.noteHold(id, hold)
		g.del.noteGoalLines(t.Context())
	}
	var keys []string
	for _, n := range g.notes(t, conv) {
		keys = append(keys, n.key)
	}
	assert.Equal(t, []string{db.WatchmanLineChatKey(id, "held:other"), db.WatchmanLineChatKey(id, "held:agent_busy"),
		db.WatchmanLineChatKey(id, "held:needs_approval")}, keys)
}

// TestGoalNotes_TypedAndGoneIsStillTold: the input emptied (the run ended)
// before the chat was told.
func TestGoalNotes_TypedAndGoneIsStillTold(t *testing.T) {
	g := newGoalWorld(t)
	conv := g.chat(t)
	id := g.agentLine(t)
	require.NoError(t, g.d.SettleSessionMessage(t.Context(), id, db.SessionMessageDelivered, db.SessionMessageTypedNotSubmitted, time.Now()))
	require.NoError(t, g.d.ClearPromptFlag(t.Context(), id, time.Now()))
	g.now = time.Now()
	g.del.init()
	g.del.noteGoalLines(t.Context())
	require.Len(t, g.notes(t, conv), 1)
}

// TestGoalNotes_NotRunningPromisesNothing: the run may have ended after the
// paste, so the note does not say that nothing was typed.
func TestGoalNotes_NotRunningPromisesNothing(t *testing.T) {
	text := goalFailedText("session #7", sessionmsg.ReasonNotRunning)
	assert.Contains(t, text, "not running")
	assert.NotContains(t, text, "Nothing was typed")
}

// TestGoalNotes_MessageSessionLineWithAnUnreadableHost: a message_session
// line is told too, without the relay's header, also in a tick that cannot
// read the host.
func TestGoalNotes_MessageSessionLineWithAnUnreadableHost(t *testing.T) {
	g := newGoalWorld(t)
	conv := g.chat(t)
	id, _, err := sessionmsg.SendFromOwnerChat(t.Context(), g.d, g.live, g.wb, g.to, "and the lint", sessionmsg.Goal{TargetID: g.goal})
	require.NoError(t, err)
	require.NoError(t, g.d.FailQueuedSessionMessage(t.Context(), id, sessionmsg.ReasonLeftGoal))
	g.now = time.Now()
	g.port.runsErr = assert.AnError
	g.del.Tick(t.Context())
	notes := g.notes(t, conv)
	require.Len(t, notes, 1)
	assert.Contains(t, notes[0].text, "\n\n> and the lint")
}

// TestGoalNotes_Window: a line past goalNoteWindow is not looked at.
func TestGoalNotes_Window(t *testing.T) {
	g := newGoalWorld(t)
	conv := g.chat(t)
	_, err := g.d.Exec(`UPDATE chat_conversations SET created_at = 0 WHERE id = ?`, conv)
	require.NoError(t, err)
	g.now = time.Now()
	var ids []int64
	for _, age := range []time.Duration{goalNoteWindow + time.Hour, goalNoteWindow - time.Hour} {
		id := g.agentLine(t)
		_, err := g.d.Exec(`UPDATE session_messages SET created_at = ? WHERE id = ?`, g.now.Add(-age).UTC().Format(time.RFC3339), id)
		require.NoError(t, err)
		require.NoError(t, g.d.FailQueuedSessionMessage(t.Context(), id, sessionmsg.ReasonExpired))
		ids = append(ids, id)
	}
	g.del.init()
	g.del.noteGoalLines(t.Context())
	notes := g.notes(t, conv)
	require.Len(t, notes, 1)
	assert.Equal(t, db.WatchmanLineChatKey(ids[1], "failed"), notes[0].key)
}
