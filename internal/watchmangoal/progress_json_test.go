package watchmangoal

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/watchmanblock"
)

// The Mac decodes `watchman progress --json` from this shape: the golden
// testdata/progress.json is what Go emits for a task that serves criteria and
// has its changes known (the Desktop's WatchmanGoalPanelTests reads the same
// file, so a field Go adds or renames shows up on both sides). The blocked
// tasks after it are one for each row of what holds a task.
func TestProgressJSONGolden(t *testing.T) {
	adds, dels := int64(212), int64(38)
	at := time.Date(2026, 12, 10, 8, 0, 0, 0, time.UTC)
	type button = watchmanblock.Button
	blocked := func(id int64, title string, b watchmanblock.Block) TaskProgress {
		b.Since, b.Key = &at, fmt.Sprintf("key-%d", id)
		return TaskProgress{TargetID: id, Title: title, Stage: "code", Blocked: true, Block: &b, SinceChange: time.Hour, Rounds: []Round{}}
	}
	p := Progress{
		TargetID: 4, Met: 1, Total: 2, Merged: 0, Tasks: 9, Running: 1, RoundsToday: 1, Decisions: 2, Corrections: 0,
		Items: []TaskProgress{{
			TargetID: 6, Title: "Cache", Stage: "review", Now: "Run tests", SinceChange: time.Hour, SessionID: 9,
			NowSince: at, Stalled: true, LongCall: true, StalledSince: at, RestartedAt: at.Add(31 * time.Minute),
			Line:   &LineState{MessageID: 51, SessionID: 9, State: "queued", Reason: "agent_busy", QueuedAt: at},
			Rounds: []Round{{Start: at}},
			Serves: []int64{11, 13},
			Changes: TaskChanges{PR: 42, PRState: "open", Branch: "feature/cache", Additions: &adds, Deletions: &dels,
				Commits: []string{"a41c2f0", "9b0e1d3"}},
		},
			blocked(20, "On hold", watchmanblock.Block{Row: watchmanblock.RowHold, Lines: []string{"You put this task on hold."},
				Buttons: []button{watchmanblock.ButtonGoOn}}),
			blocked(21, "Stopped", watchmanblock.Block{Row: watchmanblock.RowStop, NeedsOwner: true, Lines: []string{"Run this command?"},
				Note: "The agent did not use it in time.", Buttons: []button{watchmanblock.ButtonAllow, watchmanblock.ButtonDeny},
				ItemID: 31, Command: "git send-pack origin trial", ShowCommand: true, Reason: "Stopped at 08:00: a push that skips the checks"}),
			blocked(22, "Which pull request", watchmanblock.Block{Row: watchmanblock.RowStop, NeedsOwner: true, Lines: []string{"The agent did not say which pull request."},
				Buttons: []button{watchmanblock.ButtonDeny}, Prefill: "Name the pull request.", ItemID: 32, Command: "gh pr merge",
				Reason: "Stopped at 08:00: a change of the main branch or a merge"}),
			blocked(23, "Asked", watchmanblock.Block{Row: watchmanblock.RowAsk, NeedsOwner: true, Lines: []string{"Which folder should the trial run use?"},
				Buttons: []button{watchmanblock.ButtonAnswer}, AskID: 41}),
			blocked(24, "Item", watchmanblock.Block{Row: watchmanblock.RowItem, NeedsOwner: true, Lines: []string{"Start the trial run tonight?"},
				Buttons: []button{watchmanblock.ButtonDecide}, ItemID: 33}),
			blocked(25, "Step", watchmanblock.Block{Row: watchmanblock.RowStep, NeedsOwner: true, Lines: []string{"Connect the test share on this Mac."},
				Buttons: []button{watchmanblock.ButtonDone, watchmanblock.ButtonCant}, AgentWords: "The share needs your password."}),
			blocked(26, "Waits", watchmanblock.Block{Row: watchmanblock.RowWait, Lines: []string{"Waits for #25, Step."}, Note: "Goes on by itself.",
				Buttons: []button{}, OnTarget: 25}),
			blocked(27, "Nobody said", watchmanblock.Block{Row: watchmanblock.RowNoWords, NeedsOwner: true, Lines: []string{"The agent did not say what it needs."},
				Buttons: []button{watchmanblock.ButtonAsk, watchmanblock.ButtonUnblock}}),
			blocked(28, "Wait is over", watchmanblock.Block{Row: watchmanblock.RowWait, NeedsOwner: true, Lines: []string{"Is this still waiting? The vendor answers"},
				Buttons: []button{watchmanblock.ButtonGoOn, watchmanblock.ButtonKeep}}),
			blocked(29, "Nobody at work", watchmanblock.Block{Row: watchmanblock.RowHold, Lines: []string{"You put this task on hold."},
				Buttons: []button{watchmanblock.ButtonStartAgain}, StartVerb: "go-on"}),
			blocked(30, "Not read", watchmanblock.Block{Row: watchmanblock.RowStop, NeedsOwner: true, Lines: []string{"Merge pull request #48?"},
				Note:    "Pull request #48 is not read yet. Watchtower's background service may be off.",
				Buttons: []button{watchmanblock.ButtonRetry, watchmanblock.ButtonDeny}, ItemID: 34, Command: "gh pr merge 48",
				Reason: "Stopped at 08:00: a change of the main branch or a merge"}),
			blocked(31, "Cannot say", watchmanblock.Block{Row: watchmanblock.RowNoWords, NeedsOwner: true,
				Lines: []string{"The agent cannot say what it needs. What should it do?"}, Buttons: []button{watchmanblock.ButtonSend}}),
			blocked(32, "Answered", watchmanblock.Block{Row: watchmanblock.RowStep, Lines: []string{"You answered. The agent goes on."},
				Buttons: []button{}}),
		},
		Timeline:      []TimelineEvent{{At: at, Kind: "status", Text: "Cache: Code → Review", Ref: "target:6"}},
		RootSessionID: 9, RootNow: "Run tests",
		Criteria: []CriterionProgress{
			{ID: 11, Tasks: 3, Merged: 3, WaitsFor: []int64{}, JudgedAfterMerge: true},
			{ID: 13, Tasks: 2, Merged: 1, WaitsFor: []int64{6}, Uncheckable: true},
		},
		HeldByRewrite: true,
		Elsewhere:     []ElsewhereTarget{{TargetID: 40, Title: "Export pipeline", OpenLeaves: 5, Clean: true}},
		RootLine:      &LineState{MessageID: 52, SessionID: 9, State: "failed", Reason: "not_running", QueuedAt: at},
	}
	got, err := json.Marshal(p)
	require.NoError(t, err)
	want, err := os.ReadFile(filepath.Join("testdata", "progress.json"))
	require.NoError(t, err)
	assert.JSONEq(t, string(want), string(got))
}

// The Mac drops a button it does not know: this fixture, which its tests read
// too, holds every one Go can send.
func TestProgressJSON_HoldsEveryButton(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("testdata", "progress.json"))
	require.NoError(t, err)
	var p Progress
	require.NoError(t, json.Unmarshal(raw, &p))
	seen := map[watchmanblock.Button]bool{}
	for _, item := range p.Items {
		if item.Block != nil {
			for _, b := range item.Block.Buttons {
				seen[b] = true
			}
		}
	}
	assert.ElementsMatch(t, watchmanblock.Buttons, slices.Collect(maps.Keys(seen)))
}
