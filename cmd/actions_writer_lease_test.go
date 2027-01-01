package cmd

import (
	"sort"
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/hub"
	"watchtower/internal/tools"
)

// writerLeaseInserts names, for every write tool of the full registry, whether it inserts a row the always-on hub journals
// under a bare id (owner ask #2739), so tools.Tool.NeedsWriterLease is set.
// A new write tool fails TestActionsWriterLeaseToolsAreClassified until it
// is listed here; internal/aoh/journal's
// TestAOHInsertToolsNeedTheWriterLease runs the local inserting ones and
// checks the flag against the rows they write. The rest are classified by
// reading their Execute (no insert into a table journalled under a bare id;
// builtin_tool_call runs the session's own command, not Execute): they
// write to another system (Jira, Linear, Slack, Confluence, a connector), a
// file, a table of another class or key (targets, automations,
// agent_actions), a Never table (workbench and watchman rows), or only
// update rows.
var writerLeaseInserts = map[string]bool{
	"create_track": true, // tracks
	"create_idea":  true, // ideas
	"remind_me":    true, // reminders

	"create_target": false, "create_jira_issue": false, "add_jira_comment": false, "transition_jira_issue": false,
	"assign_jira_issue": false, "update_jira_issue": false, "create_linear_issue": false, "add_linear_comment": false,
	"transition_linear_issue": false, "assign_linear_issue": false, "update_linear_issue": false,
	"connect_jira_board": false, "dismiss_tracks": false, "brief_context": false, "edit_confluence_page": false,
	"send_slack_message": false, "save_automation": false, "claude_ai_connector_call": false,
	"builtin_tool_call": false, "apply_track_action": false,
	"update_workbench": false, "add_workbench_source": false, "remove_workbench_source": false,
	"create_targets": false, "update_target": false, "add_comment": false, "resolve_comment": false,
	"ask_owner": false, "annotate_changes": false, "reply_review_comment": false, "answer_review_question": false,
	"withdraw_ask": false, "finish_session": false, "record_decision": false, "set_session_target": false,
	"send_to_session": false, "start_session": false, "suggest_workbench_folder": false, "set_cache_folder": false,
	"claim": false, "post_to_channel": false,
	"watchman_goal_set": false, "watchman_instruction_set": false, "watchman_agent_line": false, "watchman_decision_record": false,
	"watchman_criterion_tasks": false,
	"start_project_session":    false, "stop_session": false, "restart_session": false, "message_session": false,
	"answer_ask": false, "close_session": false, "watchman_channel_post": false,
	"propose_tuning_edit": false, "propose_inbox_route": false, "artifact_edit": false,
	"browser_grant": false, "browser_signin": false,
	"create_personal_targets": false, "update_personal_target": false, "delete_personal_target": false,
}

func TestActionsWriterLeaseToolsAreClassified(t *testing.T) {
	database, err := db.Open(":memory:")
	require.NoError(t, err)
	database.SetMaxOpenConns(1)
	defer database.Close()
	reg := buildToolRegistry(&config.Config{ActiveWorkspace: "test-ws"}, database)
	var runnable []string
	for _, tool := range reg.All() {
		if tool.Access != tools.AccessWrite {
			assert.False(t, tool.NeedsWriterLease, "%s is no write tool, yet NeedsWriterLease", tool.Name)
			continue
		}
		runnable = append(runnable, tool.Name)
		want, listed := writerLeaseInserts[tool.Name]
		if !assert.True(t, listed, "%s: say in writerLeaseInserts whether it inserts a row journalled under a bare id", tool.Name) {
			continue
		}
		assert.Equal(t, want, tool.NeedsWriterLease, "%s: NeedsWriterLease", tool.Name)
	}
	sort.Strings(runnable)
	for name := range writerLeaseInserts {
		assert.Contains(t, runnable, name, "writerLeaseInserts lists %s, which the registry no longer runs", name)
	}
}

