// Package agy is the Antigravity CLI harness module (Google's agy).
package agy

import (
	"maps"

	"watchtower/internal/devpack"
	"watchtower/internal/harness"
	"watchtower/internal/harness/llmclient"
	"watchtower/internal/providers/caps"
	"watchtower/internal/sessionagent"
	"watchtower/internal/sessionfeed"
)

// ID is the Antigravity CLI harness's id: the agent kind, the provider id and
// the config key agents.agy.
const ID harness.ID = "agy"

// bare is the command name the binary lookup falls back to.
const bare = "agy"

func init() { harness.Register(New()) }

// New is the Antigravity harness module. internal/harness/all registers it.
func New() harness.Harness { return module{} }

// module is the Antigravity harness: Setup, the provider row and the LLM
// transport over ACP (llm.go, chat.go, clients.go), a session agent started
// through `workbench launch-args` (launch.go, with the folder trust of
// trust.go), the plan-usage reader the daemon polls (plan_usage.go), and the
// agent coach's files (coach.go).
// The session feed reads its transcripts (feed.go); its analytics import nothing.
type module struct{}

// ID implements harness.Harness.
func (module) ID() harness.ID { return ID }

// Info implements harness.Harness.
func (module) Info() harness.Info {
	return harness.Info{
		Label:       "agy",
		DisplayName: "Antigravity",
		ProductName: "Antigravity CLI",
		DocsURL:     "https://antigravity.google/docs/cli/reference",
		Tag:         "Antigravity",
		Icon:        "arrow.up.circle",
		Tint:        "gray",
		WireAgent:   adapter{}.WireAgent(),
	}
}

// llmCaps are the transport's capabilities. No ChatGate: agy runs
// list_resources unasked, so the owner cannot be asked about every call
// (toolGuard). Quota is the plan-usage reader; no quota refusal of a call has
// been captured. It makes agy no default reserve of another provider: ReservePeer is
// empty.
var llmCaps = caps.Capabilities{
	Tools: caps.ToolsWatchtower, ToolEvents: true, TextStream: "token", Usage: "split", Images: true,
	ReadFolder: caps.ReadFolderFolderTools, TurnCap: "counted", Interrupt: "in_turn", WarmSession: true, Connect: caps.ConnectNone,
	Quota: true,
}

// Caps implements harness.Harness.
func (module) Caps() harness.Caps {
	return harness.Caps{LLM: llmCaps, Quota: llmCaps.Quota, Session: adapter{}.Caps(), LaunchViaCLI: true, Unguarded: true, Unsupported: maps.Clone(unsupported)}
}

// ProviderRow implements harness.ProviderRow; run `make gen-agents` after a
// change here or in llmCaps. No default model: which ones exist depends on the
// owner's account, so agy picks its own default. No LiveModels: that catalog
// path asks an Ollama server, and none starts `agy models` (Models).
func (module) ProviderRow() caps.ModuleRow {
	const name = "Antigravity"
	return caps.ModuleRow{
		DisplayName:  name,
		Kind:         "cli",
		ReportName:   name,
		ReportOption: name,
		Subscription: caps.Subscription{
			AgentName: "Antigravity CLI",
			Plan:      "the Google account or API key set up in Antigravity CLI",
			Usage: "the Google account or API key set up in Antigravity CLI, " +
				"and the runs count toward your limits or your bill there, the same as when you use Antigravity CLI yourself",
			Limit: "Antigravity's",
		},
	}
}

// Setup implements harness.Harness.
func (module) Setup() harness.Setup { return setup{} }

// SessionAdapter implements harness.SessionAgent.
func (module) SessionAdapter() sessionagent.Adapter { return adapter{} }

// Normalize and the rest of harness.SessionAgent are the adapter's own.
func (module) Normalize(raw []byte) (harness.Event, error) { return adapter{}.Normalize(raw) }
func (module) ComposerNewline() []byte                     { return adapter{}.ComposerNewline() }
func (module) ComposerExactBackspace() bool                { return adapter{}.ComposerExactBackspace() }
func (module) NotFoundReason() string                      { return adapter{}.NotFoundReason() }
func (module) NotFoundMessage() string                     { return adapter{}.NotFoundMessage() }
func (module) StoresTranscriptPath() bool                  { return adapter{}.StoresTranscriptPath() }
func (module) StopContinuation(reason string) []byte       { return stopContinuation(reason) }
func (module) StopMessage(path string) (string, error)     { return lastMessage(path) }
func (module) LegacyHookCommands() []harness.LegacyHook    { return nil }

// ReportsToolCalls implements harness.ToolCallReporter.
func (module) ReportsToolCalls() bool { return adapter{}.ReportsToolCalls() }

// TranscriptDir implements harness.Feed.
func (module) TranscriptDir(e harness.Env) string { return adapter{}.Home(e) }

// AnalyticsRoots implements harness.Analytics: no folder is scanned
// (Caps().Session.Analytics is off) until the importer reads its transcripts.
func (module) AnalyticsRoots(harness.Env) []string { return nil }

// AnalyticsReport implements harness.Analytics: nothing is imported, so no
// event counts in a rate and the report's texts keep their neutral wording.
func (module) AnalyticsReport() harness.AnalyticsReport { return harness.AnalyticsReport{} }

var (
	_ harness.LLM               = module{}
	_ harness.ProviderRow       = module{}
	_ llmclient.Builder         = module{}
	_ harness.Analytics         = module{}
	_ harness.SessionAgent      = module{}
	_ harness.ToolCallReporter  = module{}
	_ harness.WorkbenchSetup    = module{}
	_ devpack.FolderInstaller   = module{}
	_ harness.StopContinuer     = module{}
	_ harness.StopMessageReader = module{}
	_ harness.PlanUsage         = module{}
	_ harness.Presenter         = module{}
	_ harness.Feed              = module{}
	_ sessionfeed.PulledFeed    = module{}
)
