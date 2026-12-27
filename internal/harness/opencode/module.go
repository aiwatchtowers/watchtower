// Package opencode is the OpenCode harness module: the OpenCode CLI (v2) as
// a workbench session agent (spec 2026-12-13-opencode-harness-design). It
// is found, installed, signed in to, launched and followed through its
// plugin's hooks, its chat is read from the plugin's event log (feed.go), and
// agent analytics imports its session exports (analytics.go).
//
// It is also an AI provider: Watchtower's own calls run `opencode acp`
// (llm.go for a call, chat.go for the chat) on a private config that has
// permissions and nothing of the owner's (isolation.go).
package opencode

import (
	"maps"

	"watchtower/internal/agentlog"
	"watchtower/internal/harness"
	"watchtower/internal/harness/llmclient"
	"watchtower/internal/providers/caps"
	"watchtower/internal/sessionagent"
	"watchtower/internal/sessionfeed"
)

// ID is the OpenCode harness's id: the agent kind and the provider id.
const ID = harness.ID("opencode")

func init() { harness.Register(New()) }

// New is the OpenCode harness module. internal/harness/all registers it.
func New() harness.Harness { return module{} }

// module is the OpenCode harness.
type module struct{}

func (module) ID() harness.ID { return ID }

func (module) Info() harness.Info {
	return harness.Info{
		Label:       "opencode",
		DisplayName: "OpenCode",
		ProductName: "OpenCode",
		DocsURL:     "https://opencode.ai/docs/",
		Tag:         "OpenCode",
		Icon:        "curlybraces",
		Tint:        "green",
		WireAgent:   adapter{}.WireAgent(),
	}
}

// llmCaps is the transport's capability row.
//
// No Quota and no ReservePeer: OpenCode reports no plan limits, and it is
// never a default fallback. No WebSearch: no capture shows how it is offered
// or bounded. No ReadFolder yet: Client.SetReadFolder works through our own
// tools, but its live turns have not run (TestFolderLive_Turn, #3712). No
// Connect: not tried. No Quick Connections: an ACP agent takes a server whole,
// so its tools cannot be narrowed to the owner's list.
//
// No ChatGate, although Client.SetGate can hold every tool call: the chat's
// gated turns need a harness.GatedChild and a caller that wires SetGate, and
// a row that promises it without them would let such a turn run ungated.
var llmCaps = caps.Capabilities{Tools: caps.ToolsWatchtower, ToolEvents: true, TextStream: "token", Usage: "split",
	CostReported: true, Images: true, ReadFolder: caps.ReadFolderNone, TurnCap: "counted", Interrupt: "in_turn",
	WarmSession: true, Connect: caps.ConnectNone}

// ProviderRow implements harness.ProviderRow; run `make gen-agents` after a
// change here or in llmCaps. No default model: which
// ones exist depends on the providers the owner signed in to, so OpenCode
// picks one (never one of its own free models, modelRefusal). A default in
// the owner's opencode.json does not count: the calls take only the providers
// of that file.
func (module) ProviderRow() caps.ModuleRow {
	const name = "OpenCode"
	return caps.ModuleRow{
		DisplayName:  name,
		Kind:         "cli",
		ReportName:   name,
		ReportOption: name,
		Subscription: caps.Subscription{
			AgentName: name,
			Plan:      "the AI provider you signed in to in OpenCode",
			Usage: "the AI provider you signed in to in OpenCode: OpenCode sends it the text of each run, " +
				"and the runs count toward your limits or your bill there, the same as when you use OpenCode yourself",
			Limit: "your OpenCode provider's",
		},
	}
}

// Caps marks the sessions Unguarded: Normalize maps only the `shell` tool, so
// the guard of an armed session would refuse every other tool as unread. The
// plugin gate (HookPlugin) waits behind it. Before Unguarded goes, that gate
// (db.SilentHookPlugin) must compare the heartbeat with the current run's
// start: until a new run marks itself, the run before's heartbeat counts.
func (module) Caps() harness.Caps {
	return harness.Caps{LLM: llmCaps, LaunchViaCLI: true, Session: adapter{}.Caps(), Unsupported: maps.Clone(unsupported),
		Unguarded: true, HookPlugin: true}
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

// LegacyHookCommands: OpenCode never had a per-verb hook line.
func (module) LegacyHookCommands() []harness.LegacyHook { return nil }

// TranscriptDir is OpenCode's data folder, where its own copy of every chat
// is. Watchtower never opens it: the feed reads the session's event log.
func (module) TranscriptDir(e harness.Env) string { return adapter{}.Home(e) }

var (
	_ harness.SessionAgent     = module{}
	_ harness.Feed             = module{}
	_ harness.LLM              = module{}
	_ harness.ProviderRow      = module{}
	_ llmclient.Builder        = module{}
	_ harness.Analytics        = module{}
	_ agentlog.AnalyticsPuller = module{}
	_ sessionfeed.PulledFeed   = module{}
	_ sessionfeed.Dropper      = module{}
)
