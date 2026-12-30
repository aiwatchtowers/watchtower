package db

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The owner's decision in the Watchman chat (#3950) is seeded execute, and an
// owner's earlier ask survives both ways.
func TestMigration00285_DecisionRecordTrust(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ earlier, up, down string }{{"", "execute", ""}, {"ask", "ask", "ask"}} {
		raw := openRawDBAtVersion(t, 284)
		if tc.earlier != "" {
			tcExec(t, raw, `INSERT INTO tool_trust (tool, surface, trust) VALUES ('watchman_decision_record', 'watchman', 'ask')`)
		}
		trust := func() string {
			var got string
			require.NoError(t, raw.QueryRow(`SELECT COALESCE((SELECT trust FROM tool_trust
				WHERE tool = 'watchman_decision_record' AND surface = 'watchman'), '')`).Scan(&got))
			return got
		}
		applyNextMigration(t, raw)
		assert.Equal(t, tc.up, trust())
		require.NoError(t, gooseDown(raw, "migrations"))
		assert.Equal(t, tc.down, trust())
	}
}
