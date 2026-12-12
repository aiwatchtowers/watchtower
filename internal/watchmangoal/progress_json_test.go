package watchmangoal

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The Mac decodes `watchman progress --json` from this shape: the golden
// testdata/progress.json is what Go emits for a task that serves criteria and
// has its changes known (the Desktop's WatchmanGoalPanelTests reads the same
// file, so a field Go adds or renames shows up on both sides).
func TestProgressJSONGolden(t *testing.T) {
	adds, dels := int64(212), int64(38)
	at := time.Date(2026, 12, 10, 8, 0, 0, 0, time.UTC)
	p := Progress{
		TargetID: 4, Met: 1, Total: 2, Merged: 0, Tasks: 1, Running: 1, RoundsToday: 1, Decisions: 2, Corrections: 0,
		Items: []TaskProgress{{
			TargetID: 6, Title: "Cache", Stage: "review", Now: "Run tests", SinceChange: time.Hour, SessionID: 9,
			Rounds: []Round{{Start: at}},
			Serves: []int64{11, 13},
			Changes: TaskChanges{PR: 42, PRState: "open", Branch: "feature/cache", Additions: &adds, Deletions: &dels,
				Commits: []string{"a41c2f0", "9b0e1d3"}},
		}},
		Timeline:      []TimelineEvent{{At: at, Kind: "status", Text: "Cache: Code → Review", Ref: "target:6"}},
		RootSessionID: 9, RootNow: "Run tests",
	}
	got, err := json.Marshal(p)
	require.NoError(t, err)
	want, err := os.ReadFile(filepath.Join("testdata", "progress.json"))
	require.NoError(t, err)
	assert.JSONEq(t, string(want), string(got))
}
