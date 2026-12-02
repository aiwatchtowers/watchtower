package tools

import "slices"

// SurfaceInboxTuning is the Inbox's Tune chat (spec
// 2026-11-28-inbox-redesign-design §4): a chat about the owner's Inbox. It
// lists only the tools naming it (a named-only surface), never applies
// directly — every write is a pending proposal the owner approves — and it is
// no trust place (plan P8).
const SurfaceInboxTuning = "inbox_tuning"

// ChatSurfaces are the surfaces a chat's `ai query --tools chat` and `mcp
// --chat` server bind to, in a fixed order pinned by
// testdata/chat_surfaces.txt (Swift's AssistantToolSurface.chatSurfaces reads
// the same file). AutomationSurface is not one: only the automations executor
// binds it.
func ChatSurfaces() []string {
	return []string{"main", "target", AutomationEditorSurface, SurfaceInboxTuning}
}

// KnownChatSurface reports whether s is one of ChatSurfaces.
func KnownChatSurface(s string) bool {
	return slices.Contains(ChatSurfaces(), s)
}
