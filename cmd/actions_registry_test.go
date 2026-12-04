package cmd

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/tools"
)

// buildToolRegistry is the ONE assembly point every entry point ships
// (`mcp --chat`, `ai query --tools chat`, `jira create`, reaction commands):
// pin its full write-tool set, its read-tool mount and the per-surface gate,
// so a bad merge or a dropped registration cannot pass silently.
func TestBuildToolRegistry_PinsWriteToolsReadToolsAndSurfaces(t *testing.T) {
	database, err := db.Open(":memory:")
	require.NoError(t, err)
	database.SetMaxOpenConns(1)
	defer database.Close()
	cfg := &config.Config{ActiveWorkspace: "test-ws"}

	reg := buildToolRegistry(cfg, database)

	names := func(surface string) map[string]bool { return surfaceToolNames(reg, surface) }
	reactionTools := []string{"create_track", "create_idea", "remind_me", "brief_context"}
	// Spec 2026-09-26 §8: three reaction tools widen to the main chat; the
	// target chat still gets none (TGT-BRIEF-01 axis 3); brief_context stays
	// reaction-only (its summary needs a reacted thread).
	mainLocalTools := []string{"create_track", "create_idea", "remind_me"}
	jiraWrites := []string{"add_jira_comment", "transition_jira_issue", "assign_jira_issue", "update_jira_issue"}

	main := names("main")
	for _, w := range append([]string{"create_target", "create_jira_issue", "connect_jira_board"}, jiraWrites...) {
		assert.True(t, main[w], "write tool %s missing on main", w)
	}
	for _, rt := range tools.ReadTools() {
		assert.True(t, main[rt.Name], "read tool %s missing on main", rt.Name)
	}
	for _, w := range mainLocalTools {
		assert.True(t, main[w], "%s is offered in the main chat", w)
	}
	assert.False(t, main["brief_context"], "brief_context is reaction-path only")

	target := names("target")
	assert.False(t, target["create_target"], "create_target is main-only (TGT-BRIEF-01 axis 3)")
	assert.False(t, target["connect_jira_board"], "connect_jira_board is main-only (TGT-BRIEF-01 axis 3)")
	assert.True(t, target["create_jira_issue"], "create_jira_issue is offered on the target surface")
	for _, w := range reactionTools {
		assert.False(t, target[w], "%s must not be offered on the target surface (TGT-BRIEF-01 axis 3)", w)
	}
	for _, w := range jiraWrites {
		assert.True(t, target[w], "%s is offered on the target surface", w)
		tool, ok := reg.Get(w)
		require.True(t, ok)
		assert.True(t, tool.External, "%s leaves the machine (AGENT-03)", w)
	}
	for _, w := range []string{"create_linear_issue", "add_linear_comment", "transition_linear_issue",
		"assign_linear_issue", "update_linear_issue"} {
		tool, ok := reg.Get(w)
		require.True(t, ok, "%s missing", w)
		assert.True(t, tool.External, "%s leaves the machine (AGENT-03)", w)
	}

	// Confluence page editing (EXT-05): both tools on main + target; the
	// write is External (AGENT-03); the live read is chat-mode only — it is
	// not in tools.ReadTools(), which dev-mode MCP mounts (DEV-01).
	for _, w := range []string{"get_confluence_page", "edit_confluence_page"} {
		assert.True(t, main[w], "%s missing on main", w)
		assert.True(t, target[w], "%s missing on target", w)
	}
	edit, ok := reg.Get("edit_confluence_page")
	require.True(t, ok)
	assert.Equal(t, tools.AccessWrite, edit.Access)
	assert.True(t, edit.External, "a Confluence write leaves the machine (AGENT-03)")
	get, ok := reg.Get("get_confluence_page")
	require.True(t, ok)
	assert.Equal(t, tools.AccessRead, get.Access)
	for _, rt := range tools.ReadTools() {
		assert.NotEqual(t, "get_confluence_page", rt.Name, "dev-mode MCP never mounts a live network read (DEV-01)")
	}

	// Bulk track dismiss (#227): main chat only, and always behind the
	// owner's Approve whatever the trust settings.
	dismiss, ok := reg.Get("dismiss_tracks")
	require.True(t, ok)
	assert.Equal(t, tools.AccessWrite, dismiss.Access)
	assert.True(t, dismiss.AlwaysAsk, "a bulk dismiss never auto-executes")
	assert.True(t, main["dismiss_tracks"], "dismiss_tracks missing on main")
	assert.False(t, target["dismiss_tracks"], "dismiss_tracks is main-only (TGT-BRIEF-01 axis 3)")

	reaction := names("reaction")
	assert.False(t, reaction["dismiss_tracks"], "dismiss_tracks is main-only")
	for _, w := range reactionTools {
		assert.True(t, reaction[w], "%s missing on the reaction surface", w)
	}
	for _, w := range append(jiraWrites, "get_confluence_page", "edit_confluence_page") {
		assert.False(t, reaction[w], "%s has no reacted message to act on", w)
	}
	// The seeded dictionary (migration 00063) maps :white_check_mark: and
	// :ticket: to these; Propose admits only a tool the calling surface lists.
	for _, w := range []string{"create_target", "create_jira_issue"} {
		assert.True(t, reaction[w], "%s is a seeded reaction command", w)
	}
	// An issue reaction in a Linear channel files with create_linear_issue
	// (internal/reactioncmd routeIssue); the other Linear writes have no
	// reacted message to act on, like the Jira ones.
	assert.True(t, reaction["create_linear_issue"], "create_linear_issue answers an issue reaction")
	for _, w := range []string{"add_linear_comment", "transition_linear_issue", "assign_linear_issue", "update_linear_issue"} {
		assert.False(t, reaction[w], "%s has no reacted message to act on", w)
	}
	assert.False(t, reaction["connect_jira_board"], "connect_jira_board is main-only")

	project := pinProjectSurface(t, reg, main, target, reaction)
	pinAutomationSurface(t, reg, main, target, reaction, project)
	pinAuthoringTools(t, reg, main, target, reaction, project)
	assert.Equal(t, []string{"main", "target", tools.AutomationEditorSurface}, get.Surfaces, "get_confluence_page gains the editor chat (spec 2026-10-24 §7)")

	// The Inbox's track-action press (spec 2026-10-22 §6.2, gap 17): the
	// inbox surface only, AlwaysAsk, never on a model's surface.
	press, ok := reg.Get("apply_track_action")
	require.True(t, ok, "apply_track_action missing")
	assert.Equal(t, []string{tools.InboxSurface}, press.Surfaces)
	assert.True(t, press.AlwaysAsk)
	// An Inbox card's target button (Inbox builder A, ask #445): create_target
	// is on the inbox surface too, which is no trust place.
	inbox := surfaceToolNames(reg, tools.InboxSurface)
	assert.True(t, inbox["create_target"], "create_target answers an Inbox card's target button")
	ct, ok := reg.Get("create_target")
	require.True(t, ok)
	assert.NotContains(t, tools.TrustSurfaces(ct), tools.InboxSurface, "the inbox keeps no trust level")
	// A Reply from an Inbox row (Inbox builder B, asks #445/#451): the three
	// Reply tools join the inbox surface, stay External and keep no trust
	// level there, so every reply waits for the owner's Approve (AGENT-03).
	assert.ElementsMatch(t, []string{"send_slack_message", "add_jira_comment", "add_linear_comment"}, tools.InboxReplyTools())
	for _, name := range tools.InboxReplyTools() {
		assert.True(t, inbox[name], "%s answers an Inbox row's Reply", name)
		rt, ok := reg.Get(name)
		require.True(t, ok, name)
		assert.True(t, rt.External, "%s leaves the machine (AGENT-03)", name)
		assert.NotContains(t, tools.TrustSurfaces(rt), tools.InboxSurface, "%s: the inbox keeps no trust level", name)
	}
	assert.ElementsMatch(t, append([]string{"apply_track_action", "create_target"}, tools.InboxReplyTools()...),
		surfaceNamesOf(reg, tools.InboxSurface, tools.AccessWrite), "no other write tool on the inbox surface")
	for _, m := range []map[string]bool{main, target, reaction, project, surfaceToolNames(reg, tools.AutomationSurface),
		surfaceToolNames(reg, tools.AutomationEditorSurface)} {
		assert.False(t, m["apply_track_action"], "apply_track_action is offered to no model")
	}
}

