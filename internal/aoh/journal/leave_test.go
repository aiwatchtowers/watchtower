package journal

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAOHPruneWithoutPeerDropsAll: with the peer removed (spec §6.5 step
// 4), Leave drops every journal trigger and empties the link's journal
// state in one go; a write after it logs nothing, a second run is a no-op,
// and the host's own account map stays.
func TestAOHPruneWithoutPeerDropsAll(t *testing.T) {
	ctx := context.Background()
	d := openLooseDB(t)
	_, err := InstallTriggers(ctx, d, RolePrimary)
	require.NoError(t, err)
	for _, tbl := range LeaveTables {
		if tbl != "handback_log" {
			insertGeneric(t, d, tbl)
		}
	}
	insertGeneric(t, d, "tracks") // a journalled write logs a row
	insertGeneric(t, d, "handback_account_map")
	count := func(q string) int {
		var n int
		require.NoError(t, d.QueryRow(q).Scan(&n))
		return n
	}
	require.Positive(t, count(`SELECT COUNT(*) FROM handback_log`))

	require.NoError(t, Leave(ctx, d))
	assert.Zero(t, count(`SELECT COUNT(*) FROM sqlite_master WHERE type='trigger' AND (name LIKE 'handback\_%' ESCAPE '\' OR name = '`+PurgeCaptureTrigger+`')`))
	for _, tbl := range LeaveTables {
		assert.Zero(t, count(`SELECT COUNT(*) FROM `+tbl), tbl)
	}
	assert.Equal(t, 1, count(`SELECT COUNT(*) FROM handback_account_map`))

	insertWith(t, d, "tracks", map[string]any{"id": 2})
	assert.Zero(t, count(`SELECT COUNT(*) FROM handback_log`), "a write after Leave was logged")
	require.NoError(t, Leave(ctx, d), "a second Leave (a crash after the commit) is a no-op")
}
