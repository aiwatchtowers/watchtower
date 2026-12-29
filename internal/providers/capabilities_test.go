package providers

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/config"
)

// Every row of the spec's §3.3 table (2026-11-05), field by field; codex's
// web_search is on since the owner's L5 decision (ask #533).
func TestCapabilities_TableMatchesSpec(t *testing.T) {
	want := map[string]Capabilities{
		"claude": {Tools: "watchtower+quick_connections", ToolEvents: true, TextStream: "token", Usage: "split",
			CostReported: true, Images: true, PDFs: true, WebSearch: true, ReadFolder: "tools", TurnCap: "native",
			Interrupt: "in_turn", WarmSession: true, AssistantConnectors: true, ReservePeer: "codex", Quota: true,
			Connect: "browser", ChatGate: true},
		"codex": {Tools: "watchtower+quick_connections", ToolEvents: true, TextStream: "message", Usage: "split",
			Images: true, WebSearch: true, ReadFolder: "shell_sandbox", TurnCap: "counted", Interrupt: "kill_turn",
			ReservePeer: "claude", Quota: true, Connect: "words"},
		"ollama": {Tools: "watchtower+quick_connections", ToolEvents: true, TextStream: "token", Usage: "totals",
			ReadFolder: "none", TurnCap: "native", Interrupt: "kill_turn", Connect: "none", LocalServer: true},
		"opencode": {Tools: "watchtower", ToolEvents: true, TextStream: "token", Usage: "split",
			CostReported: true, Images: true, ReadFolder: "folder_tools", TurnCap: "counted", Interrupt: "in_turn",
			WarmSession: true, Connect: "none"},
		"copilot": {Tools: "watchtower", ToolEvents: true, TextStream: "token", Usage: "split",
			Images: true, ReadFolder: "folder_tools", TurnCap: "counted", Interrupt: "kill_turn", Connect: "none"},
		"agy": {Tools: "watchtower", ToolEvents: true, TextStream: "token", Usage: "split",
			Images: true, ReadFolder: "folder_tools", TurnCap: "counted", Interrupt: "in_turn", WarmSession: true, Quota: true, Connect: "none"},
	}
	for _, p := range All() {
		got, ok := CapsFor(p.ID)
		require.True(t, ok, p.ID)
		assert.Equal(t, want[p.ID], got, p.ID)
		assert.Equal(t, got, p.Caps, "%s: the registry row carries its capabilities", p.ID)
	}
	assert.Len(t, All(), len(want))
	_, ok := CapsFor("gemini")
	assert.False(t, ok, "an unknown provider has no row")
}

// The registry, the capability table and config's known ids are one set:
// an id missing from one would be skipped or refused without a word.
func TestCapabilities_OneProviderSet(t *testing.T) {
	for _, p := range All() {
		_, ok := CapsFor(p.ID)
		assert.True(t, ok, "%s: no capability row", p.ID)
		assert.True(t, config.KnownAIProvider(p.ID), "%s: not a known config provider", p.ID)
	}
	for _, id := range []string{"claude", "codex", "ollama", "opencode", "copilot", "agy", "gemini", ""} {
		_, inTable := CapsFor(id)
		assert.Equal(t, config.KnownAIProvider(id), inTable, id)
	}
	assert.Equal(t, CapsOf("claude"), CapsOf(""), `"" is the default provider`)
	assert.Equal(t, Capabilities{}, CapsOf("gemini"), "an unknown id takes nothing")
	assert.True(t, RunsChild("claude"))
	assert.True(t, RunsChild("codex"))
	assert.True(t, RunsChild("opencode"))
	assert.True(t, RunsChild("copilot"))
	assert.True(t, RunsChild("agy"))
	assert.False(t, RunsChild("ollama"))
	assert.False(t, RunsChild("gemini"))
	assert.True(t, PairsFor(nil, "", "codex"), `"" pairs as the default provider`)
}

// LOCAL-01 names Claude and Codex as the only ones that may get ticked data.
// A new provider that would pass here goes to the owner first.
func TestTakesTicked(t *testing.T) {
	var takes []string
	for _, p := range All() {
		if TakesTicked(p.ID) {
			takes = append(takes, p.ID)
		}
	}
	assert.ElementsMatch(t, []string{"claude", "codex"}, takes)
	assert.True(t, TakesTicked(""), `"" is the default provider`)
	assert.False(t, TakesTicked("gemini"))
}

