package coach

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
)

// TestCollect_LocalTurnsStayOut: while a source is kept on this Mac the coach's
// cloud model does not read what the owner told the local model.
func TestCollect_LocalTurnsStayOut(t *testing.T) {
	fakeHome(t)
	d := openDBs(t)
	at := float64(sigNow.Add(-time.Hour).Unix())
	_, err := d.Exec(`INSERT INTO chat_conversations (id, title, created_at, updated_at) VALUES (1, '', 0, 0)`)
	require.NoError(t, err)
	_, err = d.Exec(`INSERT INTO chat_messages (id, conversation_id, role, text, provider, created_at) VALUES
		(1, 1, 'user', 'cloud question', NULL, ?), (2, 1, 'assistant', 'cloud answer', 'claude', ?),
		(3, 1, 'user', 'local question', NULL, ?), (4, 1, 'assistant', 'local answer', 'ollama', ?)`, at, at, at, at)
	require.NoError(t, err)

	t.Cleanup(func() { db.LeaveOutLocalTurns = nil })
	for ticked, want := range map[bool][]string{
		true:  {"cloud question"},
		false: {"cloud question", "local question"},
	} {
		db.LeaveOutLocalTurns = func() bool { return ticked }
		in, err := Collect(context.Background(), d.DB, d.al, noFeed, sigNow)
		require.NoError(t, err)
		var got []string
		for _, s := range in.Signals {
			got = append(got, s.Text)
		}
		assert.ElementsMatch(t, want, got, "ticked=%v", ticked)
	}
}
