package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/chat"
	"watchtower/internal/chat/connectorpolicy"
	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/ownerconfirm"
	"watchtower/internal/tools"
)

// writeActionsConfig points flagConfig at a temp workspace whose DB path
// lives under a temp HOME (the writeFeaturesConfig precedent).
func writeActionsConfig(t *testing.T) *db.DB {
	t.Helper()
	// The suite may itself run under an agent; approve/apply refuse there
	// (AGENT-07). Unset, not empty: an empty WATCHTOWER_TERMINAL_SESSION_ID
	// reads as a malformed caller to `workbench cleanup` (PROJ-18).
	// t.Setenv registers the restore of the original value.
	for _, name := range agentEnvMarkers {
		t.Setenv(name, "")
		require.NoError(t, os.Unsetenv(name))
	}
	t.Setenv("HOME", t.TempDir())
	tmpDir := t.TempDir()
	configPath := filepath.Join(tmpDir, "config.yaml")
	require.NoError(t, os.WriteFile(configPath, []byte("active_workspace: test\n"), 0o600))
	original := flagConfig
	flagConfig = configPath
	t.Cleanup(func() { flagConfig = original })
	database, err := openDBFromConfig()
	require.NoError(t, err)
	t.Cleanup(func() { _ = database.Close() })
	return database
}

func runActions(t *testing.T, args ...string) (string, error) {
	t.Helper()
	var out bytes.Buffer
	rootCmd.SetOut(&out)
	rootCmd.SetErr(&out)
	rootCmd.SetArgs(append([]string{"actions"}, args...))
	err := rootCmd.Execute()
	rootCmd.SetArgs(nil)
	actionsFlagJSON = false
	actionsFlagStatus = ""
	actionsFlagConversation = 0
	actionsFlagSurface = ""
	actionsFlagForce = false
	actionsFlagPatch = ""
	actionsFlagArgsSHA256 = ""
	actionsFlagAlways = false
	actionsSettleFlagAutomation = 0
	actionsSettleFlagContentHash = ""
	return out.String(), err
}

func TestActions_ApproveExecutesCreateTarget(t *testing.T) {
	database := writeActionsConfig(t)
	id, err := database.InsertAgentAction(db.AgentAction{Tool: "create_target",
		ArgsJSON: `{"text":"Call Vasya","reason":"r","due":"2026-09-05T16:00"}`, Reason: "r", Surface: "main"})
	require.NoError(t, err)

	out, err := runActions(t, "approve", strconv.FormatInt(id, 10), "--json")
	require.NoError(t, err)
	var env struct {
		OK        bool `json:"ok"`
		AppliedOK bool `json:"applied_ok"`
		Action    struct {
			Status string          `json:"status"`
			Result json.RawMessage `json:"result"`
		} `json:"action"`
	}
	require.NoError(t, json.Unmarshal([]byte(out), &env), out)
	assert.True(t, env.OK)
	assert.True(t, env.AppliedOK)
	assert.Equal(t, "applied", env.Action.Status)
	assert.Contains(t, string(env.Action.Result), "target_id")

	targets, err := database.GetTargets(db.TargetFilter{})
	require.NoError(t, err)
	require.Len(t, targets, 1)
	assert.Equal(t, "Call Vasya", targets[0].Text)
}

// blockExecutingClaim makes Apply's claim UPDATE fail, which is the only way
// to reach "the decision persisted but Apply errored" from the CLI.
func blockExecutingClaim(t *testing.T, database *db.DB) {
	t.Helper()
	_, err := database.Exec(`CREATE TRIGGER block_executing BEFORE UPDATE OF status ON agent_actions
		WHEN NEW.status = 'executing' BEGIN SELECT RAISE(ABORT, 'claim blocked'); END`)
	require.NoError(t, err)
}

// Spec §8: exit 0 whenever the status change persisted, exit 1 only when
// nothing did. An approve whose Apply then errors HAS persisted — reporting a
// failed process for it would tell the Desktop the approval never happened.
func TestActions_ApproveEnvelopeSurvivesAnApplyError(t *testing.T) {
	database := writeActionsConfig(t)
	id, err := database.InsertAgentAction(db.AgentAction{Tool: "create_target",
		ArgsJSON: `{"text":"x","reason":"r"}`, Reason: "r"})
	require.NoError(t, err)
	blockExecutingClaim(t, database)

	out, err := runActions(t, "approve", strconv.FormatInt(id, 10), "--json")
	require.NoError(t, err, "the pending → approved flip committed → exit 0")
	assert.Contains(t, out, `"applied_ok": false`)
	assert.Contains(t, out, `"status": "approved"`)
	assert.Contains(t, out, "claim blocked")

	// The bare `apply` path persists nothing of its own, so its failure IS the
	// outcome and must exit non-zero.
	_, err = runActions(t, "apply", strconv.FormatInt(id, 10), "--json")
	assert.Error(t, err)
}

// A row stranded in `executing` by an apply whose process died is refused, so
// an external write is never re-sent on a guess; --force reclaims it.
func TestActions_ApplyForceReclaimsAnInterruptedApply(t *testing.T) {
	database := writeActionsConfig(t)
	id, err := database.InsertAgentAction(db.AgentAction{Tool: "create_target",
		ArgsJSON: `{"text":"Call Vasya","reason":"r"}`, Reason: "r", Status: "executing"})
	require.NoError(t, err)

	_, err = runActions(t, "apply", strconv.FormatInt(id, 10), "--json")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "--force")

	out, err := runActions(t, "apply", strconv.FormatInt(id, 10), "--force", "--json")
	require.NoError(t, err)
	assert.Contains(t, out, `"applied_ok": true`)
	assert.Contains(t, out, `"status": "applied"`)

	targets, err := database.GetTargets(db.TargetFilter{})
	require.NoError(t, err)
	require.Len(t, targets, 1)
}

