package watchmanact

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"watchtower/internal/sessionfeed"
)

// The lines Watchman types into a live session (a fix request, a closed-task
// note) must read back from the transcript as Watchtower's words, never as
// the owner's: an owner line becomes a precedent (WATCHMAN-03) and an
// "owner" line in a restart brief.
func TestWatchmanLines_ParseAsWatchtower(t *testing.T) {
	for _, line := range []string{
		fixLine(conflictLine("main"), "task/export"),
		fixLine(notInUmbrellaLine("feature/u"), "task/export"),
		fixLine(ciFailedReason(12, []Check{{Name: "test", Conclusion: "FAILURE", URL: "https://ci/1"}}), "task/export"),
		relevanceLine(4, "obsolete", "dropped", "abc1234"),
		StallPing,
	} {
		rec, err := json.Marshal(map[string]any{"type": "user", "uuid": "u1", "timestamp": "2026-10-01T10:00:00Z",
			"message": map[string]any{"role": "user", "content": line}})
		require.NoError(t, err)
		res, err := sessionfeed.Parse(strings.NewReader(string(rec)+"\n"), 0, "c")
		require.NoError(t, err)
		require.Len(t, res.Entries, 1, line)
		require.Equal(t, sessionfeed.KindWatchtower, res.Entries[0].Kind, line)
	}
}
