package chat

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
)

// switchedChat is a chat whose second turn the local model answered, reading a
// tool on the way; "t4" is the turn about to run.
func switchedChat(t *testing.T) (*db.DB, int64) {
	t.Helper()
	d := db.OpenTestDB(t)
	_, err := d.Exec(`INSERT INTO chat_conversations(id,created_at,updated_at) VALUES(1,1,1)`)
	require.NoError(t, err)
	_, err = d.Exec(`INSERT INTO chat_messages(id,conversation_id,parent_id,role,text,turn_id,provider,created_at) VALUES
 (1,1,NULL,'user','cloud question','t1',NULL,1),
 (2,1,1,'assistant','cloud answer','t1','claude',2),
 (3,1,2,'user','local question','t2',NULL,3),
 (4,1,3,'assistant','RAW-MARKER quoted','t2','ollama',4),
 (5,1,4,'user','current question','t4',NULL,5)`)
	require.NoError(t, err)
	_, err = d.Exec(`INSERT INTO chat_turn_steps (message_id, seq, tool_id, name, ok, summary, started_at)
		VALUES (4, 1, 'x', 'list_messages', 1, 'RAW-MARKER step', 1)`)
	require.NoError(t, err)
	_, err = d.Exec(`UPDATE chat_conversations SET active_leaf_message_id=5 WHERE id=1`)
	require.NoError(t, err)
	t.Cleanup(func() { LeaveOutLocalTurns(1, false) })
	return d, 1
}

func TestReplayFromDB_LeavesOutLocalTurns(t *testing.T) {
	d, conv := switchedChat(t)
	all, err := ReplayFromDB(d, conv, "t4", nil)
	require.NoError(t, err)
	assert.Contains(t, all, "RAW-MARKER quoted")
	assert.Contains(t, all, "RAW-MARKER step")

	LeaveOutLocalTurns(conv, true)
	out, err := ReplayFromDB(d, conv, "t4", nil)
	require.NoError(t, err)
	assert.Contains(t, out, "cloud question")
	assert.Contains(t, out, "cloud answer")
	assert.NotContains(t, out, "RAW-MARKER")
	assert.NotContains(t, out, "local question", "a turn is the question and its answer")

	LeaveOutLocalTurns(conv, false)
	again, err := ReplayFromDB(d, conv, "t4", nil)
	require.NoError(t, err)
	assert.Equal(t, all, again)
}

func TestLocalTurnsNotice_OncePerSwitch(t *testing.T) {
	d, conv := switchedChat(t)
	notice, err := LocalTurnsNotice(d, conv, "t4")
	require.NoError(t, err)
	assert.Empty(t, notice, "everything is replayed")

	LeaveOutLocalTurns(conv, true)
	notice, err = LocalTurnsNotice(d, conv, "t4")
	require.NoError(t, err)
	assert.Equal(t, localTurnsNotice, notice)

	// The reply that carried the line says it for the turns after it.
	_, err = d.Exec(`INSERT INTO chat_messages(id,conversation_id,parent_id,role,text,turn_id,provider,created_at) VALUES
 (6,1,5,'assistant',?,'t4','claude',6), (7,1,6,'user','next','t5',NULL,7)`, localTurnsNotice+"\n\nanswer")
	require.NoError(t, err)
	_, err = d.Exec(`UPDATE chat_conversations SET active_leaf_message_id=7 WHERE id=1`)
	require.NoError(t, err)
	notice, err = LocalTurnsNotice(d, conv, "t5")
	require.NoError(t, err)
	assert.Empty(t, notice)

	// Back to the local model and to the cloud again: said again.
	_, err = d.Exec(`INSERT INTO chat_messages(id,conversation_id,parent_id,role,text,turn_id,provider,created_at) VALUES
 (8,1,7,'assistant','local again','t5','ollama',8), (9,1,8,'user','last','t6',NULL,9)`)
	require.NoError(t, err)
	_, err = d.Exec(`UPDATE chat_conversations SET active_leaf_message_id=9 WHERE id=1`)
	require.NoError(t, err)
	notice, err = LocalTurnsNotice(d, conv, "t6")
	require.NoError(t, err)
	assert.Equal(t, localTurnsNotice, notice)
}

func TestWithoutLocalRows(t *testing.T) {
	rows := []EmbeddedReplayRow{
		{Role: "user", Text: "unanswered"},
		{Role: "user", Text: "local question"},
		{Role: "system", Text: "a notice"},
		{Role: "assistant", Status: "complete", Text: "RAW-MARKER", Provider: "ollama"},
		{Role: "assistant", Status: "complete", Text: "a follow-up", Provider: "ollama"},
		{Role: "user", Text: "cloud question"},
		{Role: "assistant", Status: "complete", Text: "cloud answer", Provider: "codex"},
	}
	t.Cleanup(func() { LeaveOutLocalTurns(9, false) })
	assert.Equal(t, rows, WithoutLocalRows(9, rows))
	LeaveOutLocalTurns(9, true)
	assert.Equal(t, []EmbeddedReplayRow{rows[0], rows[2], rows[5], rows[6]}, WithoutLocalRows(9, rows))
}

// The replay names no version get_chat_artifact would refuse, and no title of it.
func TestReplayFromDB_NamesNoLocalArtifactVersion(t *testing.T) {
	d, conv := switchedChat(t)
	long := strings.Repeat("k", 201)
	for _, a := range []struct {
		message, version int
		key, title       string
	}{{2, 1, "plan", "Plan"}, {4, 2, "plan", "RAW-MARKER title"}, {2, 1, long, "Long"}, {4, 2, long, "RAW-MARKER title"}} {
		_, err := d.Exec(`INSERT INTO chat_artifacts (conversation_id, message_id, artifact_key, version, kind, title, content, created_at)
			VALUES (?, ?, ?, ?, 'document', ?, 'x', 1)`, conv, a.message, a.key, a.version, a.title)
		require.NoError(t, err)
	}
	all, err := ReplayFromDB(d, conv, "t4", nil)
	require.NoError(t, err)
	assert.Contains(t, all, "RAW-MARKER quoted")

	LeaveOutLocalTurns(conv, true)
	out, err := ReplayFromDB(d, conv, "t4", nil)
	require.NoError(t, err)
	assert.Contains(t, out, "cloud answer")
	assert.NotContains(t, out, "is now at v2")
	assert.NotContains(t, out, "RAW-MARKER")
}