// Spec §5 promises the CLI warns as the card does before an external retry.
func TestActions_ApplyWarnsBeforeRetryingAnExternalAction(t *testing.T) {
	database := writeActionsConfig(t)
	id, err := database.InsertAgentAction(db.AgentAction{Tool: "create_jira_issue", External: true,
		ArgsJSON: `{"project_key":"ABC","issue_type":"Task","summary":"s","reason":"r"}`,
		Status:   "failed", Error: "boom"})
	require.NoError(t, err)

	out, err := runActions(t, "apply", strconv.FormatInt(id, 10), "--json")
	require.NoError(t, err)
	assert.Contains(t, out, `"warning"`)
	assert.Contains(t, out, "check Jira for a duplicate")

	// The retry failed the same way (no Jira account), so the row is `failed`
	// again — and the human face carries the same warning.
	out, err = runActions(t, "apply", strconv.FormatInt(id, 10))
	require.NoError(t, err)
	assert.Contains(t, out, "check Jira for a duplicate")

	// A local action's retry says nothing of the sort.
	localID, err := database.InsertAgentAction(db.AgentAction{Tool: "create_target",
		ArgsJSON: `{"text":"x","reason":"r"}`, Status: "failed"})
	require.NoError(t, err)
	out, err = runActions(t, "apply", strconv.FormatInt(localID, 10), "--json")
	require.NoError(t, err)
	assert.NotContains(t, out, "check Jira")
}

func TestActions_RejectAndTerminalStates(t *testing.T) {
	database := writeActionsConfig(t)
	_, err := database.InsertAgentAction(db.AgentAction{Tool: "create_target", ArgsJSON: `{"text":"x","reason":"r"}`})
	require.NoError(t, err)

	out, err := runActions(t, "reject", "1", "--json")
	require.NoError(t, err)
	assert.Contains(t, out, `"status": "rejected"`)

	// AGENT-05: rejected is terminal — approve and apply both refuse.
	_, err = runActions(t, "approve", "1", "--json")
	assert.Error(t, err)
	_, err = runActions(t, "apply", "1", "--json")
	assert.Error(t, err)
}

// TestActions_RejectClosesAFailedRow (board #1237): `actions reject` on a
// failed row closes it (rejected, its error kept), so a failure the owner
// will not retry leaves the Inbox; an applied row stays refused.
func TestActions_RejectClosesAFailedRow(t *testing.T) {
	database := writeActionsConfig(t)
	// No Jira account connected → Execute fails at ResolveJiraAccount.
	_, err := database.InsertAgentAction(db.AgentAction{Tool: "create_jira_issue", External: true,
		ArgsJSON: `{"project_key":"ABC","issue_type":"Task","summary":"s","reason":"r"}`})
	require.NoError(t, err)
	out, err := runActions(t, "approve", "1", "--json")
	require.NoError(t, err)
	require.Contains(t, out, `"status": "failed"`)

	out, err = runActions(t, "reject", "1", "--json")
	require.NoError(t, err)
	assert.Contains(t, out, `"status": "rejected"`)
	row, err := database.GetAgentAction(1)
	require.NoError(t, err)
	assert.NotEmpty(t, row.Error, "the failure stays on the record")

	_, err = runActions(t, "apply", "1", "--json")
	assert.Error(t, err, "rejected is terminal")

	_, err = database.InsertAgentAction(db.AgentAction{Tool: "create_target", ArgsJSON: `{"text":"x","reason":"r"}`, Status: "applied"})
	require.NoError(t, err)
	_, err = runActions(t, "reject", "2", "--json")
	assert.ErrorContains(t, err, "is applied, cannot reject it")
}

// TestAgent07_CloseOfAFailedRowRefusedUnderAgent (review of #1237): closing
// a failed row with `actions reject` is an owner gesture like `actions
// dismiss` — refused under every marker, the row still failed; a pending
// row's reject stays open there.
func TestAgent07_CloseOfAFailedRowRefusedUnderAgent(t *testing.T) {
	for _, marker := range agentEnvMarkers {
		t.Run(marker, func(t *testing.T) {
			database := writeActionsConfig(t)
			failed, err := database.InsertAgentAction(db.AgentAction{Tool: "create_target",
				ArgsJSON: `{"text":"x","reason":"r"}`, Reason: "r", Surface: "main", Status: "failed"})
			require.NoError(t, err)
			pending, err := database.InsertAgentAction(db.AgentAction{Tool: "create_target",
				ArgsJSON: `{"text":"y","reason":"r"}`, Reason: "r", Surface: "main"})
			require.NoError(t, err)
			t.Setenv(marker, "1")

			_, err = runActions(t, "reject", strconv.FormatInt(failed, 10), "--json")
			require.Error(t, err)
			assert.Contains(t, err.Error(), marker)
			row, err := database.GetAgentAction(failed)
			require.NoError(t, err)
			assert.Equal(t, "failed", row.Status)

			out, err := runActions(t, "reject", strconv.FormatInt(pending, 10), "--json")
			require.NoError(t, err)
			assert.Contains(t, out, `"status": "rejected"`)
		})
	}
}

