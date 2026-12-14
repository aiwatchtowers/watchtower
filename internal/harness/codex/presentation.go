package codex

import (
	"errors"
	"fmt"

	"watchtower/internal/devpack"
	"watchtower/internal/harness"
)

// Info's presentation fields and the row `agents --json` carries for Codex:
// the values CodexSessionAgent and AgentInputProfile.codex spell in Swift
// today (plan 2026-12-13-harness-modules-phase0, Task 9).

// Presentation is Codex's Swift-side row.
func (module) Presentation() harness.Presentation {
	return harness.Presentation{
		Session: &harness.SessionProfile{
			// CR submits a bracketed paste as one prompt; Ctrl+J (LF)
			// inserts a line break; a draft is never erased rune by rune.
			Input:            harness.InputProfile{Submit: "\r", Newline: "\n", SettleMS: 500, ExactDraft: false},
			TranscriptLookup: "rollout",
			WorktreeDir:      ".codex/worktrees",
			SettingsDirs:     []string{".codex"},
			EnvScrub:         []string{"CODEX_THREAD_ID", "CODEX_SANDBOX"},
			PathProbeDirs:    []string{".codex/packages/standalone/"},
		},
		PlanUsage: harness.PlanUsageCopy{HasUsage: true, Title: "Codex", Layout: "grouped", Notify: false},
		Copy: harness.Copy{
			NotInstalled:     adapter{}.NotFoundMessage(),
			PermissionPrompt: "Codex is waiting for your answer in its terminal.",
			NotFoundReason:   adapter{}.NotFoundReason(),
		},
	}
}

// CLILaunchArgs is `workbench launch-args --agent codex`: codex_path from
// the config, else the Env's lookup (its override first), then the launch
// flags. No codex binary is harness.ErrBinaryNotFound (and still
// devpack.ErrCodexNotFound).
func (module) CLILaunchArgs(e harness.Env, bin string, workbenchID int64) (harness.LaunchArgs, error) {
	find := func() (string, error) { return FindBinary(""), nil }
	if o, ok := e.Overrides[ID]; ok && o.Binary != nil {
		find = o.Binary
	}
	la, err := CodexLaunchArgs(e.Config, bin, workbenchID, find)
	if errors.Is(err, devpack.ErrCodexNotFound) {
		return la, fmt.Errorf("%w: %w", harness.ErrBinaryNotFound, err)
	}
	return la, err
}

var (
	_ harness.Presenter   = module{}
	_ harness.CLILauncher = module{}
)
