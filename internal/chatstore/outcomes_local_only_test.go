package chatstore

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/chat"
	"watchtower/internal/db"
)

// The block about earlier actions is part of the turn's text, so no replay
// filter sees it: while a source is kept on this Mac, only a model there gets
// what the actions answered.
func TestStart_OutcomesStayOnThisMac(t *testing.T) {
	d, s, _ := newStore(t)
	conv := newConversation(t, d)
	first := send(t, s, conv, "one")
	require.NoError(t, s.Turn(first).Finalize(StatusComplete, nil))
	for _, r := range [][4]string{
		{"artifact_edit", "applied", `{"key":"plan","title":"RAW-MARKER mail subject"}`, ""},
		{"claude_ai_connector_call", "applied", `{"result":"RAW-MARKER messages"}`, ""},
		{"claude_ai_connector_call", "failed", "", "no channel named RAW-MARKER"},
	} {
		_, err := d.Exec(`INSERT INTO agent_actions (tool, args_json, conversation_id, status, result_json, error, created_at, decided_at, applied_at)
			VALUES (?, '{}', ?, ?, ?, ?, '2099-01-01T00:00:00Z', '2099-01-01T00:00:00Z', '2099-01-01T00:00:00Z')`, r[0], conv, r[1], r[2], r[3])
		require.NoError(t, err)
	}
	ticked := false
	db.LeaveOutLocalTurns = func() bool { return ticked }
	t.Cleanup(func() { db.LeaveOutLocalTurns = nil })

	off := send(t, s, conv, "two")
	assert.Contains(t, off.SendText, "RAW-MARKER mail subject")
	assert.Contains(t, off.SendText, "RAW-MARKER messages")
	assert.Contains(t, off.SendText, "no channel named RAW-MARKER")
	assert.Empty(t, off.LocalSendText)
	require.NoError(t, s.Turn(off).Finalize(StatusComplete, nil))

	ticked = true
	on, err := s.Start(context.Background(), StartRequest{ConversationID: conv, Mode: ModeSend, Text: "three", ProviderPrefix: "SCREEN"})
	require.NoError(t, err)
	assert.Equal(t, "SCREEN\n\n"+outcomesHeader+"\n- #1 artifact_edit: applied\n- #2 claude_ai_connector_call: applied\n"+
		"- #3 claude_ai_connector_call: failed\n\nthree", on.SendText)
	assert.Contains(t, on.LocalSendText, "SCREEN\n\n"+outcomesHeader)
	assert.Contains(t, on.LocalSendText, "RAW-MARKER mail subject")
	assert.Contains(t, on.LocalSendText, "no channel named RAW-MARKER\n\nthree")

	again, err := s.Resend(context.Background(), on)
	require.NoError(t, err)
	assert.Equal(t, "three", again.SendText)
	assert.Empty(t, again.LocalSendText, "a resent turn has no block for any model")
}

// The notice about turns left out comes before the model runs, so a turn that
// then finds no quota has no answer: a failed turn, not a cut reply.
func TestTurn_OnlyTheNoticeIsNoAnswer(t *testing.T) {
	const notice = "Earlier answers from the local model were not sent to this model: they may quote what you keep on this Mac.\n\n"
	for text, want := range map[string]string{"": StatusError, notice: StatusError, notice + "Half": StatusPartial} {
		d, s, _ := newStore(t)
		quota := func(turn string) chat.Event {
			e := ev(chat.EventError, turn)
			e.Code, e.Reason = chat.CodeRateLimit, "quota_exhausted"
			return e
		}

		conv := newConversation(t, d)
		st := send(t, s, conv, "q")
		turn := s.Turn(st)
		require.NoError(t, turn.Apply(deltaEv(st.TurnID, text)))
		require.NoError(t, turn.Apply(quota(st.TurnID)))
		m, _ := message(t, d, st.AssistantMessageID)
		assert.Equal(t, want, m.Status, "main chat: %q", text)
		assert.Equal(t, codeQuotaExhausted, m.ErrorCode.String)

		embedded := newConversation(t, d)
		_, err := d.Exec(`UPDATE chat_conversations SET context_type = 'target', context_id = '1' WHERE id = ?`, embedded)
		require.NoError(t, err)
		question := "q"
		et, err := s.BeginEmbedded(context.Background(), embedded, &question, "t", "claude")
		require.NoError(t, err)
		require.NoError(t, et.Apply(deltaEv("t", text)))
		require.NoError(t, et.Apply(quota("t")))
		m, _ = message(t, d, et.MessageID)
		assert.Equal(t, want, m.Status, "embedded chat: %q", text)
	}
}