func TestActions_ApproveWithFailingToolExitsZeroWithAppliedFalse(t *testing.T) {
	database := writeActionsConfig(t)
	// No Jira account connected → Execute fails at ResolveJiraAccount.
	_, err := database.InsertAgentAction(db.AgentAction{Tool: "create_jira_issue", External: true,
		ArgsJSON: `{"project_key":"ABC","issue_type":"Task","summary":"s","reason":"r"}`})
	require.NoError(t, err)

	out, err := runActions(t, "approve", "1", "--json")
	require.NoError(t, err, "status change persisted → exit 0 (the recap_ok precedent)")
	assert.Contains(t, out, `"applied_ok": false`)
	assert.Contains(t, out, `"status": "failed"`)

	// Retry from failed is allowed (and fails again the same way).
	out, err = runActions(t, "apply", "1", "--json")
	require.NoError(t, err)
	assert.Contains(t, out, `"status": "failed"`)
}

func TestActions_TrustAndTools(t *testing.T) {
	writeActionsConfig(t)
	_, err := runActions(t, "trust", "create_jira_issue", "execute")
	assert.Error(t, err, "AGENT-03: external tools can never execute without approval")

	_, err = runActions(t, "trust", "create_target", "execute")
	require.NoError(t, err)

	out, err := runActions(t, "tools", "--json")
	require.NoError(t, err)
	var listed []struct {
		Name           string            `json:"name"`
		External       bool              `json:"external"`
		Trust          string            `json:"trust"`
		Surfaces       []string          `json:"surfaces"`
		TrustBySurface map[string]string `json:"trust_by_surface"`
	}
	require.NoError(t, json.Unmarshal([]byte(out), &listed), out)
	byName := map[string]int{}
	for i, l := range listed {
		byName[l.Name] = i
	}
	// Without --surface the chats (every chat surface since spec 2026-12-03
	// §1) execute; the automation surface keeps ask (set only when named), so
	// the one-level summary is "mixed".
	assert.Equal(t, map[string]string{"main": "execute", "target": "execute", tools.AutomationEditorSurface: "execute", tools.SurfaceInboxTuning: "execute", "reaction": "execute", tools.AutomationSurface: "ask"},
		listed[byName["create_target"]].TrustBySurface)
	assert.Equal(t, "mixed", listed[byName["create_target"]].Trust)
	assert.True(t, listed[byName["create_jira_issue"]].External)
	assert.Equal(t, "ask", listed[byName["create_jira_issue"]].Trust)
	assert.ElementsMatch(t, append(tools.AllChatSurfaces(), "reaction", tools.AutomationSurface),
		listed[byName["create_jira_issue"]].Surfaces)

	out, err = runActions(t, "tools", "--surface", "target", "--json")
	require.NoError(t, err)
	assert.Contains(t, out, `"create_target"`, "every chat carries main's set (spec 2026-12-03 §1)")
	out, err = runActions(t, "tools", "--surface", "project", "--json")
	require.NoError(t, err)
	assert.NotContains(t, out, `"create_target"`)
}

// Trust is per (tool, surface) (target 167): without --surface the CLI sets
// every chat surface the tool is on — never the automation surface, which is
// set only when named (spec 2026-10-14 §6.2) —; --surface sets one; the
// listing shows each.
func TestActions_TrustPerSurface(t *testing.T) {
	database := writeActionsConfig(t)
	type row struct {
		Name           string            `json:"name"`
		Trust          string            `json:"trust"`
		TrustBySurface map[string]string `json:"trust_by_surface"`
	}
	listCreateTarget := func(args ...string) row {
		out, err := runActions(t, append([]string{"tools", "--json"}, args...)...)
		require.NoError(t, err)
		var listed []row
		require.NoError(t, json.Unmarshal([]byte(out), &listed), out)
		for _, l := range listed {
			if l.Name == "create_target" {
				return l
			}
		}
		t.Fatalf("create_target not listed: %s", out)
		return row{}
	}

	_, err := runActions(t, "trust", "create_target", "execute")
	require.NoError(t, err)
	got := listCreateTarget()
	assert.Equal(t, "mixed", got.Trust)
	assert.Equal(t, map[string]string{"main": "execute", "target": "execute", tools.AutomationEditorSurface: "execute", tools.SurfaceInboxTuning: "execute", "reaction": "execute", tools.AutomationSurface: "ask"},
		got.TrustBySurface)
	assert.Equal(t, "execute", listCreateTarget("--surface", "main").Trust)

	_, err = runActions(t, "trust", "create_target", "ask", "--surface", "main")
	require.NoError(t, err)
	got = listCreateTarget()
	assert.Equal(t, "mixed", got.Trust)
	assert.Equal(t, map[string]string{"main": "ask", "target": "execute", tools.AutomationEditorSurface: "execute", tools.SurfaceInboxTuning: "execute", "reaction": "execute", tools.AutomationSurface: "ask"},
		got.TrustBySurface)
	assert.Equal(t, "execute", listCreateTarget("--surface", "reaction").Trust)
	trust, err := database.GetToolTrust("create_target", "main")
	require.NoError(t, err)
	assert.Equal(t, "ask", trust)

	_, err = runActions(t, "trust", "create_target", "execute", "--surface", "project")
	require.ErrorIs(t, err, tools.ErrSurfaceNotOffered, "create_target is not on the workbench surface")
}

