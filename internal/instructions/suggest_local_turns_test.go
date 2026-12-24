package instructions

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
)

// TestMinerRun_LocalTurnsStayOut: while a source is kept on this Mac the
// miner's cloud model does not read what the owner told the local model.
func TestMinerRun_LocalTurnsStayOut(t *testing.T) {
	f := newMinerFixture(t)
	wb := f.workbench("acme")
	recent := minerNow.Add(-time.Hour)
	for range minSuggestSessions {
		f.session(wb, recent, owner("a"))
	}
	c := f.chat()
	f.chatTurn(c, "user", "cloud question", recent)
	f.chatTurn(c, "assistant", "cloud answer", recent)
	f.chatTurn(c, "user", "local question", recent)
	f.chatTurn(c, "assistant", "local answer", recent)
	_, err := f.d.Exec(`UPDATE chat_messages SET provider = CASE text WHEN 'local answer' THEN 'ollama' ELSE 'claude' END
		WHERE role = 'assistant'`)
	require.NoError(t, err)

	t.Cleanup(func() { db.LeaveOutLocalTurns = nil })
	for _, ticked := range []bool{true, false} {
		db.LeaveOutLocalTurns = func() bool { return ticked }
		gen := &fakeGen{out: reply()}
		_, _, err := f.miner(gen).Run(context.Background())
		require.NoError(t, err)
		require.Equal(t, 1, gen.calls)
		assert.Contains(t, gen.stdin, "cloud question")
		if ticked {
			assert.NotContains(t, gen.stdin, "local question")
		} else {
			assert.Contains(t, gen.stdin, "local question")
		}
	}
}
