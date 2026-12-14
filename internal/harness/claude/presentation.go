package claude

import "watchtower/internal/harness"

// ConnectorCallTool is the agent_actions tool name of one claude.ai
// connector write the chat's permission gate holds for the owner's Approve
// (spec 2026-10-16-chat-claude-ai-tools-design D5). The name is stored data
// (agent_actions, approvals, the phone and hub feeds) and never changes;
// readers key on its class, harness.ToolClassConnectorCall.
const ConnectorCallTool = "claude_ai_connector_call"

// Presentation is Claude Code's Swift-side row: the values
// ClaudeSessionAgent and AgentInputProfile.claude spell in Swift today
// (plan 2026-12-13-harness-modules-phase0, Task 9).
func (module) Presentation() harness.Presentation {
	return harness.Presentation{
		Session: &harness.SessionProfile{
			// CR submits; no composer key of its own for a line break; a
			// typed draft can be erased rune by rune.
			Input:            harness.InputProfile{Submit: "\r", SettleMS: 500, ExactDraft: true},
			TranscriptLookup: "session_file",
			WorktreeDir:      ".claude/worktrees",
			SettingsDirs:     []string{".claude"},
			EnvScrub:         []string{"CLAUDECODE"},
			PathProbeDirs:    []string{".claude/local/", ".local/share/claude/"},
		},
		PlanUsage: harness.PlanUsageCopy{HasUsage: true, Title: "Claude", Layout: "compact", Notify: true},
		Copy: harness.Copy{
			NotInstalled:   adapter{}.NotFoundMessage(),
			NotFoundReason: adapter{}.NotFoundReason(),
		},
		ToolClasses: map[string]string{ConnectorCallTool: harness.ToolClassConnectorCall},
	}
}

var (
	_ harness.Presenter = module{}
	_ harness.Launcher  = module{}
)