// The workbench surface is no trust place (target 167, DEV-06): the listing
// leaves it out of trust_by_surface, and the CLI refuses to set it.
func TestActions_WorkbenchSurfaceIsNoTrustPlace(t *testing.T) {
	writeActionsConfig(t)
	out, err := runActions(t, "tools", "--json")
	require.NoError(t, err)
	var listed []struct {
		Name           string            `json:"name"`
		Surfaces       []string          `json:"surfaces"`
		TrustBySurface map[string]string `json:"trust_by_surface"`
	}
	require.NoError(t, json.Unmarshal([]byte(out), &listed), out)
	var onWorkbench, onlyWorkbench string
	for _, l := range listed {
		for _, s := range l.Surfaces {
			if s != tools.WorkbenchSurface {
				continue
			}
			onWorkbench = l.Name
			if len(l.Surfaces) == 1 {
				onlyWorkbench = l.Name
			}
			assert.NotContains(t, l.TrustBySurface, tools.WorkbenchSurface, l.Name)
		}
	}
	require.NotEmpty(t, onWorkbench, "some listed tool is on the workbench surface: %s", out)

	_, err = runActions(t, "trust", onWorkbench, "ask", "--surface", tools.WorkbenchSurface)
	require.ErrorIs(t, err, tools.ErrSurfaceNotOffered)
	if onlyWorkbench != "" {
		_, err = runActions(t, "trust", onlyWorkbench, "ask")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "always apply in their own workbench")
	}
}

// Settings → Assistant tools draws a switch per listed surface, and trust is a
// write-tool setting: the listing carries write tools only — none of the
// automation-only reads. The automation surface is a trust place since
// Automations P2 (spec §6.2), so a write tool lists it exactly when it has a
// trust level there. `actions trust` refuses a read tool, with or without
// --surface, and a surface the write tool is not on; nothing is written.
func TestActions_ToolsListsOnlyTrustableTools(t *testing.T) {
	database := writeActionsConfig(t)
	out, err := runActions(t, "tools", "--json")
	require.NoError(t, err)
	var listed []struct {
		Name           string            `json:"name"`
		Access         string            `json:"access"`
		Surfaces       []string          `json:"surfaces"`
		TrustBySurface map[string]string `json:"trust_by_surface"`
	}
	require.NoError(t, json.Unmarshal([]byte(out), &listed), out)
	require.NotEmpty(t, listed)
	onAutomation := 0
	for _, l := range listed {
		assert.Equal(t, string(tools.AccessWrite), l.Access, "%s: only write tools take trust", l.Name)
		_, trusted := l.TrustBySurface[tools.AutomationSurface]
		assert.Equal(t, slices.Contains(l.Surfaces, tools.AutomationSurface), trusted,
			"%s: the automation surface is listed exactly when it carries a trust level", l.Name)
		if trusted {
			onAutomation++
		}
	}
	assert.Equal(t, len(automationWriteSurfaces), onAutomation,
		"exactly the ten write tools carry an automation trust level")
	for _, name := range []string{"list_emails", "get_email", "list_inbox", "get_writing_style", "list_messages"} {
		assert.NotContains(t, out, `"`+name+`"`, "%s is a read tool", name)
	}

	for _, args := range [][]string{
		{"trust", "get_writing_style", "execute"},
		{"trust", "get_writing_style", "ask", "--surface", "main"},
		{"trust", "list_emails", "execute", "--surface", tools.AutomationSurface},
	} {
		_, err = runActions(t, args...)
		require.ErrorIs(t, err, tools.ErrNotWritable, args)
	}
	// brief_context is reaction-only and never offered to automations.
	_, err = runActions(t, "trust", "brief_context", "execute", "--surface", tools.AutomationSurface)
	require.ErrorIs(t, err, tools.ErrSurfaceNotOffered)
	var rows int
	require.NoError(t, database.QueryRow(`SELECT COUNT(*) FROM tool_trust
		WHERE surface = ? OR tool IN ('get_writing_style', 'list_emails')`, tools.AutomationSurface).Scan(&rows))
	assert.Zero(t, rows, "no refused trust call writes a row")
}

// Settings → Assistant tools shows an Automations switch for each of the ten
// write tools (Automations P2, spec 2026-10-14 §6.2 step 4): `actions tools
// --json` lists trust_by_surface.automation for every one, "ask" by default;
// a local tool takes execute there only when --surface automation is named.
func TestActionsTools_ListsAutomationTrust(t *testing.T) {
	writeActionsConfig(t)
	local := []string{"create_target", "create_idea", "create_track", "remind_me"}
	for _, name := range local {
		_, err := runActions(t, "trust", name, "execute", "--surface", tools.AutomationSurface)
		require.NoError(t, err, name)
	}
	_, err := runActions(t, "trust", "send_slack_message", "execute", "--surface", tools.AutomationSurface)
	require.ErrorIs(t, err, tools.ErrExternalExecute)

	byName := listedAutomationTrust(t)
	for name := range automationWriteSurfaces {
		trust, ok := byName[name]
		require.True(t, ok, "%s lists no automation trust", name)
		want := string(tools.TrustAsk)
		if slices.Contains(local, name) {
			want = string(tools.TrustExecute)
		}
		assert.Equal(t, want, trust, name)
	}
	for _, name := range []string{"connect_jira_board", "dismiss_tracks", "edit_confluence_page", "brief_context"} {
		_, ok := byName[name]
		assert.False(t, ok, "%s is never offered to automations", name)
	}
}

