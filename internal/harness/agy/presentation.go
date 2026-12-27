package agy

import (
	"watchtower/internal/config"
	"watchtower/internal/harness"
)

// Presentation is the module's UI copy and the Desktop's terminal profile.
// The composer's keys were not captured: Enter submits and the pauses are
// the other agents', no newline key and no exact Backspace is claimed. The
// Desktop finds a conversation by the transcript path the hooks stored on the
// row, and its binary lookup probes the install script's ~/.local/bin, as findBinary does.
func (module) Presentation() harness.Presentation {
	return harness.Presentation{
		Session: &harness.SessionProfile{
			Input: harness.InputProfile{Submit: "\r", ExactDraft: adapter{}.ComposerExactBackspace(),
				SettleMS: 500, PasteSettleMS: 150},
			TranscriptLookup: harness.LookupStoredPath,
			SettingsDirs:     []string{},
			EnvScrub:         []string{},
			PathProbeDirs:    []string{".local/bin/"},
		},
		// Grouped: the menu bar shows the window with the highest use, whichever
		// windows the account has.
		PlanUsage: harness.PlanUsageCopy{
			HasUsage: true, Title: "Antigravity", Layout: "grouped", Notify: false,
			Storage: "legacy", SurfaceBreakdown: false, Optional: true,
			Messages: &harness.PlanUsageMessages{
				CLIMissing:      "Install Antigravity CLI, then retry.",
				UnsupportedCLI:  "Update Antigravity CLI to read plan limits, then retry.",
				NoCredentials:   "Sign in to Antigravity CLI, then retry.",
				UnsupportedAuth: "Antigravity CLI has no plan limits for this account.",
				CloudProviders:  map[string]string{},
			},
		},
		Copy: harness.Copy{
			NotInstalled:     "Antigravity CLI is not installed. Install it with `" + setup{}.InstallRecipe().Native + "`, then run `agy login`.",
			Delete:           "Its process stops and it leaves the list. Antigravity's own conversation files are kept.",
			PermissionPrompt: "Antigravity is waiting for your answer in its terminal.",
			NotFoundReason:   adapter{}.NotFoundReason(),
		},
		Setup: harness.SetupCopy{
			PathKey:       config.AgentPathKey(string(ID)),
			LegacyPathKey: config.LegacyAgentPathKey(string(ID)),
			LoginHelp:     &harness.LoginHelp{Argv: []string{bare, "login", "--help"}, Text: "Usage: agy login"},
			Updates:       map[string]harness.Update{"native": {Args: []string{"update"}}},
		},
	}
}
