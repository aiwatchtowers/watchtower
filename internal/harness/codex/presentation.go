package codex

import (
	"errors"
	"fmt"

	"watchtower/internal/config"
	"watchtower/internal/devpack"
	"watchtower/internal/harness"
)

// Info's presentation fields and the row `agents --json` carries for Codex:
// the values the Desktop's session agent, setup, composer and plan-usage
// panel read (plan 2026-12-13-harness-modules-phase0, Tasks 9 and 10).

// Presentation is Codex's Swift-side row.
func (module) Presentation() harness.Presentation {
	return harness.Presentation{
		Session: &harness.SessionProfile{
			// CR submits a bracketed paste as one prompt; Ctrl+J (LF)
			// inserts a line break; a draft is never erased rune by rune.
			Input:            harness.InputProfile{Submit: "\r", Newline: "\n", SettleMS: 500, ExactDraft: false, PasteSettleMS: 150},
			TranscriptLookup: "rollout",
			WorktreeDir:      ".codex/worktrees",
			SettingsDirs:     []string{".codex"},
			EnvScrub:         []string{"CODEX_THREAD_ID", "CODEX_SANDBOX"},
			PathProbeDirs:    []string{".codex/packages/standalone/"},
		},
		PlanUsage: harness.PlanUsageCopy{
			HasUsage: true, Title: "Codex", Layout: "grouped", Notify: false,
			Storage: "identity_scoped", DefaultBucket: "codex", SurfaceBreakdown: false,
			Messages: &harness.PlanUsageMessages{
				CLIMissing:      "Install Codex, then retry.",
				UnsupportedCLI:  "Update Codex to read subscription limits, then retry.",
				NoCredentials:   "Open Codex and sign in, then retry.",
				UnsupportedAuth: "Sign in to Codex with a ChatGPT account, then retry.",
				CloudProviders:  map[string]string{},
			},
		},
		Copy: harness.Copy{
			NotInstalled:     adapter{}.NotFoundMessage(),
			Delete:           "Its process stops and it leaves the list. Codex's own session file is kept.",
			PermissionPrompt: "Codex is waiting for your answer in its terminal.",
			NotFoundReason:   adapter{}.NotFoundReason(),
		},
		Setup: harness.SetupCopy{
			PathKey:       pathKey,
			LegacyPathKey: config.LegacyAgentPathKey(string(ID)),
			LoginHelp:     &harness.LoginHelp{Argv: []string{"codex", "login", "--help"}, Text: "Usage: codex login"},
			Updates: map[string]harness.Update{
				"native":    {Command: "curl -fsSL https://chatgpt.com/codex/install.sh | sh"},
				"brew_cask": {Command: "brew upgrade --cask codex"},
				"npm":       {Command: "npm install -g @openai/codex@latest"},
			},
		},
	}
}

// CLILaunchArgs is `workbench launch-args --agent codex`: codex_path from
// the config, else the Env's lookup (its override first), then the launch
// flags. No codex binary is harness.ErrBinaryNotFound (and still
// devpack.ErrCodexNotFound).
func (module) CLILaunchArgs(e harness.Env, s harness.SessionLaunch) (harness.LaunchArgs, error) {
	find := func() (string, error) { return FindBinary(""), nil }
	if o, ok := e.Overrides[ID]; ok && o.Binary != nil {
		find = o.Binary
	}
	la, err := CodexLaunchArgs(e.Config, s.CLI, s.WorkbenchID, find, s.MCPArgs...)
	if errors.Is(err, devpack.ErrCodexNotFound) {
		return la, fmt.Errorf("%w: %w", harness.ErrBinaryNotFound, err)
	}
	return la, err
}

var (
	_ harness.Presenter   = module{}
	_ harness.CLILauncher = module{}
)