// pinAuthoringTools pins draft_automation and save_automation (Automations P3,
// spec 2026-10-14 §11): both on main, automation_editor and, since the Inbox
// redesign (spec 2026-11-28 §4, C17), the inbox Tune chat only; save is an
// AlwaysAsk write, draft a read that stays out of tools.ReadTools() (DEV-01).
func pinAuthoringTools(t *testing.T, reg *tools.Registry, main, target, reaction, project map[string]bool) {
	t.Helper()
	want := []string{"main", tools.AutomationEditorSurface, tools.SurfaceInboxTuning}
	save, ok := reg.Get("save_automation")
	require.True(t, ok, "save_automation missing")
	assert.Equal(t, tools.AccessWrite, save.Access)
	assert.True(t, save.AlwaysAsk, "Save is the owner's Approve: never execute trust")
	assert.Equal(t, want, save.Surfaces)
	draft, ok := reg.Get("draft_automation")
	require.True(t, ok, "draft_automation missing")
	assert.Equal(t, tools.AccessRead, draft.Access)
	assert.Equal(t, want, draft.Surfaces)
	for _, name := range []string{"draft_automation", "save_automation"} {
		assert.True(t, main[name], "%s missing on main", name)
		assert.False(t, target[name] || reaction[name] || project[name], "%s is main + automation_editor + inbox_tuning only", name)
		assert.False(t, surfaceToolNames(reg, tools.AutomationSurface)[name], "%s is never offered to automations", name)
		for _, rt := range tools.ReadTools() {
			assert.NotEqual(t, name, rt.Name, "dev-mode MCP never mounts %s (DEV-01)", name)
		}
	}
}

