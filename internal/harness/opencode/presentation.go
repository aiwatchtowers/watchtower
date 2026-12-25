package opencode

import (
	"path/filepath"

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
			// The shell tool's own description names it (L0, 2.5.1).
			EnvScrub:      []string{"OPENCODE_SESSION_ID"},
			PathProbeDirs: []string{nativeDir + "/"},
			SessionID:     &sessionIDFormat,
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
			// `auth login` asks for a provider in the terminal before any
			// browser opens.
			LoginNote: "Pick a provider in the terminal below and sign in to it. " +
				"When it’s done, this closes and Watchtower checks again.",
			Updates: map[string]harness.Update{
				"native":       {Args: []string{"upgrade"}},
				"brew_formula": {Command: "brew upgrade opencode"},
				"npm":          {Command: "npm install -g " + npmPackage + "@latest"},
			},
		},
	}
}

// sessionIDFormat is OpenCode's session id: `ses_` and 26 characters of
// 0-9A-Za-z.
var sessionIDFormat = harness.SessionIDFormat{Prefix: "ses_", Random: 26}

// CLILaunchArgs is `workbench launch-args --agent opencode`: the binary, its
// folder for PATH (the npm shim finds node next to it), and the flags of a
// session of its own process (--standalone; L0). The workbench's tools and
// the plugin come from the config folder PrepareSession writes, not from
// here.
func (module) CLILaunchArgs(e harness.Env, _ harness.SessionLaunch) (harness.LaunchArgs, error) {
	path, _ := setup{}.Binary(e)
	if path == "" {
		return harness.LaunchArgs{}, harness.ErrBinaryNotFound
	}
	return harness.LaunchArgs{Binary: path, PathPrepend: filepath.Dir(path), Args: []string{"--standalone"},
		SessionFlag: "-s", PromptFlag: "-p"}, nil
}

var (
	_ harness.Presenter   = module{}
	_ harness.CLILauncher = module{}
)
