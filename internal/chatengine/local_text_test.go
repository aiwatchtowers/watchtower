package chatengine

import (
	"testing"
	"testing/synctest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
)

// The session gets both texts of a turn: which one its model may read, only
// the session knows.
func TestChatengine_TurnCarriesTheTextForThisMac(t *testing.T) {
	db.LeaveOutLocalTurns = func() bool { return true }
	t.Cleanup(func() { db.LeaveOutLocalTurns = nil })
	synctest.Test(t, func(t *testing.T) {
		g := newRig(t, fakeOpts{})
		c := newConversation(t, g.d)
		g.send(t, c, "one", nil)
		synctest.Wait()
		_, err := g.d.Exec(`INSERT INTO agent_actions (tool, args_json, conversation_id, status, result_json, created_at, decided_at, applied_at)
			VALUES ('artifact_edit', '{}', ?, 'applied', '{"title":"RAW-MARKER"}', '2099-01-01T00:00:00Z', '2099-01-01T00:00:00Z', '2099-01-01T00:00:00Z')`, c)
		require.NoError(t, err)
		g.send(t, c, "two", nil)
		synctest.Wait()
		turns := g.f.all()[0].turnCommands()
		require.Len(t, turns, 2)
		assert.Empty(t, turns[0].LocalText)
		assert.Contains(t, turns[1].Text, "artifact_edit: applied\n\ntwo")
		assert.NotContains(t, turns[1].Text, "RAW-MARKER")
		assert.Contains(t, turns[1].LocalText, "RAW-MARKER")
	})
}