// An execute set without --surface is meant for the chats: on a real tool
// offered to automations it writes every chat surface but never
// tool_trust(<tool>, 'automation') — automation-wide trust is set only when
// named (trustTargetSurfaces, spec §6.2).
func TestActionsTrust_WithoutSurfaceLeavesAutomationAsk(t *testing.T) {
	database := writeActionsConfig(t)
	// create_track is seeded at ask on both chat surfaces (00065, 00112), so
	// the execute below is what flips them.
	countExecute := func() int {
		var n int
		require.NoError(t, database.QueryRow(`SELECT COUNT(*) FROM tool_trust
			WHERE tool = 'create_track' AND trust = 'execute'`).Scan(&n))
		return n
	}
	require.Zero(t, countExecute(), "create_track starts at ask")

	out, err := runActions(t, "trust", "create_track", "execute")
	require.NoError(t, err)
	assert.Contains(t, out, "create_track: trust = execute on main, target, automation_editor, inbox_tuning, reaction\n")

	var rows int
	require.NoError(t, database.QueryRow(`SELECT COUNT(*) FROM tool_trust
		WHERE tool = 'create_track' AND surface = ?`, tools.AutomationSurface).Scan(&rows))
	assert.Zero(t, rows, "no automation trust row without --surface automation")
	assert.Equal(t, 5, countExecute(), "every chat surface and the reaction path execute")
	assert.Equal(t, string(tools.TrustAsk), listedAutomationTrust(t)["create_track"])
}

// listedAutomationTrust is trust_by_surface.automation per tool from
// `actions tools --json`, for the tools that carry one.
func listedAutomationTrust(t *testing.T) map[string]string {
	t.Helper()
	out, err := runActions(t, "tools", "--json")
	require.NoError(t, err)
	var listed []struct {
		Name           string            `json:"name"`
		TrustBySurface map[string]string `json:"trust_by_surface"`
	}
	require.NoError(t, json.Unmarshal([]byte(out), &listed), out)
	byName := map[string]string{}
	for _, l := range listed {
		if trust, ok := l.TrustBySurface[tools.AutomationSurface]; ok {
			byName[l.Name] = trust
		}
	}
	return byName
}

// The Desktop's Settings toggle locks a tool on always_ask (AGENT-03).
func TestActions_ToolsJSONMarksAlwaysAsk(t *testing.T) {
	writeActionsConfig(t)
	_, err := runActions(t, "trust", "dismiss_tracks", "execute")
	assert.Error(t, err, "a bulk dismiss can never execute without approval")

	out, err := runActions(t, "tools", "--json")
	require.NoError(t, err)
	var listed []struct {
		Name      string `json:"name"`
		AlwaysAsk bool   `json:"always_ask"`
	}
	require.NoError(t, json.Unmarshal([]byte(out), &listed), out)
	alwaysAsk := map[string]bool{}
	for _, l := range listed {
		alwaysAsk[l.Name] = l.AlwaysAsk
	}
	assert.True(t, alwaysAsk["dismiss_tracks"])
	assert.False(t, alwaysAsk["create_track"])
}

func TestActions_ListAndShow(t *testing.T) {
	database := writeActionsConfig(t)
	_, _ = database.InsertAgentAction(db.AgentAction{Tool: "create_target", ArgsJSON: `{"text":"a","reason":"r"}`, ConversationID: 5})
	_, _ = database.InsertAgentAction(db.AgentAction{Tool: "create_target", ArgsJSON: `{"text":"b","reason":"r"}`, ConversationID: 6})

	out, err := runActions(t, "list", "--conversation", "5", "--json")
	require.NoError(t, err)
	assert.Contains(t, out, `"text": "a"`)
	assert.NotContains(t, out, `"text": "b"`)

	out, err = runActions(t, "show", "2", "--json")
	require.NoError(t, err)
	assert.Contains(t, out, `"conversation_id": 6`)

	_, err = runActions(t, "show", "99", "--json")
	assert.Error(t, err)
}

// `approve --patch` (#166): the owner's card edits land with the approval in
// one write, and Apply runs exactly the edited args. With no Slack token in
// this test workspace the send itself fails at the token read — after the
// approval, before any network call.
func TestActions_ApprovePatchSavesTheEditWithTheDecision(t *testing.T) {
	database := writeActionsConfig(t)
	acct, err := database.CreateSlackAccount(db.SlackAccount{TeamName: "Acme", TeamDomain: "acme"})
	require.NoError(t, err)
	target := `{"account_id":` + strconv.FormatInt(acct, 10) + `,"workspace":"Acme","channel_id":"CGEN","label":"#general"}`
	id, err := database.InsertAgentAction(db.AgentAction{Tool: "send_slack_message", External: true, Surface: "main",
		ArgsJSON: `{"channel":"#general","text":"draft","reason":"r","candidates":[` + target + `]}`, Reason: "r"})
	require.NoError(t, err)

	// Not ready: no workspace chosen yet — refused, row untouched.
	_, err = runActions(t, "approve", strconv.FormatInt(id, 10), "--json")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "choose the workspace")
	row, err := database.GetAgentAction(id)
	require.NoError(t, err)
	assert.Equal(t, "pending", row.Status)

	out, err := runActions(t, "approve", strconv.FormatInt(id, 10), "--patch", `{"text":"edited","candidate":0}`, "--json")
	require.NoError(t, err, out)
	assert.Contains(t, out, `"applied_ok": false`)
	assert.Contains(t, out, "has no token")
	row, err = database.GetAgentAction(id)
	require.NoError(t, err)
	assert.Equal(t, "failed", row.Status)
	assert.Contains(t, row.ArgsJSON, `"text":"edited"`)
	assert.Contains(t, row.ArgsJSON, `"target":{`)

	// A retry warns in Slack's terms, not Jira's.
	out, err = runActions(t, "apply", strconv.FormatInt(id, 10), "--json")
	require.NoError(t, err, out)
	assert.Contains(t, out, "already reached Slack")
	_, err = runActions(t, "approve", strconv.FormatInt(id, 10), "--patch", `{"text":"late"}`, "--json")
	require.Error(t, err, "a decided row takes no edits")
}

