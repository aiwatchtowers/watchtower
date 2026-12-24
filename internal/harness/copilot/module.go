package copilot

import (
	"maps"

	"watchtower/internal/harness"
	"watchtower/internal/harness/llmclient"
	"watchtower/internal/providers/caps"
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
// session agent (session.go), Task C3 the feed (feed_events.go), Task C7 the
// LLM transport (llm.go, clients.go).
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

// llmCaps is the transport's capability row.
//
// No Quick Connections: an ACP agent takes a server whole, so its tools
// cannot be narrowed to the owner's list. No ReservePeer: never a default
// fallback. No Connect: that Copilot runs our MCP tools without asking for a
// permission is not proven, and a request is refused.
var llmCaps = caps.Capabilities{Tools: caps.ToolsWatchtower, ToolEvents: true, TextStream: "token", Usage: "split",
	Images: true, ReadFolder: caps.ReadFolderNone, TurnCap: "none", Interrupt: "kill_turn", Connect: caps.ConnectNone}

// Caps implements harness.Harness.
func (Module) Caps() harness.Caps {
	return harness.Caps{LLM: llmCaps, Session: adapter{}.Caps(), Unsupported: maps.Clone(unsupported)}
}

// ProviderRow implements harness.ProviderRow; run `make gen-agents` after a
// change here or in llmCaps.
func (Module) ProviderRow() caps.ModuleRow {
	const name = "GitHub Copilot"
	return caps.ModuleRow{
		DisplayName: name,
		Kind:        "cli",
		// "auto" lets Copilot pick: the models depend on the owner's plan and
		// organization, and the CLI has no command that lists them.
		DefaultLight:  "auto",
		DefaultStrong: "auto",
		ReportName:    name,
		ReportOption:  name,
		Subscription: caps.Subscription{
			AgentName: name,
			Plan:      "your GitHub Copilot plan",
			Usage: "your own GitHub Copilot plan and count toward its usage limits, " +
				"the same as when you use GitHub Copilot yourself",
			Limit: "GitHub Copilot's",
		},
	}
}

// Setup implements harness.Harness.
func (Module) Setup() harness.Setup { return setup{} }

// probeNotHome is why a setup/auth cell that reads a state from the home
// folder fixtures is no cell of this module.
const probeNotHome = "the sign-in state comes from the exit of `copilot sessions list --remote --json`, not from a home folder: the suite's binary exits 0, which reads as signed in; TestCopilotAuthStatusProbe covers the other exits"

// unsupported are the conformance cells Copilot cannot pass, with why.
// Each later task adds the cells of the facet it builds.
var unsupported = map[string]string{
	"failure/quota":                         "Copilot tells no plan quota apart from a rate limit, so a used-up allowance is typed rate_limit without a reset time (no quota capability)",
	"llm/batch/fail-quota":                  "Copilot tells no plan quota apart from a rate limit (no quota capability)",
	"llm/chat/fail-quota":                   "Copilot tells no plan quota apart from a rate limit (no quota capability)",
	"llm/chat/pdf":                          "the Copilot chat takes no PDF attachment (no pdfs capability)",
	"llm/chat/quick-connection-tool":        "ACP cannot limit a mounted server to the allowed tools, so quick connections are not mounted (no quick_connections capability)",
	"llm/chat/web-search":                   "Watchtower's transport gives Copilot no web search (no web_search capability)",
	"llm/stream/fail-quota":                 "Copilot tells no plan quota apart from a rate limit (no quota capability)",
	"llm/stream/quick-connection-tool":      "ACP cannot limit a mounted server to the allowed tools, so quick connections are not mounted (no quick_connections capability)",
	"llm/stream/read-folder":                "a one-shot call reads no folder (no read_folder capability)",
	"llm/stream/turn-cap-parallel":          "Copilot has no turn limit (no turn_cap capability)",
	"llm/stream/turn-cap-sequential":        "Copilot has no turn limit (no turn_cap capability)",
	"llm/stream/turn-cap-text":              "Copilot has no turn limit (no turn_cap capability)",
	"session/session-compressed-transcript": "Copilot writes no compressed transcript (no compressed_transcript capability)",
	"session/session-failure":               "a failed turn is not pulled from the transcript (no transcript_watch capability)",
	"session/session-idle-notice":           "Copilot gives no idle signal (no idle_signal capability)",
	"session/session-midturn-line":          "Copilot takes no input mid-turn (no midturn_input capability)",
	"session/session-not-watched":           "a failed turn is not pulled from the transcript (no transcript_watch capability)",
	"session/session-permission":            "Copilot sessions have no permission wait (no permission_wait capability)",
	"session/session-phone-refusals":        "Copilot sessions have no permission wait for the phone to refuse (no permission_wait capability)",
	"session/session-subagent-feed":         "subagents have no transcript of their own in the feed (no subagent_feed capability)",
	"session/session-subagents":             "its subagent hooks were not captured (no subagent_turns capability)",
	"session/session-unreadable-rollout":    "a failed turn is not pulled from the transcript (no transcript_watch capability)",
	"feed/format-version":                   "the session feed checks no transcript format version; Copilot's reader reads on through another events.jsonl format and shows a notice instead (TestCopilotFeedNewerVersionKeepsKnownItems)",
	"setup/auth/signed_out":                 probeNotHome + " (no exit maps to signed out: C0 capture 0.5 could not produce a signed-out answer)",
	"setup/auth/unknown":                    probeNotHome,
}

// LaunchPending keeps Copilot out of every start, default agent and agent
// flag until its session launch is wired (Task C8 removes this: the
// terminal command and its hooks route, the MCP file, the user hook file).
// The registry still knows the kind, so its rows, hooks and feed work.
func (Module) LaunchPending() string { return "its terminal launch is not built yet" }

var (
	_ harness.LaunchPending = Module{}
	_ harness.LLM           = Module{}
	_ harness.ProviderRow   = Module{}
	_ llmclient.Builder     = Module{}
)
