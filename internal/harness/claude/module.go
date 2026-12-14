package claude

import (
	"context"
	"errors"
	"maps"
	"os"
	"path/filepath"

	"watchtower/internal/agentkind"
	"watchtower/internal/devpack"
	"watchtower/internal/harness"
	"watchtower/internal/providers"
	"watchtower/internal/providers/caps"
	"watchtower/internal/sessionagent"
)

// ID is the Claude harness's id: the agent kind and the provider id.
const ID = harness.ID(agentkind.Claude)

// init registers the module and makes it the agent devpack sets workbench
// folders up for, with its folder-install hook rows.
func init() {
	harness.Register(New())
	devpack.UseWorkbenchHooks(ID, adapter{})
}

// New is the Claude harness module: Claude Code as a workbench session
// agent and as an LLM transport. internal/harness/all registers it.
func New() harness.Harness { return module{} }

// module is the Claude harness. The host packages it serves (sessionagent,
// …) find its roles through the registry by their own interfaces;
// harness's facets are the cross-package markers.
type module struct{}

func (module) ID() harness.ID { return ID }

// Info keeps agentkind's row for Claude word for word: the registry's row
// replaces the table's, and these strings are on screen and in
// agent_label.
func (module) Info() harness.Info {
	return harness.Info{
		Label:       "claude-code",
		DisplayName: "Claude Code",
		ProductName: "Claude Code",
		DocsURL:     "https://code.claude.com/docs/en/setup",
		Tag:         "Claude",
		Icon:        "sparkle",
		Tint:        "purple",
		WireAgent:   adapter{}.WireAgent(),
	}
}

// Caps: a session is launched by the Desktop (LaunchViaCLI false), chats
// reach the owner's claude.ai connectors, and quota failures route to the
// fallback.
func (module) Caps() harness.Caps {
	llm, _ := caps.For(string(ID))
	return harness.Caps{
		Session:             adapter{}.Caps(),
		LLM:                 llm,
		AssistantConnectors: true,
		Quota:               llm.Quota,
		Unsupported:         maps.Clone(unsupported),
	}
}

func (module) Setup() harness.Setup { return setup{} }

// SessionAdapter is the module's workbench session adapter
// (sessionagent's registry-backed adapter list reads it).
func (module) SessionAdapter() sessionagent.Adapter { return adapter{} }

// SessionAgent facet: the session adapter's answers.

func (module) Normalize(raw []byte) (harness.Event, error) { return adapter{}.Normalize(raw) }
func (module) ComposerNewline() []byte                     { return adapter{}.ComposerNewline() }
func (module) ComposerExactBackspace() bool                { return adapter{}.ComposerExactBackspace() }
func (module) NotFoundReason() string                      { return adapter{}.NotFoundReason() }
func (module) NotFoundMessage() string                     { return adapter{}.NotFoundMessage() }
func (module) StoresTranscriptPath() bool                  { return adapter{}.StoresTranscriptPath() }

// LegacyHookCommands is the per-verb hook lines older installs run
// (adapter.LegacyHookCommands, beside the hook table).
func (module) LegacyHookCommands() []harness.LegacyHook { return adapter{}.LegacyHookCommands() }

// LaunchRecipe is a new session's argv with the session id as a
// placeholder: the same command LaunchCommand builds today. A resume and a
// first prompt stay LaunchCommand's until the Desktop builds its argv from
// the recipe (plan 2026-12-13-harness-modules-phase0, Task 10).
func (module) LaunchRecipe() harness.LaunchRecipe {
	return harness.LaunchRecipe{Binary: "claude", Args: []string{"--session-id", harness.PlaceholderSessionID}}
}

// LLM facet.

// ClassifyFailure is the typed failure err carries (the transport wraps
// every failed call in one), else an unknown failure of this provider.
func (module) ClassifyFailure(err error) providers.Failure {
	var f *providers.Failure
	if errors.As(err, &f) {
		return *f
	}
	return providers.Failure{Provider: string(ID), Category: providers.Unknown, Cause: err}
}

// Feed: Claude Code's transcripts live under its config dir's projects.

// TranscriptDir is the Claude config dir the transcripts live under.
func (module) TranscriptDir(e harness.Env) string { return home(e) }

// home is the Claude config dir: the Env override, else ~/.claude (never
// $CLAUDE_CONFIG_DIR: the transcript readers' dual path rule). With no home
// dir it is ".claude", as agentlog.DefaultClaudeDir has always answered.
func home(e harness.Env) string {
	if o, ok := e.Overrides[ID]; ok && o.Home != nil {
		return o.Home()
	}
	h, _ := os.UserHomeDir()
	return filepath.Join(h, ".claude")
}

// setup finds, installs and signs in to Claude Code.
type setup struct{}

// Binary is the configured path (agents.claude.path, else claude_path) when
// it names a file, else the Env's finder (FindBinary by default); "" when none finds it.
func (setup) Binary(e harness.Env) (string, string) {
	override := ""
	if e.Config != nil {
		override = e.Config.AgentPath(string(ID))
	}
	find := func() string { return FindBinary("") }
	if o, ok := e.Overrides[ID]; ok && o.Binary != nil {
		find = func() string {
			p, err := o.Binary()
			if err != nil {
				return ""
			}
			return p
		}
	}
	return resolveBinary(override, find), "claude"
}

// InstallRecipe is the vendor's installer, the command the Desktop's
// onboarding shows.
func (setup) InstallRecipe() harness.Install {
	// The cask and the npm package are the ones the Desktop's updater
	// upgrades (ClaudeSessionAgent's update commands).
	return harness.Install{BrewCask: "claude-code", NPM: "@anthropic-ai/claude-code",
		Native: "curl -fsSL https://claude.ai/install.sh | bash"}
}

// LoginArgv is the sign-in the Desktop runs today (ClaudeSessionAgent's
// signInArguments): `claude auth login`.
func (setup) LoginArgv() []string { return []string{"claude", "auth", "login"} }

// AuthStatus: no binary is not installed — FindBinary's last resort, the
// bare name "claude" left for exec to report, counts as none; Claude Code
// keeps its sign-in in the login keychain, which nothing here reads, so an
// installed one is unknown.
func (s setup) AuthStatus(_ context.Context, e harness.Env) harness.AuthState {
	if p, _ := s.Binary(e); p == "" || !filepath.IsAbs(p) {
		return harness.AuthNotInstalled
	}
	return harness.AuthUnknown
}