// The JSON keys the Desktop decodes (ProviderCapabilities.swift).
func TestCapabilities_JSONKeysPinned(t *testing.T) {
	c, _ := CapsFor("claude")
	b, err := json.Marshal(c)
	require.NoError(t, err)
	var m map[string]any
	require.NoError(t, json.Unmarshal(b, &m))
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	assert.ElementsMatch(t, []string{"tools", "tool_events", "text_stream", "usage", "cost_reported", "images",
		"pdfs", "web_search", "read_folder", "turn_cap", "interrupt", "warm_session", "claude_ai_tools",
		"reserve_peer", "quota", "connect", "chat_gate", "assistant_connectors"}, keys)
	assert.Equal(t, m["claude_ai_tools"], m["assistant_connectors"], "the P3 shim: both keys, same value")
}

// The chat gate (chat workbench parity, 2026-12-03): only claude holds each
// tool call of a chat run for the owner, so only claude runs a read-folder
// turn with the chat tools; codex's shell and ollama's runtime B do not.
func TestCaps_ChatGateOnlyClaude(t *testing.T) {
	want := map[string]bool{"claude": true, "codex": false, "ollama": false, "opencode": false, "copilot": false, "agy": false}
	for _, p := range All() {
		got, ok := CapsFor(p.ID)
		require.True(t, ok, p.ID)
		assert.Equal(t, want[p.ID], got.ChatGate, p.ID)
	}
	assert.Len(t, All(), len(want), "a new provider names its chat gate here")
	assert.False(t, CapsOf("gemini").ChatGate, "an unknown id has no gate")
}

// The Desktop reads a local server from the registry row's kind
// (AIModelCatalog.isLocalServer), Go from the capability: they agree.
func TestCaps_LocalServerIsWhatTheDesktopReadsFromKind(t *testing.T) {
	for _, p := range All() {
		assert.Equal(t, p.Kind == "http", p.Caps.LocalServer, p.ID)
	}
}

// How each provider's agent can guide a connection (agent connect, #2133):
// codex stays words until its browser path passes (S3); every registry
// provider names a value, so the Desktop never guesses one.
func TestCaps_ConnectColumn(t *testing.T) {
	want := map[string]string{"claude": "browser", "codex": "words", "ollama": "none", "opencode": "none", "copilot": "none", "agy": "none"}
	for _, p := range All() {
		got, ok := CapsFor(p.ID)
		require.True(t, ok, p.ID)
		assert.NotEmpty(t, got.Connect, "%s: no connect value", p.ID)
		assert.Equal(t, want[p.ID], got.Connect, p.ID)
	}
}

// A profile is satisfied by what it needs: a batch call by any transport,
// an image by image input, a read-only review by folder reading, a tool
// preflight by the watchtower tools.
func TestCapabilities_SatisfiesProfile(t *testing.T) {
	cases := []struct {
		provider string
		profile  InvocationProfile
		want     bool
	}{
		{"claude", BatchText, true}, {"codex", BatchText, true}, {"ollama", BatchText, true},
		{"claude", Image, true}, {"codex", Image, true}, {"ollama", Image, false},
		{"claude", ReviewReadonly, true}, {"codex", ReviewReadonly, true}, {"ollama", ReviewReadonly, false},
		{"claude", ToolPreflight, true}, {"codex", ToolPreflight, true}, {"ollama", ToolPreflight, true},
		{"claude", InvocationProfile("unknown"), false},
	}
	for _, tc := range cases {
		c, _ := CapsFor(tc.provider)
		assert.Equal(t, tc.want, Satisfies(c, tc.profile), "%s %s", tc.provider, tc.profile)
	}
}

// The fallback pair is data: each side names the other as its reserve
// peer; ollama has none.
func TestCapabilities_PairsFromReservePeer(t *testing.T) {
	assert.True(t, PairsFor(nil, "claude", "codex"))
	assert.True(t, PairsFor(nil, "codex", "claude"))
	assert.False(t, PairsFor(nil, "ollama", "claude"))
	assert.False(t, PairsFor(nil, "claude", "ollama"))
	assert.False(t, PairsFor(nil, "claude", "claude"))
	assert.False(t, PairsFor(nil, "claude", ""))
}
