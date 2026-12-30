package db

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Watchman's board writes (#3950): both are seeded execute on his surface, an
// owner's earlier ask survives both ways, and no other surface changes.
func TestMigration00278_WatchmanBoardTrust(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ earlier, up, down string }{{"", "execute", ""}, {"ask", "ask", "ask"}} {
		raw := openRawDBAtVersion(t, 277)
		if tc.earlier != "" {
			tcExec(t, raw, `INSERT INTO tool_trust (tool, surface, trust) VALUES ('create_targets', 'watchman', 'ask'), ('update_target', 'watchman', 'ask')`)
		}
		tcExec(t, raw, `INSERT INTO tool_trust (tool, surface, trust) VALUES ('update_target', 'chat', 'execute')`)
		trust := func(tool, surface string) string {
			var got string
			require.NoError(t, raw.QueryRow(`SELECT COALESCE((SELECT trust FROM tool_trust WHERE tool = ? AND surface = ?), '')`,
				tool, surface).Scan(&got))
			return got
		}
		check := func(want string) {
			for _, tool := range []string{"create_targets", "update_target"} {
				assert.Equal(t, want, trust(tool, "watchman"), tool)
			}
			assert.Equal(t, "execute", trust("update_target", "chat"))
			assert.Empty(t, trust("create_targets", "chat"))
		}

		applyNextMigration(t, raw)
		check(tc.up)
		require.NoError(t, gooseDown(raw, "migrations"))
		check(tc.down)
	}
}
