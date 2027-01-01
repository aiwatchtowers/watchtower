package cmd

import (
	"bytes"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/sessionfeed"
)

// Every message permission-wait denies with is known to the reader of the
// owner's words as Watchtower's own: Claude Code may record it as what the user
// said.
func TestPermissionDenies_AreKnownAsOurs(t *testing.T) {
	for _, c := range []struct{ name, by, choice, rationale string }{
		{name: "phone", by: "iPhone"},
		{name: "Mac", by: permissionDecidedByMac},
		{name: "Watchman, for the owner", by: "watchman", choice: "deny", rationale: "not now"},
		{name: "Watchman, sent back", by: "watchman", choice: db.GuardRewrite, rationale: "Run the step alone."},
	} {
		t.Run(c.name, func(t *testing.T) {
			database, pid, row := briefSessionFixture(t)
			armHookSession(t, database, row)
			id, err := database.OpenPermissionRequest(row, pid, briefLaunchID, "Bash", "git push", false,
				time.Now().Truncate(time.Millisecond), db.AgentOrder{})
			require.NoError(t, err)
			if c.choice != "" {
				item, _, err := database.QueueWatchmanWaitPoint(db.WatchmanItem{
					Kind: "permission", RefKind: "permission", RefID: id, SessionID: row, WorkbenchID: pid, Question: "git push",
				})
				require.NoError(t, err)
				_, err = database.Exec(`UPDATE watchman_items SET state = 'done', outcome = 'answered', choice = ?, rationale = ? WHERE id = ?`,
					c.choice, c.rationale, item)
				require.NoError(t, err)
			}
			_, err = database.ClosePermissionRequest(id, db.PermissionDenied, c.by, time.Now())
			require.NoError(t, err)
			out, _, err := checkPermissionRequest(&bytes.Buffer{}, database, id, pid, briefLaunchID)
			require.NoError(t, err)
			var got permissionOpinion
			require.NoError(t, json.Unmarshal([]byte(out), &got), out)
			require.Equal(t, "deny", got.Output.Decision.Behavior)
			assert.True(t, sessionfeed.IsOwnRefusal(got.Output.Decision.Message), got.Output.Decision.Message)
			if c.rationale == "Run the step alone." {
				assert.Contains(t, got.Output.Decision.Message, c.rationale)
			}
		})
	}

	// A new deny is built from permissionDenyOpen, with a message of
	// sessionfeed's, and gets its case above.
	raw, err := os.ReadFile("workbench_permission_wait.go")
	require.NoError(t, err)
	denies := 0
	for line := range strings.Lines(string(raw)) {
		code, _, _ := strings.Cut(line, "//")
		if !strings.Contains(code, "permissionDenyOpen") || strings.Contains(code, "permissionDenyOpen =") {
			continue
		}
		denies++
		if !strings.Contains(code, "string(message)") {
			assert.Contains(t, code, "sessionfeed.Refused")
		}
	}
	assert.Equal(t, 4, denies)
	assert.Equal(t, 1, strings.Count(string(raw), `"behavior":"deny"`))
	assert.Equal(t, 1, strings.Count(string(raw), "json.Marshal(sessionfeed.RefusedSentBackPrefix + "))
}