// The editor chat (spec 2026-10-14 §14.5, D11) is narrow: as the chat MCP
// server mounts it — buildToolRegistry plus the dependency-carrying reads —
// the only write tool on automation_editor is save_automation; every other
// tool there is a read, and no surface-less write tool leaks onto it.
func TestAutomationEditorSurface_MountsOnlyDraftSaveAndReads(t *testing.T) {
	database, err := db.Open(":memory:")
	require.NoError(t, err)
	database.SetMaxOpenConns(1)
	defer database.Close()
	reg := buildToolRegistry(&config.Config{ActiveWorkspace: "test-ws"}, database)
	for _, dt := range tools.DependentReadTools(tools.ReadDeps{}) {
		require.NoError(t, reg.Register(dt))
	}

	listed := surfaceToolNames(reg, tools.AutomationEditorSurface)
	for _, tool := range reg.List(tools.AutomationEditorSurface) {
		if tool.Name == "save_automation" {
			assert.Equal(t, tools.AccessWrite, tool.Access)
			continue
		}
		assert.Equal(t, tools.AccessRead, tool.Access, "%s is a write tool on automation_editor", tool.Name)
	}
	for _, name := range []string{"save_automation", "draft_automation", "workbench_skills", "load_skill",
		"list_automation_runs", "get_automation_run", "list_automations", "get_automation",
		"list_slack_channels", "get_confluence_page", "list_emails", "get_email",
		"list_inbox", "list_calendar_events", "list_meeting_recaps", "get_meeting_recap", "list_meeting_notes",
		"list_day_plans", "get_day_plan", "list_reminders", "list_jira_sprints", "list_jira_releases",
		"list_linear_cycles", "list_inbox_folders"} {
		assert.True(t, listed[name], "%s missing on automation_editor", name)
	}
	// The Inbox folder list (inbox builder B, Task 15) is the editor chat's
	// and the inbox Tune chat's (TestBuildToolRegistry_InboxTuningSurfaceTools):
	// a recipe names folders by slug, and no other chat proposes one.
	for _, surface := range []string{"main", "target", "inbox", "project", "reaction", tools.AutomationSurface} {
		assert.False(t, surfaceToolNames(reg, surface)["list_inbox_folders"], "list_inbox_folders leaked onto %s", surface)
	}
	for _, rt := range tools.ReadTools() {
		assert.NotEqual(t, "list_inbox_folders", rt.Name, "dev-mode MCP never mounts list_inbox_folders (DEV-01)")
	}
	for _, name := range surfaceNamesOf(reg, tools.AutomationEditorSurface, tools.AccessWrite) {
		assert.Equal(t, "save_automation", name, "save_automation is the only write on automation_editor")
	}
	for _, tool := range reg.List(tools.AutomationEditorSurface) {
		assert.False(t, strings.HasPrefix(tool.Name, "mcp__"), "no Quick Connection on automation_editor: %s", tool.Name)
	}
	// Run history is for the two authoring chats (spec 2026-10-24 §7) and,
	// all but get_automation_run, the inbox Tune chat (its own test).
	mainTools := surfaceToolNames(reg, "main")
	for _, name := range []string{"list_automation_runs", "get_automation_run", "list_automations", "get_automation"} {
		assert.True(t, mainTools[name], "%s missing on main", name)
		for _, surface := range []string{"automation", "target", "inbox", "project"} {
			assert.False(t, surfaceToolNames(reg, surface)[name], "%s leaked onto %s", name, surface)
		}
	}
	// The automation-only reads do not reach main (list_inbox is one of them);
	// the Slack channel list is main + editor only.
	assert.False(t, mainTools["list_inbox"], "list_inbox leaked onto main")
	assert.True(t, mainTools["list_slack_channels"])
	assert.False(t, surfaceToolNames(reg, tools.AutomationSurface)["list_slack_channels"])
	for _, rt := range tools.ReadTools() {
		assert.True(t, listed[rt.Name], "read tool %s missing on automation_editor", rt.Name)
	}
}

