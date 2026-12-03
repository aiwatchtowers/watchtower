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

// ChatSurfaces are the surfaces a chat's `ai query --tools chat` and `mcp
// --chat` server bind to, in a fixed order pinned by
// testdata/chat_surfaces.txt (Swift's AssistantToolSurface.chatSurfaces reads
// the same file). AutomationSurface is not one: only the automations executor
// binds it.
func ChatSurfaces() []string {
	return []string{"main", "target", AutomationEditorSurface, SurfaceInboxTuning}
}

// AllChatSurfaces is the surface list of a tool every chat sees (spec
// 2026-12-03-chat-workbench-parity-design §1, D1): a tool the main chat
// lists is listed on every chat surface, through this one helper rather than
// by hand per file. Same values and order as ChatSurfaces; a fresh slice, so
// a caller may append its own extra surfaces.
func AllChatSurfaces() []string { return ChatSurfaces() }

// KnownChatSurface reports whether s is one of ChatSurfaces.
func KnownChatSurface(s string) bool {
	return slices.Contains(ChatSurfaces(), s)
}