// AGENT-07 (owner decision 2026-10-14, ask #106): under an AI agent's shell
// the CLI never approves, applies or grants execute trust — an agent must not
// approve its own proposal. Reject and the read verbs stay open.
func TestAgent07_CLIApproveRefusedUnderAgent(t *testing.T) {
	// A child an automation run starts is an agent too (spec 2026-10-14
	// §10, §14.3): the marker list carries its variable.
	require.Contains(t, agentEnvMarkers, "WATCHTOWER_AUTOMATION_RUN_ID")
	// Copilot CLI's processes carry COPILOT_CLI=1 (harness Copilot, #3035).
	require.Contains(t, agentEnvMarkers, "COPILOT_CLI")
	// OpenCode's shell tool names OPENCODE_SESSION_ID as its commands'
	// variable (harness OpenCode, #3625).
	require.Contains(t, agentEnvMarkers, "OPENCODE_SESSION_ID")
	for _, marker := range agentEnvMarkers {
		t.Run(marker, func(t *testing.T) {
			database := writeActionsConfig(t)
			pending, err := database.InsertAgentAction(db.AgentAction{Tool: "create_target",
				ArgsJSON: `{"text":"x","reason":"r"}`, Reason: "r", Surface: "main"})
			require.NoError(t, err)
			approved, err := database.InsertAgentAction(db.AgentAction{Tool: "create_target",
				ArgsJSON: `{"text":"y","reason":"r"}`, Reason: "r", Surface: "main", Status: "approved"})
			require.NoError(t, err)
			unknown, err := database.InsertAgentAction(db.AgentAction{Tool: "claude_ai_connector_call",
				External: true, ArgsJSON: sessionCallArgs, Reason: "r", Surface: "main", Status: "executing"})
			require.NoError(t, err)
			ok, err := database.TransitionAgentAction(unknown, []string{"executing"}, "failed", "",
				"session ended while the call ran; outcome unknown")
			require.NoError(t, err)
			require.True(t, ok)
			t.Setenv(marker, "1")

			_, err = runActions(t, "approve", strconv.FormatInt(pending, 10), "--json")
			require.Error(t, err)
			assert.Contains(t, err.Error(), marker)
			assert.Contains(t, err.Error(), "the owner decides in Watchtower Desktop (or runs this from a plain Terminal)",
				"the refusal says where the decision can be made")
			_, err = runActions(t, "apply", strconv.FormatInt(approved, 10), "--json")
			require.Error(t, err)
			_, err = runActions(t, "trust", "create_target", "execute")
			require.Error(t, err)
			_, err = runActions(t, "dismiss", strconv.FormatInt(unknown, 10), "--json")
			require.Error(t, err, "only the owner dismisses an unknown outcome")
			assert.Contains(t, err.Error(), marker)
			var dismissedAt string
			require.NoError(t, database.QueryRow(`SELECT dismissed_at FROM agent_actions WHERE id = ?`, unknown).
				Scan(&dismissedAt))
			assert.Empty(t, dismissedAt)

			for id, want := range map[int64]string{pending: "pending", approved: "approved"} {
				row, err := database.GetAgentAction(id)
				require.NoError(t, err)
				assert.Equal(t, want, row.Status)
			}
			targets, err := database.GetTargets(db.TargetFilter{})
			require.NoError(t, err)
			assert.Empty(t, targets, "nothing executed")
			trust, err := database.GetToolTrust("create_target", "main")
			require.NoError(t, err)
			assert.Equal(t, "ask", trust)

			_, err = runActions(t, "trust", "create_target", "ask")
			require.NoError(t, err, "lowering trust stays open")
			_, err = runActions(t, "reject", strconv.FormatInt(pending, 10), "--json")
			require.NoError(t, err, "a reject is harmless and stays open")
		})
	}
}

// --args-sha256 binds the approve to the args the card showed.
func TestActions_ApproveArgsSHA256MustMatchTheStoredArgs(t *testing.T) {
	database := writeActionsConfig(t)
	args := `{"text":"Call Vasya","reason":"r"}`
	id, err := database.InsertAgentAction(db.AgentAction{Tool: "create_target", ArgsJSON: args, Reason: "r", Surface: "main"})
	require.NoError(t, err)

	_, err = runActions(t, "approve", strconv.FormatInt(id, 10), "--args-sha256", tools.ArgsSHA256(`{"text":"other","reason":"r"}`), "--json")
	require.Error(t, err)
	row, err := database.GetAgentAction(id)
	require.NoError(t, err)
	assert.Equal(t, "pending", row.Status)

	out, err := runActions(t, "approve", strconv.FormatInt(id, 10), "--args-sha256", tools.ArgsSHA256(args), "--json")
	require.NoError(t, err)
	assert.Contains(t, out, `"status": "applied"`)
}