func surfaceNamesOf(reg *tools.Registry, surface string, access tools.Access) []string {
	var out []string
	for _, tool := range reg.List(surface) {
		if tool.Access == access {
			out = append(out, tool.Name)
		}
	}
	return out
}

// The chat's own history reads are on the chats that have a conversation —
// main, target and the editor — and nowhere else, and never in the dev-mode
// read set (DEV-01).
func TestBuildToolRegistry_ChatHistoryReadsOnChatsOnly(t *testing.T) {
	database, err := db.Open(":memory:")
	require.NoError(t, err)
	database.SetMaxOpenConns(1)
	defer database.Close()
	reg := buildToolRegistry(&config.Config{ActiveWorkspace: "test-ws"}, database)
	names := []string{"get_chat_history", "list_chat_artifacts", "get_chat_artifact"}
	for _, name := range names {
		for _, surface := range []string{"main", "target", tools.AutomationEditorSurface} {
			assert.True(t, surfaceToolNames(reg, surface)[name], "%s missing on %s", name, surface)
		}
		for _, surface := range []string{tools.AutomationSurface, "inbox", "project", "reaction"} {
			assert.False(t, surfaceToolNames(reg, surface)[name], "%s leaked onto %s", name, surface)
		}
		for _, rt := range tools.ReadTools() {
			assert.NotEqual(t, name, rt.Name, "dev-mode MCP never mounts %s (DEV-01)", name)
		}
	}
}

func surfaceToolNames(reg *tools.Registry, surface string) map[string]bool {
	out := map[string]bool{}
	for _, tool := range reg.List(surface) {
		out[tool.Name] = true
	}
	return out
}

func pinProjectSurface(t *testing.T, reg *tools.Registry, main, target, reaction map[string]bool) map[string]bool {
	t.Helper()
	// The workbench surface (`mcp --workbench N`, DEV-06): exactly the workbench
	// tools, the Slack pair and the surface-less read tools — no other write
	// tool, nothing External but the propose-only Slack send — and no
	// workbench tool leaks onto another surface.
	workbenchTools := []string{
		"workbench_info", "workbench_board", "update_workbench", "add_workbench_source", "remove_workbench_source",
		"create_targets", "update_target", "list_comments", "add_comment", "resolve_comment",
		"ask_owner", "get_ask", "get_review", "get_spec_review", "list_asks", "withdraw_ask", "finish_session", "record_decision", "set_session_target",
		"annotate_changes", "reply_review_comment", "answer_review_question", "send_to_session",
		"start_session", "list_sessions", "suggest_workbench_folder",
		// The tuning session's tools (spec 2026-11-28 §2.1).
		"get_agent_report", "list_agent_sessions", "get_agent_session", "get_llm_usage",
		"list_prompts", "get_prompt", "list_skills", "get_skill", "get_agent_instructions",
		"list_coach_proposals", "propose_tuning_edit",
	}
	project := surfaceToolNames(reg, "project")
	for _, p := range workbenchTools {
		assert.True(t, project[p], "%s missing on the project surface", p)
		assert.False(t, main[p] || target[p] || reaction[p], "%s is project-surface only", p)
	}
	for _, rt := range tools.ReadTools() {
		assert.True(t, project[rt.Name], "read tool %s missing on the project surface", rt.Name)
	}
	// Slack send (#166, owner decision 2026-10-02): the one External tool on
	// the project surface, and only because it is propose-only there — the
	// owner approves it in the Desktop (DEV-06 rule 3, amended).
	slackTools := []string{"send_slack_message", "get_writing_style"}
	for _, s := range slackTools {
		assert.True(t, project[s], "%s missing on the project surface", s)
		assert.True(t, main[s], "%s missing on main", s)
		assert.False(t, target[s] || reaction[s], "%s is main + project only", s)
	}
	for _, rt := range tools.ReadTools() {
		assert.NotEqual(t, "get_writing_style", rt.Name, "dev-mode MCP is unchanged (DEV-01)")
	}
	assert.Len(t, project, len(workbenchTools)+len(slackTools)+len(tools.ReadTools()), "nothing else on the project surface")
	for _, tool := range reg.List("project") {
		if tool.Name == "send_slack_message" {
			assert.True(t, tool.External, "a Slack send leaves the machine (AGENT-03)")
			assert.True(t, tool.ProposeUnderDirectApply, "in a workbench session it is only ever proposed (DEV-06)")
			continue
		}
		assert.False(t, tool.External, "%s is External on the project surface (DEV-06)", tool.Name)
		assert.False(t, tool.ProposeUnderDirectApply, "%s", tool.Name)
	}
	return project
}

