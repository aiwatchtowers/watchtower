package claude

import "watchtower/internal/harness"

// ConnectorCallTool is the agent_actions tool name of one claude.ai
// connector write the chat's permission gate holds for the owner's Approve
// (spec 2026-10-16-chat-claude-ai-tools-design D5). The name is stored data
// (agent_actions, approvals, the phone and hub feeds) and never changes;
// readers key on its class, harness.ToolClassConnectorCall.
const ConnectorCallTool = "claude_ai_connector_call"

// Presentation is Claude Code's Swift-side row: the values the Desktop's
// session agent, setup, composer and plan-usage panel read (plan
// 2026-12-13-harness-modules-phase0, Tasks 9 and 10).
func (module) Presentation() harness.Presentation {
	return harness.Presentation{
		Session: &harness.SessionProfile{
			// CR submits; no composer key of its own for a line break; a
			// typed draft can be erased rune by rune.
			Input:            harness.InputProfile{Submit: "\r", SettleMS: 500, ExactDraft: true, PasteSettleMS: 150},
			TranscriptLookup: "session_file",
			WorktreeDir:      ".claude/worktrees",
			SettingsDirs:     []string{".claude"},
			EnvScrub:         []string{"CLAUDECODE"},
			PathProbeDirs:    []string{".claude/local/", ".local/share/claude/"},
		},
		PlanUsage: harness.PlanUsageCopy{
			HasUsage: true, Title: "Claude", Layout: "compact", Notify: true,
			Storage: "legacy", SurfaceBreakdown: true,
			Messages: &harness.PlanUsageMessages{
				CLIMissing:      "Install Claude Code, then retry.",
				UnsupportedCLI:  "Update Claude Code to read plan limits, then retry.",
				NoCredentials:   "Sign in to Claude Code with your Claude plan, then retry.",
				UnsupportedAuth: "Claude Code is using an API key here, so plan limits don't apply.",
				CloudProviders: map[string]string{
					"cloud_bedrock": "Claude Code is using Bedrock here, so plan limits don't apply.",
					"cloud_vertex":  "Claude Code is using Vertex here, so plan limits don't apply.",
					"cloud_foundry": "Claude Code is using Foundry here, so plan limits don't apply.",
				},
			},
		},
		Copy: harness.Copy{
			NotInstalled:   adapter{}.NotFoundMessage(),
			Delete:         "Its process stops and it leaves the list. Claude Code's own transcript is kept.",
			NotFoundReason: adapter{}.NotFoundReason(),
		},
		ToolClasses: map[string]string{ConnectorCallTool: harness.ToolClassConnectorCall},
		Connectors: &harness.ConnectorsCopy{
			Title: "claude.ai tools",
			Footer: "The main chat on the Claude provider can use your claude.ai account's connectors. A write " +
				"through one waits for your approval, except a private Claude Docs doc the chat made itself. " +
				"Switches apply to new chat turns — a turn already running keeps the tools it started with.",
			Empty:         "No connectors listed yet. They appear once a main chat on the Claude provider has started.",
			Off:           "claude.ai tools are off in the chat.",
			ConnectLabel:  "Connect on claude.ai",
			ConnectURL:    "https://claude.ai/customize/connectors",
			ListError:     "Couldn't read the claude.ai connector list",
			SwitchesError: "Couldn't read the claude.ai switches",
			ConfigKey:     "ai.claude_ai",
			ServerPrefix:  "claude.ai ",
		},
		Setup: harness.SetupCopy{
			PathKey:       "agents.claude.path",
			LegacyPathKey: "claude_path",
			LoginHelp:     &harness.LoginHelp{Argv: []string{"claude", "auth", "--help"}, IndentedRow: "login"},
			// The chat's hint has named this form, not LoginArgv's `auth login`.
			SignInCommand: "claude login",
			Updates: map[string]harness.Update{
				"native":    {Args: []string{"update"}},
				"brew_cask": {Command: "brew upgrade --cask claude-code"},
				"npm":       {Command: "npm install -g @anthropic-ai/claude-code@latest"},
			},
		},
	}
}

var (
	_ harness.Presenter = module{}
	_ harness.Launcher  = module{}
)
