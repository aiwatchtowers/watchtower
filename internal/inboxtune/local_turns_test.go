package inboxtune

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/chat"
	"watchtower/internal/db"
)

// A turn that goes to a model elsewhere while a source is kept on this Mac says
// the status of earlier proposals only: a result or an error may quote it.
func TestInboxTuneCompose_OutcomesStayOnThisMac(t *testing.T) {
	d := db.OpenTestDB(t)
	conv := composeChat(t, d)
	row(t, d, conv, "user", "complete", "Hi", "t1", at("2026-10-07T09:00:00Z"))
	proposal(t, d, conv, "failed", "no folder for RAW-MARKER", "2026-10-07T10:00:00Z", "")
	applied := proposal(t, d, conv, "applied", "", "2026-10-07T10:00:00Z", "")
	_, err := d.Exec(`UPDATE agent_actions SET result_json = '{"title":"RAW-MARKER"}' WHERE id = ?`, applied)
	require.NoError(t, err)

	_, all := compose(t, d, conv, "t2", "Next", true)
	assert.Contains(t, all, "no folder for RAW-MARKER")
	assert.Contains(t, all, `{"title":"RAW-MARKER"}`)

	chat.LeaveOutLocalTurns(conv, true)
	t.Cleanup(func() { chat.LeaveOutLocalTurns(conv, false) })
	_, out := compose(t, d, conv, "t2", "Next", true)
	assert.NotContains(t, out, "RAW-MARKER")
	assert.Contains(t, out, "propose_inbox_route: failed\n")
	assert.Contains(t, out, "propose_inbox_route: applied\n")
}