func pinAutomationSurface(t *testing.T, reg *tools.Registry, main, target, reaction, project map[string]bool) {
	t.Helper()
	// Automations (spec 2026-10-14 §6.1, D2): the local-store email reads are
	// on the automation surface only — never in tools.ReadTools() (DEV-01).
	automation := surfaceToolNames(reg, tools.AutomationSurface)
	// The D23 reads (ask #277) are automation-surface only too.
	d23 := []string{
		"list_inbox", "list_calendar_events", "list_meeting_recaps", "get_meeting_recap", "list_meeting_notes",
		"list_day_plans", "get_day_plan", "list_reminders", "list_jira_sprints", "list_jira_releases",
	}
	for _, e := range append([]string{"list_emails", "get_email"}, d23...) {
		tool, ok := reg.Get(e)
		require.True(t, ok, "%s missing", e)
		assert.Equal(t, tools.AccessRead, tool.Access, e)
		assert.Equal(t, []string{tools.AutomationSurface, tools.AutomationEditorSurface}, tool.Surfaces, e)
		assert.True(t, automation[e], "%s missing on the automation surface", e)
		assert.True(t, surfaceToolNames(reg, tools.AutomationEditorSurface)[e], "%s missing on automation_editor", e)
		assert.False(t, main[e] || target[e] || reaction[e] || project[e], "%s is automation + editor only", e)
		for _, rt := range tools.ReadTools() {
			assert.NotEqual(t, e, rt.Name, "dev-mode MCP never mounts %s (DEV-01)", e)
		}
	}
	// get_writing_style gains the automation surface (D23); get_confluence_page
	// — a live network read — stays off it.
	style, ok := reg.Get("get_writing_style")
	require.True(t, ok)
	assert.Equal(t, []string{"main", tools.WorkbenchSurface, tools.AutomationSurface}, style.Surfaces)
	assert.True(t, automation["get_writing_style"])
	assert.False(t, automation["get_confluence_page"], "a live network read is never on the automation surface")
	pinAutomationWriteTools(t, reg, automation)
}

// automationWriteSurfaces is the pinned surface set of each write tool
// offered to automations (Automations P2, spec 2026-10-14 §6.1): its
// pre-P2 surfaces plus the automation surface. create_target is also on the
// inbox surface (an Inbox card's target button, Inbox builder A, ask #445),
// and so are the three Reply tools (an Inbox row's Reply, Inbox builder B,
// ask #451).
var automationWriteSurfaces = map[string][]string{
	"create_target":         {"main", "reaction", tools.AutomationSurface, tools.InboxSurface},
	"create_idea":           {"reaction", "main", tools.AutomationSurface},
	"create_track":          {"reaction", "main", tools.AutomationSurface},
	"remind_me":             {"reaction", "main", tools.AutomationSurface},
	"create_jira_issue":     {"main", "target", "reaction", tools.AutomationSurface},
	"add_jira_comment":      {"main", "target", tools.AutomationSurface, tools.InboxSurface},
	"transition_jira_issue": {"main", "target", tools.AutomationSurface},
	"assign_jira_issue":     {"main", "target", tools.AutomationSurface},
	"update_jira_issue":     {"main", "target", tools.AutomationSurface},
	"send_slack_message":    {"main", tools.WorkbenchSurface, tools.AutomationSurface, tools.InboxSurface},
	// Linear writes (spec 2026-10-18 §6.2): the Jira writes' surfaces; the
	// create is on the reaction surface too, like create_jira_issue.
	"create_linear_issue":     {"main", "target", "reaction", tools.AutomationSurface},
	"add_linear_comment":      {"main", "target", tools.AutomationSurface, tools.InboxSurface},
	"transition_linear_issue": {"main", "target", tools.AutomationSurface},
	"assign_linear_issue":     {"main", "target", tools.AutomationSurface},
	"update_linear_issue":     {"main", "target", tools.AutomationSurface},
}