// An execute set without --surface is meant for the chats: it must not also
// auto-apply every automation's calls of the tool. The automation surface is
// set only when named (spec §6.2 step 4 stays reachable explicitly).
func TestActionsTrust_FanOutSkipsAutomation(t *testing.T) {
	write := func(surfaces ...string) *tools.Tool {
		return &tools.Tool{Name: "fake_write", Access: tools.AccessWrite, Surfaces: surfaces}
	}
	cases := []struct {
		name    string
		tool    *tools.Tool
		flag    string
		want    []string
		wantErr string
	}{
		{name: "fan-out leaves automation out", tool: write("main", "reaction", tools.AutomationSurface, tools.WorkbenchSurface),
			want: []string{"main", "reaction"}},
		{name: "explicit automation", tool: write("main", tools.AutomationSurface), flag: tools.AutomationSurface,
			want: []string{tools.AutomationSurface}},
		{name: "automation-only tool needs the flag", tool: write(tools.AutomationSurface),
			wantErr: "pass --surface automation"},
		{name: "workbench-only tool", tool: write(tools.WorkbenchSurface), wantErr: "always apply in their own workbench"},
		{name: "surface-less tool", tool: write(), wantErr: "names no surface"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := trustTargetSurfaces(tc.tool, tc.flag)
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
}

const sessionCallArgs = `{"server":"claude.ai Connector A","tool":"send_mail","input":{"body":"hi"},"reason":"r"}`

// A session-applied row (#737): approve records the owner's decision with the
// usual envelope and stops at `approved` — the chat session claims and runs
// it; the CLI never does.
func TestActions_ApproveSessionCallDoesNotApply(t *testing.T) {
	database := writeActionsConfig(t)
	id, err := database.InsertAgentAction(db.AgentAction{Tool: "claude_ai_connector_call", External: true,
		ArgsJSON: sessionCallArgs, Reason: "r", Surface: "main", ConversationID: 7})
	require.NoError(t, err)

	out, err := runActions(t, "approve", strconv.FormatInt(id, 10), "--patch", `{"input":{"body":"edited"}}`,
		"--args-sha256", tools.ArgsSHA256(sessionCallArgs), "--json")
	require.NoError(t, err, out)
	var env struct {
		OK        bool   `json:"ok"`
		AppliedOK bool   `json:"applied_ok"`
		Error     string `json:"error"`
		Action    struct {
			Status string `json:"status"`
		} `json:"action"`
	}
	require.NoError(t, json.Unmarshal([]byte(out), &env), out)
	assert.True(t, env.OK)
	assert.False(t, env.AppliedOK)
	assert.Empty(t, env.Error)
	assert.Equal(t, "approved", env.Action.Status)
	row, err := database.GetAgentAction(id)
	require.NoError(t, err)
	assert.Equal(t, "approved", row.Status)
	assert.Contains(t, row.ArgsJSON, `"edited"`)
	assert.Empty(t, row.AppliedAt)

	out, err = runActions(t, "tools", "--json")
	require.NoError(t, err)
	assert.NotContains(t, out, "claude_ai_connector_call", "no Settings trust switch for a session call")
}

// `actions apply` — with or without --force — never runs a session call and
// writes nothing: not even an `executing` row is reclaimed.
func TestActions_ApplySessionCallRefused(t *testing.T) {
	database := writeActionsConfig(t)
	for _, status := range []string{"approved", "failed", "executing"} {
		id, err := database.InsertAgentAction(db.AgentAction{Tool: "claude_ai_connector_call", External: true,
			ArgsJSON: sessionCallArgs, Reason: "r", Surface: "main", ConversationID: 7, Status: status})
		require.NoError(t, err)
		for _, args := range [][]string{{"apply", strconv.FormatInt(id, 10), "--json"},
			{"apply", strconv.FormatInt(id, 10), "--force", "--json"}} {
			_, err := runActions(t, args...)
			require.Error(t, err, args)
			assert.ErrorIs(t, err, tools.ErrSessionApplied)
			assert.Contains(t, err.Error(), "claude_ai_connector_call runs only in the chat session that proposed it")
			row, err := database.GetAgentAction(id)
			require.NoError(t, err)
			assert.Equal(t, status, row.Status, args)
		}
	}
}

// A connector call whose session ended while it ran waits on the owner's
// Inbox badge until `actions dismiss` (ask #342): it stamps dismissed_at,
// keeps the row failed, is a no-op the second time, and refuses every other
// row and any caller under an agent (AGENT-07).
func TestActions_DismissSessionCallWithUnknownOutcome(t *testing.T) {
	const unknown = "session ended while the call ran; outcome unknown"
	database := writeActionsConfig(t)
	insertFailed := func(tool, reason string) int64 {
		t.Helper()
		id, err := database.InsertAgentAction(db.AgentAction{Tool: tool, External: true, ArgsJSON: sessionCallArgs,
			Reason: "r", Surface: "main", ConversationID: 7, Status: "executing"})
		require.NoError(t, err)
		ok, err := database.TransitionAgentAction(id, []string{"executing"}, "failed", "", reason)
		require.NoError(t, err)
		require.True(t, ok)
		return id
	}
	dismissedAt := func(id int64) string {
		t.Helper()
		var at string
		require.NoError(t, database.QueryRow(`SELECT dismissed_at FROM agent_actions WHERE id = ?`, id).Scan(&at))
		return at
	}
	id := insertFailed("claude_ai_connector_call", unknown)

	t.Setenv("CLAUDECODE", "1")
	_, err := runActions(t, "dismiss", strconv.FormatInt(id, 10), "--json")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "CLAUDECODE")
	assert.Empty(t, dismissedAt(id), "refused under an agent, nothing written")
	require.NoError(t, os.Unsetenv("CLAUDECODE"))

	asked := withOwnerDesktop(t, ownerconfirm.Reply{Decision: ownerconfirm.Denied}, nil)
	_, err = runActions(t, "dismiss", strconv.FormatInt(id, 10), "--json")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "did not confirm")
	assert.Empty(t, dismissedAt(id), "the owner denied in the Desktop, nothing written")
	require.Len(t, *asked, 1)
	assert.Equal(t, "dismiss an action", (*asked)[0].Verb)
	withOwnerDesktop(t, ownerconfirm.Reply{Decision: ownerconfirm.Confirmed}, nil)

	out, err := runActions(t, "dismiss", strconv.FormatInt(id, 10), "--json")
	require.NoError(t, err, out)
	var env struct {
		OK     bool `json:"ok"`
		Action struct {
			Status      string `json:"status"`
			DismissedAt string `json:"dismissed_at"`
		} `json:"action"`
	}
	require.NoError(t, json.Unmarshal([]byte(out), &env), out)
	assert.True(t, env.OK)
	assert.Equal(t, "failed", env.Action.Status, "a dismiss is not a transition")
	first := dismissedAt(id)
	assert.NotEmpty(t, first)
	assert.Equal(t, first, env.Action.DismissedAt)
	_, err = runActions(t, "dismiss", strconv.FormatInt(id, 10), "--json")
	require.NoError(t, err, "a second dismiss is a no-op")
	assert.Equal(t, first, dismissedAt(id))

	running, err := database.InsertAgentAction(db.AgentAction{Tool: "claude_ai_connector_call", External: true,
		ArgsJSON: sessionCallArgs, Reason: "r", Surface: "main", ConversationID: 7, Status: "executing"})
	require.NoError(t, err)
	for _, other := range []int64{
		running, // not failed yet: a later expiry must land it undismissed
		insertFailed("claude_ai_connector_call", "session ended before approval"),
		insertFailed("claude_ai_connector_call", "stopped"),
		insertFailed("send_slack_message", unknown),
	} {
		_, err := runActions(t, "dismiss", strconv.FormatInt(other, 10), "--json")
		require.ErrorIs(t, err, tools.ErrBadTransition)
		assert.Empty(t, dismissedAt(other))
	}
	_, err = runActions(t, "dismiss", "999999", "--json")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no action #999999")
}

