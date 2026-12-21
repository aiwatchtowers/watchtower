package opencode

import (
	"watchtower/internal/config"
	"watchtower/internal/harness"
)

// Presentation is OpenCode's Swift-side row.
func (module) Presentation() harness.Presentation {
	return harness.Presentation{
		Session: &harness.SessionProfile{
			// CR submits, LF inserts a line break, Backspace erases one
			// character (L0-6).
			Input:            harness.InputProfile{Submit: "\r", Newline: "\n", SettleMS: 500, ExactDraft: true, PasteSettleMS: 150},
			TranscriptLookup: "none",
			SettingsDirs:     []string{".opencode"},
			EnvScrub:         []string{},
			PathProbeDirs:    []string{nativeDir + "/"},
		},
		Copy: harness.Copy{
			NotInstalled:     adapter{}.NotFoundMessage(),
			Delete:           "Its process stops and it leaves the list. OpenCode's own session record is kept.",
			PermissionPrompt: "OpenCode is waiting for your answer in its terminal.",
			NotFoundReason:   adapter{}.NotFoundReason(),
		},
		Setup: harness.SetupCopy{
			PathKey:       pathKey,
			LegacyPathKey: config.LegacyAgentPathKey(string(ID)),
			LoginHelp:     &harness.LoginHelp{Argv: []string{"opencode", "auth", "login", "--help"}, Text: "opencode auth login"},
			Updates: map[string]harness.Update{
				"native":       {Args: []string{"upgrade"}},
				"brew_formula": {Command: "brew upgrade opencode"},
				"npm":          {Command: "npm install -g " + npmPackage + "@latest"},
			},
		},
	}
}

var _ harness.Presenter = module{}
