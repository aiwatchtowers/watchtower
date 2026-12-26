package copilot

import (
	"watchtower/internal/config"
	"watchtower/internal/harness"
)

// Presentation is the module's UI copy and the Desktop's terminal profile:
// Enter (CR) submits once start-up finishes, no composer newline key was
// captured, Backspace erases one character (capture 0.4); the paste pause
// was not captured either and is the other agents' 150 ms; the transcript
// is the session's events file under session-state (Task C3); the hook
// processes carry COPILOT_CLI (capture 0.3); the Desktop's lookup probes
// the install script's ~/.local/bin, as findBinary does (resolve.go).
func (Module) Presentation() harness.Presentation {
	return harness.Presentation{
		Session: &harness.SessionProfile{
			Input:            harness.InputProfile{Submit: "\r", SettleMS: 500, ExactDraft: true, PasteSettleMS: 150},
			TranscriptLookup: "session_state",
			SettingsDirs:     []string{},
			EnvScrub:         []string{"COPILOT_CLI"},
			PathProbeDirs:    []string{".local/bin/"},
		},
		Copy: harness.Copy{
			NotInstalled:     "GitHub Copilot CLI is not installed. Install it with `brew install copilot-cli` or `npm install -g @github/copilot`, then run `copilot login`.",
			Delete:           "Its process stops and it leaves the list. Copilot's own session files are kept.",
			PermissionPrompt: "Copilot is waiting for your answer in its terminal.",
			NotFoundReason:   adapter{}.NotFoundReason(),
		},
		Setup: harness.SetupCopy{
			PathKey:       config.AgentPathKey(string(ID)),
			LegacyPathKey: config.LegacyAgentPathKey(string(ID)),
			LoginHelp:     &harness.LoginHelp{Argv: []string{bare, "login", "--help"}, Text: "Usage: copilot login"},
			Updates: map[string]harness.Update{
				"native":    {Args: []string{"update"}},
				"brew_cask": {Command: "brew upgrade --cask copilot-cli"},
				"npm":       {Command: "npm install -g @github/copilot@latest"},
			},
		},
	}
}

var _ harness.Presenter = Module{}