// TestActions_InsertWaitsForTheLease (owner ask #2739): the Mac's own
// approve or apply of a chat proposal whose tool inserts a row journalled
// under a bare id is refused on a linked host without the writer lease —
// nothing written, the row as it was, no track — in plain words; with the
// lease, or unlinked, it runs; reject still runs without the lease, and
// another tool's kept-local row still applies.
func TestActions_InsertWaitsForTheLease(t *testing.T) {
	const trackArgs = `{"text":"Watch the acme launch","reason":"r"}`
	cases := []struct {
		name   string
		linked bool
		held   bool
		ok     bool
	}{
		{"linked, no lease", true, false, false},
		{"linked, lease held", true, true, true},
		{"unlinked", false, false, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			database := writeActionsConfig(t)
			hubDir := t.TempDir()
			if tc.linked {
				hubDir = aohHubDir(t, "")
			}
			t.Setenv(hub.EnvHubDir, hubDir)
			origHeld := aohHostHoldsLease
			aohHostHoldsLease = func() bool { return tc.held }
			t.Cleanup(func() { aohHostHoldsLease = origHeld })

			pending, err := database.InsertAgentAction(db.AgentAction{Tool: "create_track", ArgsJSON: trackArgs,
				Surface: "chat", ConversationID: 5})
			require.NoError(t, err)
			failed, err := database.InsertAgentAction(db.AgentAction{Tool: "create_track", ArgsJSON: trackArgs,
				Surface: "chat", ConversationID: 5, Status: "failed", Error: "boom"})
			require.NoError(t, err)
			rejectMe, err := database.InsertAgentAction(db.AgentAction{Tool: "create_track", ArgsJSON: trackArgs,
				Surface: "chat", ConversationID: 5})
			require.NoError(t, err)
			target, err := database.InsertAgentAction(db.AgentAction{Tool: "create_target",
				ArgsJSON: `{"text":"x","reason":"r"}`, Surface: "chat", ConversationID: 5})
			require.NoError(t, err)

			status := func(id int64) string {
				row, err := database.GetAgentAction(id)
				require.NoError(t, err)
				return row.Status
			}
			tracks := func() int {
				var n int
				require.NoError(t, database.QueryRow(`SELECT COUNT(*) FROM tracks`).Scan(&n))
				return n
			}

			_, approveErr := runActions(t, "approve", strconv.FormatInt(pending, 10), "--json")
			_, applyErr := runActions(t, "apply", strconv.FormatInt(failed, 10), "--json")
			if tc.ok {
				require.NoError(t, approveErr)
				require.NoError(t, applyErr)
				assert.Equal(t, "applied", status(pending))
				assert.Equal(t, "applied", status(failed))
				assert.Equal(t, 2, tracks())
			} else {
				require.ErrorIs(t, approveErr, errAOHInsertWaits)
				require.ErrorIs(t, applyErr, errAOHInsertWaits)
				assert.Contains(t, approveErr.Error(), "waits until this Mac has taken work back from the always-on host")
				assert.Equal(t, "pending", status(pending))
				assert.Equal(t, "failed", status(failed))
				assert.Equal(t, 0, tracks())
			}

			_, err = runActions(t, "reject", strconv.FormatInt(rejectMe, 10), "--json")
			require.NoError(t, err)
			assert.Equal(t, "rejected", status(rejectMe))
			_, err = runActions(t, "approve", strconv.FormatInt(target, 10), "--json")
			require.NoError(t, err)
			assert.Equal(t, "applied", status(target))
		})
	}
}

// TestActions_ForceReclaimWaitsForTheLease: apply --force on an interrupted
// (executing) create_track row whose lease is lost after withInsertFence's
// first check refuses at the reclaim, so the row stays executing and no
// track is written (review round 6).
func TestActions_ForceReclaimWaitsForTheLease(t *testing.T) {
	database := writeActionsConfig(t)
	t.Setenv(hub.EnvHubDir, aohHubDir(t, ""))
	origHeld := aohHostHoldsLease
	calls := 0
	aohHostHoldsLease = func() bool { calls++; return calls == 1 }
	t.Cleanup(func() { aohHostHoldsLease = origHeld })

	id, err := database.InsertAgentAction(db.AgentAction{Tool: "create_track",
		ArgsJSON: `{"text":"Watch the acme launch","reason":"r"}`, Surface: "chat", ConversationID: 5,
		Status: "executing"})
	require.NoError(t, err)

	_, err = runActions(t, "apply", strconv.FormatInt(id, 10), "--force", "--json")
	require.ErrorIs(t, err, errAOHInsertWaits)
	row, err := database.GetAgentAction(id)
	require.NoError(t, err)
	assert.Equal(t, "executing", row.Status)
	var n int
	require.NoError(t, database.QueryRow(`SELECT COUNT(*) FROM tracks`).Scan(&n))
	assert.Equal(t, 0, n)
}
