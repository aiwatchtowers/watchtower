package tools

import "slices"

// SurfaceInboxTuning is the Inbox's Tune chat (spec
// 2026-11-28-inbox-redesign-design §4): a chat about the owner's Inbox. It
// sees the main chat's tools plus its own Inbox tools (spec
// 2026-12-03-chat-workbench-parity-design §1) and never applies directly.
// Its own tools (inboxTuningOwnTools) take no trust level there — every such
// write is a pending proposal the owner approves (plan P8); a tool it shares
// with main takes trust on it as on main.
const SurfaceInboxTuning = "inbox_tuning"

// inboxTuningOwnTools are the Inbox Tune chat's own tools — the ones it
// mounted when it was a named-only surface. On inbox_tuning they keep no
// trust level (plan P8): a route or a recipe change is always approved.
var inboxTuningOwnTools = []string{
	"inbox_overview", "inbox_presses", "list_automations", "get_automation", "list_automation_runs",
	"list_inbox_folders", "draft_automation", "save_automation", "propose_inbox_route",
}

// InboxTuningOwnTools returns a copy of inboxTuningOwnTools.
func InboxTuningOwnTools() []string { return slices.Clone(inboxTuningOwnTools) }

// SurfaceWatchman is the Watchman chat about one target's goal (spec
// 2026-12-09-watchman-mode-design §4, D16): a narrow surface.
const SurfaceWatchman = "watchman"

// SurfaceOrchestrator is a workbench's project console chat (spec
// 2026-12-09-watchman-orchestrator-design §6.2): a narrow surface bound to the
// conversation's workbench, whose writes act by the seeded trust.
const SurfaceOrchestrator = "orchestrator"

// narrowSurfaces are the chat surfaces that have the tools their row names
// and nothing else: no shared tool, no surface-less tool, no get_action
// unless its row names it, no Quick Connections server and no provider
// built-in. On such a surface only the row decides, not Tool.Surfaces. A row
// may name reads and writes alike.
// Every check asks for a row here, never for one surface by name.
// AGENT-04 pins the rows; a new one needs the owner's approval.
var narrowSurfaces = map[string][]string{
	// The goal chat's three cards, then its session control over the goal's
	// session tree (spec 2026-12-13-watchman-chat-session-control §3.1).
	SurfaceWatchman: {
		"watchman_goal_set", "watchman_instruction_set", "watchman_agent_line",
		"get_agent_session", "message_session", "stop_session", "restart_session", "start_project_session",
		"answer_ask", "close_session",
	},
	SurfaceOrchestrator: {
		"list_sessions", "get_agent_session", "list_targets", "get_target", "workbench_board", "list_asks", "get_ask",
		"search_knowledge", "get_action",
		"start_project_session", "stop_session", "restart_session", "message_session", "hand_over", "take_back",
		"set_goal", "move_target", "set_instructions", "set_board_columns", "set_watchman_setting", "add_hard_limit",
		"set_project_goal", "answer_ask", "undo",
	},
}

// WatchmanCardTool reports whether name is one of the goal chat's three
// card tools (watchmangoal.ChatTools): proposal-only, each files a card the
// owner approves, so they pass on any turn. Every other write on the
// watchman surface needs the turn's gate (Registry.Propose,
// orchestrator.WatchmanTurnGate).
func WatchmanCardTool(name string) bool {
	switch name {
	case "watchman_goal_set", "watchman_instruction_set", "watchman_agent_line":
		return true
	}
	return false
}

// NarrowSurface reports whether surface has only the tools its
// narrowSurfaces row names.
func NarrowSurface(surface string) bool {
	_, ok := narrowSurfaces[surface]
	return ok
}

// NarrowSurfaceTools returns a copy of surface's narrowSurfaces row; nil when
// the surface is not narrow.
func NarrowSurfaceTools(surface string) []string { return slices.Clone(narrowSurfaces[surface]) }

// SurfaceAllows reports whether surface may have the tool called name at
// all: always, unless the surface is narrow and its row leaves the name out.
// A server asks it before it mounts a tool of its own beside the registry.
func SurfaceAllows(surface, name string) bool {
	row, narrow := narrowSurfaces[surface]
	return !narrow || slices.Contains(row, name)
}

// SetNarrowSurfaceForTest makes surface narrow with the given names until
// restore is called. Not for parallel tests.
func SetNarrowSurfaceForTest(surface string, names ...string) (restore func()) {
	old, had := narrowSurfaces[surface]
	narrowSurfaces[surface] = names
	return func() {
		if had {
			narrowSurfaces[surface] = old
			return
		}
		delete(narrowSurfaces, surface)
	}
}

// ChatSurfaces are the surfaces a chat's `ai query --tools chat` and `mcp
// --chat` server bind to, in a fixed order pinned by
// testdata/chat_surfaces.txt (Swift's AssistantToolSurface.chatSurfaces reads
// the same file). AutomationSurface is not one: only the automations executor
// binds it.
func ChatSurfaces() []string {
	return []string{"main", "target", AutomationEditorSurface, SurfaceInboxTuning, SurfaceWatchman, SurfaceOrchestrator}
}

// AllChatSurfaces is the surface list of a tool every full chat sees (spec
// 2026-12-03-chat-workbench-parity-design §1, D1): a tool the main chat
// lists is listed on each of them, through this one helper rather than by
// hand per file. It is ChatSurfaces less the narrow ones, in the same order;
// a fresh slice, so a caller may append its own extra surfaces.
func AllChatSurfaces() []string {
	return []string{"main", "target", AutomationEditorSurface, SurfaceInboxTuning}
}

// KnownChatSurface reports whether s is one of ChatSurfaces.
func KnownChatSurface(s string) bool {
	return slices.Contains(ChatSurfaces(), s)
}
