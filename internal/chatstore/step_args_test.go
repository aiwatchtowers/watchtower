package chatstore

import (
	"context"
	"database/sql"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/chat"
	"watchtower/internal/db"
)

const editCall = `{"key":"plan","base_version":3,"edits":[{"old_text":"SECRET","new_text":"SECRET 2"}],"reason":"SECRET"}`

func editStart(turn, name string) chat.Event {
	e := toolStart(turn, "edit-1", name)
	e.Args = json.RawMessage(editCall)
	return e
}

func stepArgsOf(t *testing.T, d *db.DB, message int64) string {
	t.Helper()
	var args string
	require.NoError(t, d.QueryRow(`SELECT args_json FROM chat_turn_steps WHERE message_id = ?`, message).Scan(&args))
	return args
}

// TestTurn_ArtifactEditStepHasNoText: neither the stored step nor the live
// one holds the text of an edit, from the moment it starts.
func TestTurn_ArtifactEditStepHasNoText(t *testing.T) {
	const want = `{"base_version":3,"edit_count":1,"key":"plan"}`
	for _, name := range []string{"artifact_edit", "mcp__watchtower__artifact_edit"} {
		t.Run("main/"+name, func(t *testing.T) {
			d, s, _ := newStore(t)
			st := send(t, s, newConversation(t, d), "q")
			turn := s.Turn(st)
			require.NoError(t, turn.Apply(editStart(st.TurnID, name)))
			assert.Equal(t, want, stepArgsOf(t, d, st.AssistantMessageID))
			require.Len(t, turn.Steps(), 1)
			assert.Equal(t, want, turn.Steps()[0].ArgsJSON)
			// A session replayed after the engine restarted starts it again.
			again := s.Turn(st)
			require.NoError(t, again.Apply(editStart(st.TurnID, name)))
			assert.Equal(t, want, stepArgsOf(t, d, st.AssistantMessageID))
		})
		t.Run("embedded/"+name, func(t *testing.T) {
			d, s, _ := newStore(t)
			text := "q"
			et, err := s.BeginEmbedded(context.Background(), newEmbeddedConversation(t, d), &text, "t1", "claude")
			require.NoError(t, err)
			require.NoError(t, et.Apply(editStart("", name)))
			assert.Equal(t, want, stepArgsOf(t, d, et.MessageID))
		})
	}
	t.Run("another tool keeps its arguments", func(t *testing.T) {
		d, s, _ := newStore(t)
		st := send(t, s, newConversation(t, d), "q")
		ev := toolStart(st.TurnID, "a", "search_knowledge")
		ev.Args = json.RawMessage(`{"query":"plan"}`)
		require.NoError(t, s.Turn(st).Apply(ev))
		assert.Equal(t, `{"query":"plan"}`, stepArgsOf(t, d, st.AssistantMessageID))
	})
}

// TestTurnFinalize_FullTextReplacesEdit: an answer that edits an artifact and
// then writes it whole leaves one version, the full text, no longer an edit's.
func TestTurnFinalize_FullTextReplacesEdit(t *testing.T) {
	d, s, _ := newStore(t)
	conv := newConversation(t, d)
	st := send(t, s, conv, "q")
	turn := s.Turn(st)
	_, err := d.Exec(`INSERT INTO chat_artifacts (conversation_id, message_id, artifact_key, version, kind, content, created_at, edit_passages, edit_request)
		VALUES (?, ?, 'plan', 4, 'document', 'edited', 1, 2, 'abc')`, conv, st.AssistantMessageID)
	require.NoError(t, err)
	require.NoError(t, turn.Apply(editStart(st.TurnID, "artifact_edit")))
	require.NoError(t, turn.Apply(deltaEv(st.TurnID, ":::artifact key=\"plan\" kind=\"document\" title=\"Plan\"\nfull text\n:::")))
	require.NoError(t, turn.Finalize(StatusComplete, nil))

	var n, version int
	var content string
	var passages sql.NullInt64
	require.NoError(t, d.QueryRow(`SELECT COUNT(*), MAX(version), MAX(content), MAX(edit_passages) FROM chat_artifacts WHERE conversation_id = ?`, conv).
		Scan(&n, &version, &content, &passages))
	assert.Equal(t, 1, n)
	assert.Equal(t, 4, version)
	assert.Equal(t, "full text", content)
	assert.False(t, passages.Valid)
}
