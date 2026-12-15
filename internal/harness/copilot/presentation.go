package copilot

import "watchtower/internal/harness"

// Presentation is the module's UI copy and the Desktop's terminal profile:
// Enter (CR) submits once start-up finishes, no composer newline key was
// captured, Backspace erases one character (capture 0.4); the transcript is
// the session's events file under session-state (Task C3); the hook
// processes carry COPILOT_CLI (capture 0.3); the Desktop's lookup probes
// the install script's ~/.local/bin, as findBinary does (resolve.go).
func (Module) Presentation() harness.Presentation {
	return harness.Presentation{
		Session: &harness.SessionProfile{
			Input:            harness.InputProfile{Submit: "\r", SettleMS: 500, ExactDraft: true},
			TranscriptLookup: "session_state",
			SettingsDirs:     []string{},
			EnvScrub:         []string{"COPILOT_CLI"},
			PathProbeDirs:    []string{".local/bin/"},
		},
		Copy: harness.Copy{
			NotInstalled:   "GitHub Copilot CLI is not installed. Install it with `brew install copilot-cli` or `npm install -g @github/copilot`, then run `copilot login`.",
			NotFoundReason: adapter{}.NotFoundReason(),
		},
	}
}

var _ harness.Presenter = Module{}