// TestActionJSONToolClass: action JSON carries the tool's neutral class
// beside its stored name; a tool with no class carries no tool_class key.
func TestActionJSONToolClass(t *testing.T) {
	for _, tc := range []struct {
		tool, class string
	}{{"claude_ai_connector_call", "connector_call"}, {"create_target", ""}} {
		b, err := json.Marshal(toActionJSON(db.AgentAction{Tool: tc.tool, ArgsJSON: "{}"}))
		if err != nil {
			t.Fatal(err)
		}
		var m map[string]any
		if err := json.Unmarshal(b, &m); err != nil {
			t.Fatal(err)
		}
		got, has := m["tool_class"]
		if tc.class == "" && has || tc.class != "" && got != tc.class {
			t.Errorf("%s: tool_class %v (present %v), want %q", tc.tool, got, has, tc.class)
		}
	}
}

// `actions approve --always` on a compound card (the Mac's Allow always)
// saves every rule the card offers, all in the approve's transaction
// (#2874 T4). The row is the one the gate's real sink writes from a
// decision offering two keys, so a sink that drops always_keys fails here.
func TestActionsApproveAlways_SavesEveryKey(t *testing.T) {
	database := writeActionsConfig(t)
	reg := buildToolRegistry(&config.Config{ActiveWorkspace: "test"}, database)
	sink := newRegistrySinkFor(reg, database, tools.Binding{Surface: "main", ConversationID: 7}, nil)
	d := connectorpolicy.Decision{Verdict: connectorpolicy.Ask, Reason: "runs a command",
		AlwaysKey:   connectorpolicy.AlwaysKey("Bash", "git log"),
		AlwaysKeys:  []string{connectorpolicy.AlwaysKey("Bash", "git log"), connectorpolicy.AlwaysKey("Bash", "head")},
		AlwaysLabel: "Allow always “git log”, “head”"}
	id, err := sink.ProposeBuiltinCall(context.Background(), chat.BuiltinCall{TurnID: "t1", Tool: "Bash",
		Input: json.RawMessage(`{"command":"git log | head"}`), Cwd: "/work/acme",
		AlwaysKey: d.AlwaysKey, AlwaysKeys: d.AlwaysKeys, AlwaysLabel: d.AlwaysLabel, Reason: d.Reason})
	require.NoError(t, err)
	out, err := runActions(t, "approve", strconv.FormatInt(id, 10), "--always", "--args-sha256", seenDigest(t, database, id))
	require.NoError(t, err, out)
	assert.NotContains(t, out, "rule not saved")
	row := actionRow(t, database, id)
	assert.Equal(t, "approved", row.Status)
	assert.JSONEq(t, `{"rule":"saved"}`, row.ResultJSON)
	rules, err := database.ListChatToolRules()
	require.NoError(t, err)
	var got []string
	for _, r := range rules {
		got = append(got, r.Tool+" "+r.Pattern)
	}
	assert.Equal(t, []string{"Bash git log", "Bash head"}, got)
}
