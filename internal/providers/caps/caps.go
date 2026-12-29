// Package caps is the transport capability table (spec 2026-11-05 §3.3):
// what each AI provider's transport offers. It is a leaf so that config,
// which providers imports, can read the fallback pair rule too. Consumers
// read a row, never a provider name (LLMTRANSPORT-01); providers re-exports
// it as providers.Capabilities and providers.CapsFor, and `ai models --json`
// and the chat's session_ready carry it to the Desktop.
package caps

import (
	"encoding/json"
	"maps"
	"slices"
)

// Values of the string fields.
const (
	ToolsNone = "none"
	// ToolsWatchtower is the watchtower tools alone.
	ToolsWatchtower = "watchtower"
	// ToolsWithConnections is the watchtower tools plus the owner's Quick
	// Connections.
	ToolsWithConnections = "watchtower+quick_connections"

	ReadFolderNone         = "none"
	ReadFolderTools        = "tools"
	ReadFolderShellSandbox = "shell_sandbox"
	// ReadFolderFolderTools: Watchtower's own folder tools
	// (`mcp --read-folder`), the CLI's file tools closed.
	ReadFolderFolderTools = "folder_tools"

	// Connect: how the provider's agent can guide a connection (spec
	// 2026-11-21 agent connect). Browser drives Watchtower's browser, words
	// tells each step in text, none offers no guide.
	ConnectBrowser = "browser"
	ConnectWords   = "words"
	ConnectNone    = "none"
)

// Capabilities is one transport's row. JSON keys are the Swift
// ProviderCapabilities' (pinned by the shared ai_models_capabilities.json).
type Capabilities struct {
	// Tools: none | watchtower | watchtower+quick_connections.
	Tools string `json:"tools"`
	// ToolEvents: each tool call is a visible step.
	ToolEvents bool `json:"tool_events"`
	// TextStream: token | message | final.
	TextStream string `json:"text_stream"`
	// Usage: none | totals | split (fresh input, cache, output).
	Usage        string `json:"usage"`
	CostReported bool   `json:"cost_reported"`
	Images       bool   `json:"images"`
	PDFs         bool   `json:"pdfs"`
	WebSearch    bool   `json:"web_search"`
	// ReadFolder: none | tools | shell_sandbox | folder_tools.
	ReadFolder string `json:"read_folder"`
	// TurnCap: native | counted | none (unit: model turns).
	TurnCap string `json:"turn_cap"`
	// Interrupt: in_turn | kill_turn.
	Interrupt   string `json:"interrupt"`
	WarmSession bool   `json:"warm_session"`
	// AssistantConnectors: the provider reaches the owner's account
	// connectors (claude.ai tools); old wire key claude_ai_tools.
	AssistantConnectors bool `json:"claude_ai_tools"`
	// ReservePeer is the provider a fallback pairs this one with; "" =
	// none, so this provider is never in a fallback pair (ask #937's rule).
	ReservePeer string `json:"reserve_peer"`
	// Quota: the provider reports a subscription quota with its reset.
	Quota bool `json:"quota"`
	// Connect: browser | words | none — how the provider's agent can guide
	// the owner through connecting a source.
	Connect string `json:"connect"`
	// ChatGate: every tool call of the provider's chat run can be held for
	// the owner's answer (chat workbench parity spec 2026-12-03). Only such
	// a provider runs a read-folder turn with the chat tools: a provider
	// without it (codex's shell reads under its sandbox with no press) keeps
	// a read-folder turn tool-free (`ai query` refuses the pair).
	ChatGate bool `json:"chat_gate"`
	// LocalServer: the provider's models run on a server whose address the
	// owner sets, so a model may run on this Mac and its answers may quote
	// raw text kept here (ai.local_only). Whether one does is for the
	// transport to check. Not in the JSON: the Desktop reads it from the
	// registry row's kind.
	LocalServer bool `json:"-"`
}

// MarshalJSON writes the row with the neutral assistant_connectors key
// beside claude_ai_tools, same value (harness-modules P3 shim: Swift reads
// the neutral key; the old one stays for older readers, no removal date).
func (c Capabilities) MarshalJSON() ([]byte, error) {
	type plain Capabilities
	return json.Marshal(struct {
		plain
		Neutral bool `json:"assistant_connectors"`
	}{plain(c), c.AssistantConnectors})
}

// table is every provider's row, by provider id: the ones written here, and
// the ones the harness modules declare themselves (module_rows.go).
var table = map[string]Capabilities{
	"claude": {Tools: ToolsWithConnections, ToolEvents: true, TextStream: "token", Usage: "split",
		CostReported: true, Images: true, PDFs: true, WebSearch: true, ReadFolder: ReadFolderTools,
		TurnCap: "native", Interrupt: "in_turn", WarmSession: true, AssistantConnectors: true,
		ReservePeer: "codex", Quota: true, Connect: ConnectBrowser, ChatGate: true},
	// WebSearch: the chat session's codex runs search the cached index
	// (codex.Client.SetWebSearch, ask #533); every other codex run has it off.
	"codex": {Tools: ToolsWithConnections, ToolEvents: true, TextStream: "message", Usage: "split",
		Images: true, WebSearch: true, ReadFolder: ReadFolderShellSandbox, TurnCap: "counted", Interrupt: "kill_turn",
		ReservePeer: "claude", Quota: true, Connect: ConnectWords},
	// The chat and `ai query --tools chat` run runtime B (agentloop) with
	// the watchtower tools and the Quick Connections.
	"ollama": {Tools: ToolsWithConnections, ToolEvents: true, TextStream: "token", Usage: "totals",
		ReadFolder: ReadFolderNone, TurnCap: "native", Interrupt: "kill_turn", Connect: ConnectNone,
		LocalServer: true},
}

// For is id's row; false for an unknown id.
func For(id string) (Capabilities, bool) {
	c, ok := table[id]
	return c, ok
}

// IDs is every provider id with a row, sorted: the completeness guard
// checks it against the provider registry in both directions.
func IDs() []string { return slices.Sorted(maps.Keys(table)) }

// LocalServerIDs is every provider id whose row says LocalServer, sorted.
func LocalServerIDs() []string {
	return slices.DeleteFunc(IDs(), func(id string) bool { return !table[id].LocalServer })
}

// HasTools reports whether the transport runs the watchtower tools.
func (c Capabilities) HasTools() bool { return c.Tools != "" && c.Tools != ToolsNone }

// ReadsFolder reports whether the transport can read a folder's files.
func (c Capabilities) ReadsFolder() bool { return c.ReadFolder != "" && c.ReadFolder != ReadFolderNone }
