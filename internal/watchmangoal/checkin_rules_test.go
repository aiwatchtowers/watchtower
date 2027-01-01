package watchmangoal_test

import (
	"fmt"
	"regexp"
	"slices"
	"testing"

	"watchtower/internal/orchestrator"
	"watchtower/internal/tools"
	"watchtower/internal/watchmangoal"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestCheckinRules_PromiseOnlyWhatTheToolsDo pins the check-in's words
// (spec 2026-12-29-watchman-manager §2.4): when it acts, on what, and which
// tools only file a card; it names no tool the turn does not have.
func TestCheckinRules_PromiseOnlyWhatTheToolsDo(t *testing.T) {
	for _, want := range []string{"scheduled check-in", "at most 8 lines", "«стоим, потому что X»",
		"name one only if it merged shortly before your last report and no report shown here has it",
		"Older reports may be cut from this chat", "never present an old merge as new"} {
		assert.Contains(t, watchmangoal.CheckinRules, want)
	}
	for _, want := range []string{"```owner-ask", "two to four short options", "Do not ask what an open ask in the digest already asks"} {
		assert.Contains(t, watchmangoal.CheckinAskRules, want)
	}
	assert.Equal(t, "The owner reran this check-in by hand and reads the reply in the chat: when you need their answer, "+
		"ask it in plain text at the end of the reply, with no fenced block.", watchmangoal.CheckinRerunAskRules)
	assert.NotContains(t, watchmangoal.CheckinRules, "owner-ask", "the fence is the daemon's run's only")

	for _, want := range []string{
		"This turn is the timer's, not the owner's",
		"Act only on what blocks the goal",
		"one action per problem",
		"only on sessions the data lists as armed",
		"watchman_goal_set and watchman_instruction_set file a card",
		"report every action as done, queued, refused or waiting for a card, from the tool's result",
		"one call per tool and subject in a check-in",
		"earlier calls of this slot are refused as already done: report their stored results",
		"A refusal that says a call did not run means it is not done: say so",
		"was interrupted, has an unknown result or is still executing means nobody knows yet whether it was done: say so and do not repeat it",
		"Any other failed call may be tried again",
		fmt.Sprintf("at most %d changes", orchestrator.CheckinBudget),
	} {
		assert.Contains(t, watchmangoal.CheckinToolRules, want)
	}
	for _, tool := range slices.Concat(orchestrator.CheckinActs, orchestrator.CheckinCards) {
		assert.Contains(t, watchmangoal.CheckinToolRules, tool, "every change a check-in can make is named")
	}
	assert.Contains(t, watchmangoal.CheckinRerunToolRules, "the owner's own turn")
	assert.Contains(t, watchmangoal.CheckinRerunToolRules, "report their stored results")
	assert.Contains(t, watchmangoal.CheckinRerunToolRules, "still executing, or whose error says it was interrupted or its result is unknown, "+
		"may or may not have been done: nobody knows yet, so say so and do not repeat it")
	assert.NotContains(t, watchmangoal.CheckinRerunToolRules, "refused", "no rule of the slot stops an owner's turn")
	assert.Contains(t, watchmangoal.CheckinNoToolRules, "cannot change or propose anything")

	// These are fields of the data and of an argument.
	allowed := append(checkinToolNames(t), "session_tree", "target_id", "tasks_elsewhere", "parent_id")
	for _, rules := range []string{watchmangoal.CheckinRules, watchmangoal.CheckinAskRules, watchmangoal.CheckinRerunAskRules,
		watchmangoal.CheckinToolRules, watchmangoal.CheckinRerunToolRules, watchmangoal.CheckinNoToolRules} {
		assert.NotContains(t, rules, "nothing changes by itself")
		assert.NotContains(t, rules, "refused in a check-in")
		for _, name := range regexp.MustCompile(`[a-z]+(?:_[a-z]+)+`).FindAllString(rules, -1) {
			assert.Contains(t, allowed, name, "the prompt names a tool the check-in does not have")
		}
	}
}

// checkinToolNames is every tool a check-in has: its acts, its cards and the
// reads of the Watchman surface its read gate lets through.
func checkinToolNames(t *testing.T) []string {
	t.Helper()
	acts := slices.Concat(orchestrator.CheckinActs, orchestrator.CheckinCards)
	gate := orchestrator.CheckinReadGate(orchestrator.Access{Origin: orchestrator.OriginWatchman})
	names := slices.Clone(acts)
	for _, tool := range tools.NarrowSurfaceTools(tools.SurfaceWatchman) {
		if !slices.Contains(acts, tool) && gate(tool) == nil {
			names = append(names, tool)
		}
	}
	require.Contains(t, names, "session_work")
	require.NotContains(t, names, "search_knowledge")
	return names
}