func pinAutomationWriteTools(t *testing.T, reg *tools.Registry, automation map[string]bool) {
	t.Helper()
	for name, want := range automationWriteSurfaces {
		tool, ok := reg.Get(name)
		require.True(t, ok, "%s missing", name)
		assert.Equal(t, tools.AccessWrite, tool.Access, name)
		assert.Equal(t, want, tool.Surfaces, "%s: exact surfaces", name)
		assert.True(t, automation[name], "%s missing on the automation surface", name)
	}
	// Exactly the fifteen write tools: the bulk dismiss (AlwaysAsk), the board
	// connect, the Confluence edit, the reaction-only brief and every
	// workbench tool stay off the automation surface.
	for _, tool := range reg.List(tools.AutomationSurface) {
		if tool.Access == tools.AccessWrite {
			_, pinned := automationWriteSurfaces[tool.Name]
			assert.True(t, pinned, "%s is a write tool on the automation surface but not one of the fifteen", tool.Name)
		}
	}
	for _, name := range []string{"connect_jira_board", "dismiss_tracks", "edit_confluence_page", "brief_context",
		"create_targets", "update_target", "add_comment", "ask_owner", "finish_session", "record_decision", "set_session_target", "update_workbench",
		"annotate_changes", "reply_review_comment", "answer_review_question", "send_to_session", "start_session",
		"suggest_workbench_folder"} {
		assert.False(t, automation[name], "%s is never offered to automations", name)
	}
}

// READ-01's guard over the registries the processes really mount: every read
// tool of buildToolRegistry (plus the dependency-carrying reads the MCP
// server adds) and of buildAutomationRegistry is CompanyData or listed as
// unmarked with a reason, so a read tool added here cannot skip the budget.
func TestRead01_BuildRegistryReadToolsDecided(t *testing.T) {
	cfg, database := newAutomationRegistryEnv(t)
	reg := buildToolRegistry(cfg, database)
	for _, dt := range tools.DependentReadTools(tools.ReadDeps{}) {
		require.NoError(t, reg.Register(dt))
	}
	all := append(reg.All(), buildAutomationRegistry(cfg, database).All()...)
	assert.Empty(t, tools.UndecidedReadTools(all))
}

// The workbench surface carries the tuning session's ten reads and
// propose_tuning_edit, and none of them reaches main.
func TestBuildToolRegistry_TuningToolsOnWorkbench(t *testing.T) {
	database, err := db.Open(":memory:")
	require.NoError(t, err)
	database.SetMaxOpenConns(1)
	defer database.Close()
	reg := buildToolRegistry(&config.Config{ActiveWorkspace: "test-ws"}, database)
	for _, dt := range tools.DependentReadTools(tools.ReadDeps{}) {
		require.NoError(t, reg.Register(dt))
	}

	want := []string{"get_agent_report", "list_agent_sessions", "get_agent_session", "get_llm_usage",
		"list_prompts", "get_prompt", "list_skills", "get_skill", "get_agent_instructions",
		"list_coach_proposals", "propose_tuning_edit"}
	onWorkbench := surfaceToolNames(reg, tools.WorkbenchSurface)
	for _, name := range want {
		assert.True(t, onWorkbench[name], "%s missing on the workbench surface", name)
	}
	main := surfaceToolNames(reg, "main")
	for _, name := range want {
		assert.False(t, main[name], "%s leaked onto main", name)
	}
	assert.Empty(t, tools.UndecidedReadTools(reg.All()))
}
