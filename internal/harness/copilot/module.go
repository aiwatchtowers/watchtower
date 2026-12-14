package copilot

import (
	"maps"

	"watchtower/internal/harness"
)

// ID is the Copilot harness's id: the agent kind, the provider id and the
// config key agents.copilot.
const ID harness.ID = "copilot"

// bare is the command name the binary lookup falls back to.
const bare = "copilot"

func init() { harness.Register(New()) }

// New is the Copilot harness module. internal/harness/all registers it.
func New() harness.Harness { return Module{} }

// Module is the Copilot harness. Task C1 gives it Setup, Task C2 the
// session agent (session.go), Task C3 the feed (feed_events.go); the LLM
// transport comes with the later tasks of plan 2026-12-14-copilot-harness, each declaring its facets
// and caps.
type Module struct{}

// ID implements harness.Harness.
func (Module) ID() harness.ID { return ID }

// Info implements harness.Harness.
func (Module) Info() harness.Info {
	return harness.Info{
		Label:       "copilot-cli",
		DisplayName: "Copilot",
		ProductName: "GitHub Copilot CLI",
		DocsURL:     "https://github.com/github/copilot-cli",
		Tag:         "Copilot",
		Icon:        "chevron.left.forwardslash.chevron.right",
		Tint:        "blue",
		WireAgent:   adapter{}.WireAgent(),
	}
}

// Caps implements harness.Harness: the session agent's caps (Task C2), no
// transport row yet (Task C7).
func (Module) Caps() harness.Caps {
	return harness.Caps{Session: adapter{}.Caps(), Unsupported: maps.Clone(unsupported)}
}

// Setup implements harness.Harness.
func (Module) Setup() harness.Setup { return setup{} }

// probeNotHome is why a setup/auth cell that reads a state from the home
// folder fixtures is no cell of this module.
const probeNotHome = "the sign-in state comes from the exit of `copilot sessions list --remote --json`, not from a home folder: the suite's binary exits 0, which reads as signed in; TestCopilotAuthStatusProbe covers the other exits"

// unsupported are the conformance cells Copilot cannot pass, with why.
// Each later task adds the cells of the facet it builds.
var unsupported = map[string]string{
	"feed/format-version":   "the session feed checks no transcript format version; Copilot's reader reads on through another events.jsonl format and shows a notice instead (TestCopilotFeedNewerVersionKeepsKnownItems)",
	"setup/auth/signed_out": probeNotHome + " (no exit maps to signed out: C0 capture 0.5 could not produce a signed-out answer)",
	"setup/auth/unknown":    probeNotHome,
}

// LaunchPending keeps Copilot out of every start, default agent and agent
// flag until its session launch is wired (Task C8 removes this: the
// terminal command and its hooks route, the MCP file, the user hook file).
// The registry still knows the kind, so its rows, hooks and feed work.
func (Module) LaunchPending() string { return "its terminal launch is not built yet" }

var _ harness.LaunchPending = Module{}
