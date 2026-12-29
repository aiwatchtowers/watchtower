package db

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Watchman on the agent bus (#3950): the post tool is seeded execute, an
// owner's earlier ask survives both ways, an old post is not Watchman's, and
// Down leaves the posts in place without the columns and the table.
func TestMigration00277_WatchmanChannels(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ earlier, up, down string }{{"", "execute", ""}, {"ask", "ask", "ask"}} {
		raw := openRawDBAtVersion(t, 276)
		tcExec(t, raw, `INSERT INTO projects (id, name, folder_path) VALUES (1, 'acme', '/tmp/acme')`)
		tcExec(t, raw, `INSERT INTO channel_posts (workbench_id, channel, text) VALUES (1, 'bench', 'old')`)
		if tc.earlier != "" {
			tcExec(t, raw, `INSERT INTO tool_trust (tool, surface, trust) VALUES ('watchman_channel_post', 'watchman', 'ask')`)
		}
		trust := func() string {
			var got string
			require.NoError(t, raw.QueryRow(`SELECT COALESCE((SELECT trust FROM tool_trust
				WHERE tool = 'watchman_channel_post' AND surface = 'watchman'), '')`).Scan(&got))
			return got
		}
		// The table, the columns, and the indexes of the two foreign keys a
		// target's or a workbench's delete looks up.
		shape := func() [3]int {
			var got [3]int
			require.NoError(t, raw.QueryRow(`SELECT (SELECT COUNT(*) FROM sqlite_master WHERE name = 'watchman_channel_cursors'),
				(SELECT COUNT(*) FROM pragma_table_info('channel_posts') WHERE name IN ('from_watchman', 'watchman_goal_id')),
				(SELECT COUNT(*) FROM sqlite_master m, pragma_index_info(m.name) i WHERE m.type = 'index' AND i.seqno = 0
				 AND (m.tbl_name, i.name) IN (VALUES ('channel_posts', 'watchman_goal_id'), ('watchman_channel_cursors', 'workbench_id')))`).
				Scan(&got[0], &got[1], &got[2]))
			return got
		}

		applyNextMigration(t, raw)
		assert.Equal(t, tc.up, trust())
		assert.Equal(t, [3]int{1, 2, 2}, shape())
		var old bool
		require.NoError(t, raw.QueryRow(`SELECT from_watchman = 0 AND watchman_goal_id IS NULL FROM channel_posts`).Scan(&old))
		assert.True(t, old)

		require.NoError(t, gooseDown(raw, "migrations"))
		assert.Equal(t, tc.down, trust())
		assert.Equal(t, [3]int{0, 0, 0}, shape())
		var text string
		require.NoError(t, raw.QueryRow(`SELECT text FROM channel_posts`).Scan(&text))
		assert.Equal(t, "old", text)
	}
}
