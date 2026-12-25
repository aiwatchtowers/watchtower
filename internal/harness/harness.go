// Package harness is the one interface every coding agent Watchtower drives
// implements (spec 2026-12-13-harness-modules-design): Claude Code, Codex,
// Ollama and every later harness is a module under internal/harness/<id>
// that registers itself (Register, from its init); internal/harness/all is
// the only importer of the modules. The rest of the program knows the
// interface, the capability row and the optional facets (facets.go), never
// a harness name.
//
// The package sits below internal/sessionagent and internal/providers'
// consumers: it imports config, agentkind and providers (for their types),
// and agentkind and providers read the registry back through the views it
// installs at init (views.go), so neither imports this package.
package harness

import (
	"context"

	"watchtower/internal/agentkind"
	"watchtower/internal/providers/caps"
)

// ID is a harness's id as the database, the config and the wire store it
// ("claude", "codex", …). It matches idPattern.
type ID string

// DefaultID is the harness an empty stored id means when the config names
// no default (configs written before workbench.default_agent existed).
const DefaultID = ID(agentkind.Claude)

// Info is a harness's descriptive row: data the UI and the brief show.
type Info struct {
	// Label is the agent_label value (workbench comments).
	Label string
	// DisplayName is the name for UI and brief text.
	DisplayName string
	// ProductName is the vendor's product name (subscription and report
	// copy).
	ProductName string
	// Tag is the short tag a narrow UI shows.
	Tag string
	// Icon is an SF Symbol name; Tint a design-kit tint token.
	Icon, Tint string
	// DocsURL is the harness's own documentation.
	DocsURL string
	// WireAgent is the raw agent value on the phone's wire.
	WireAgent string
}

// Caps is a harness's capability row: today's two tables in one. Register
// checks it against the facets the module implements.
type Caps struct {
	// Session is the workbench session row; zero for a harness without the
	// SessionAgent facet.
	Session SessionCaps
	// LLM is the transport row; zero for a harness without the LLM facet.
	LLM caps.Capabilities
	// LaunchViaCLI: the Desktop asks the CLI for the session's launch argv
	// (`launch-args`) instead of filling a recipe itself.
	LaunchViaCLI bool
	// Unguarded: the harness's sessions run without Watchman's guard on
	// their tool calls, so Watchman can never be armed for one, neither
	// itself nor under an armed target (db.WatchmanArmedSessions).
	Unguarded bool
	// HookPlugin: a plugin of ours, loaded into each session, runs the
	// harness's hooks. It is the only thing that asks HookPermissionEvaluate,
	// it reads the stop hook's exit code (non-zero = the turn's end was not
	// recorded), and Watchman takes a session only once its plugin reported
	// after the launch (db.SilentHookPlugin): a plugin that did not load
	// checks no tool call.
	HookPlugin bool
	// AssistantConnectors: the harness reaches the owner's claude.ai-style
	// assistant connectors (Slack Live, chat connectors).
	AssistantConnectors bool
	// Quota: the harness reports a subscription quota with its reset, so it
	// may be a fallback peer.
	Quota bool
	// Unsupported names the conformance cells the module cannot pass, each
	// with the reason (internal/harness/conformance): the suite fails on a
	// cell that neither passes nor is named here, on a named cell that
	// passes, and on a name it does not know.
	Unsupported map[string]string
}

// Harness is one coding agent. Every module implements it; the optional
// roles are facets (facets.go), found with As and With.
type Harness interface {
	ID() ID
	Info() Info
	Caps() Caps
	Setup() Setup
}

// Setup is how the harness's CLI is found, installed and signed in to.
type Setup interface {
	// Binary is the executable this harness would run: its configured or
	// overridden path when that names a file, else the lookup; bare is the
	// command name the lookup falls back to.
	Binary(e Env) (path, bare string)
	// InstallRecipe is how the owner installs or updates the CLI.
	InstallRecipe() Install
	// LoginArgv is the argv that signs the owner in, the bare command name
	// first; nil when the harness needs no sign-in. It is static: no
	// binary lookup, so the bundled registry is the same on every host.
	LoginArgv() []string
	// AuthStatus reads whether the owner is signed in; a probe that runs a
	// process ends with ctx, as AuthUnknown.
	AuthStatus(ctx context.Context, e Env) AuthState
}

// Install is the ways a harness CLI installs (spec "Data to Swift"
// setup.install); each is empty when the module does not offer it.
// Re-running a way updates the CLI.
type Install struct {
	// BrewCask is the Homebrew cask name.
	BrewCask string
	// NPM is the npm package name.
	NPM string
	// Native is the vendor's installer, as the owner would type it in a
	// login shell.
	Native string
}

// AuthState is a harness's sign-in state.
type AuthState string

// AuthState values.
const (
	AuthUnknown      AuthState = "unknown"
	AuthSignedIn     AuthState = "signed_in"
	AuthSignedOut    AuthState = "signed_out"
	AuthNotInstalled AuthState = "not_installed"
)

// LaunchRecipe is a session agent's argv with placeholders the launcher
// fills (plan 2026-12-13-harness-modules-phase0, Tasks 3 and 10): Binary is
// the command name, Args a new session's arguments in order, ResumeArgs a
// resumed one's ({resume_id}), and Prompt how a first prompt reaches the
// agent ("" when the recipe takes none).
type LaunchRecipe struct {
	Binary     string
	Args       []string
	ResumeArgs []string
	Prompt     string
}

// PromptPositional passes a first prompt as the last argument, through the
// environment so no shell quoting touches it: the launcher runs
// `exec /bin/sh -c 'exec env -u <ENV> <binary> <args> "$<ENV>"'` with the
// prompt in <ENV> (sessionagent.FirstPromptEnv), a leading "-" spaced so
// the agent never reads it as a flag.
const PromptPositional = "positional"

// LaunchRecipe placeholders.
const (
	PlaceholderSessionID = "{session_id}"
	PlaceholderBriefFile = "{brief_file}"
	PlaceholderModel     = "{model}"
	PlaceholderResumeID  = "{resume_id}"
	PlaceholderMCPConfig = "{mcp_config}"
)
