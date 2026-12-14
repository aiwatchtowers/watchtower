package ai

import (
	"encoding/json"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"watchtower/internal/llmusage"
)

// Usage holds token metrics from an AI call.
type Usage struct {
	llmusage.Tokens
}

// InputTokens is the fresh (uncached) input.
func (u Usage) InputTokens() int { return int(u.Input) }

// OutputTokens is the output tokens.
func (u Usage) OutputTokens() int { return int(u.Output) }

// TotalAPITokens is every input token, cache reads and writes included.
func (u Usage) TotalAPITokens() int { return int(u.AllInput()) }

// CostUSD is the provider's reported cost (claude's total_cost_usd); 0 = not
// reported.
func (u Usage) CostUSD() float64 { return u.ReportedCost() }

// ExternalMCPServer is a plain DTO describing an owner-added external MCP
// server to merge into the chat config and tool allowlist. It mirrors the
// shape of db.ExternalConnection without importing internal/db, keeping
// internal/ai free of a DB dependency.
type ExternalMCPServer struct {
	ID      int64  // the external_connections row (codex names its header variables after it)
	Name    string // becomes the mcpServers key and the mcp__<Name>__ tool prefix
	Kind    string // "stdio" | "http"
	Command string
	Args    []string
	URL     string
	Env     map[string]string
	Headers map[string]string
	// AllowTools are the tool names the chat may call without a prompt
	// (QC-02: only tools known to be read-only, or the owner's explicit
	// list); DenyTools are the server's other listed tools, hidden from the
	// model outright. A tool in neither (added after the last tools/list)
	// is visible but never approved — headless chats cannot prompt.
	AllowTools []string
	DenyTools  []string
}

// chatBuiltinsOn turns on the chat built-ins (#2595): every Claude chat run
// — the warm `ai session`, the one-shot `ai query --tools chat` — sees
// ChatBuiltinTools behind its permission gate, which asks the owner before
// a command, an edit, a fetch or a read outside the chat's folder. On since
// Task 8 of the plan, in the same commit that runs every chat child in its
// own folder inside the file sandbox: no built-in ever runs outside the
// sandbox (a machine without one gets no built-ins, cmd's chat wiring). It
// stays the kill switch: false gives every chat the earlier set again
// (ToolSearch; WebSearch on the warm session; Artifact and Write in
// claude.ai mode; the reads on a read-folder run) and the gate serves
// claude.ai mode only.
const chatBuiltinsOn = true

// chatBuiltinsForTest overrides chatBuiltinsOn for a test
// (SetChatBuiltinsForTest): 0 none, 1 on, 2 off.
var chatBuiltinsForTest atomic.Int32

// ChatBuiltinsOn reports whether chat runs get the chat built-ins.
func ChatBuiltinsOn() bool {
	switch chatBuiltinsForTest.Load() {
	case 1:
		return true
	case 2:
		return false
	}
	return chatBuiltinsOn
}

// SetChatBuiltinsForTest sets ChatBuiltinsOn for t (restored at its
// cleanup): the kill switch's other position stays pinned by tests. Outside
// a test binary it panics (testing.Testing).
func SetChatBuiltinsForTest(t testing.TB, on bool) {
	if !testing.Testing() {
		panic("ai.SetChatBuiltinsForTest called outside a test binary")
	}
	v := int32(2)
	if on {
		v = 1
	}
	prev := chatBuiltinsForTest.Swap(v)
	t.Cleanup(func() { chatBuiltinsForTest.Store(prev) })
}

// ChatBuiltinsShipped is chatBuiltinsOn, the kill switch's shipped
// position, for tests that pin it.
const ChatBuiltinsShipped = chatBuiltinsOn

// ClearChatBuiltinsForTest drops any ChatBuiltinsOn override for t
// (restored at its cleanup), so t sees the shipped value. Outside a test
// binary it panics (testing.Testing).
func ClearChatBuiltinsForTest(t testing.TB) {
	if !testing.Testing() {
		panic("ai.ClearChatBuiltinsForTest called outside a test binary")
	}
	prev := chatBuiltinsForTest.Swap(0)
	t.Cleanup(func() { chatBuiltinsForTest.Store(prev) })
}

// SandboxlessBuiltins are a Claude chat run's built-in flags on a machine
// without the file sandbox: ToolSearch alone and every other built-in
// hidden — no command, no file access, no web — with nothing pre-allowed.
var SandboxlessBuiltins = BuiltinLists{Tools: ToolSearchTool, Disallowed: DisallowedTools}

// SandboxlessNotice is the first text of a chat turn on such a machine.
const SandboxlessNotice = "Commands and file access are off: the file sandbox is unavailable."

// ChatBuiltinTools is the --tools value of every Claude chat run with the
// chat built-ins on (ChatBuiltinsOn), one-shot and warm alike. --tools is an
// allowlist over the CLI's built-in set (MCP tools are not affected), so a
// built-in a later CLI release adds stays hidden by default. Still hidden,
// on purpose: AskUserQuestion, plan mode, cron, RemoteTrigger,
// ScheduleWakeup, Monitor, Workflow, the worktree and team tools and
// PushNotification belong to an interactive terminal session that outlives
// a turn; PowerShell is not a Mac shell; the Artifact family is claude.ai
// mode's alone. Every name here but ChatPreAllowed reaches the chat's
// permission gate (connectorpolicy's built-in branch). Adding a name exposes
// it to every chat: it must be approved in
// TestChatBuiltins_OnlyApprovedNamesExposed first.
const ChatBuiltinTools = "ToolSearch,Bash,BashOutput,KillShell,Read,Grep,Glob,LS,Edit,Write,NotebookEdit," +
	"WebFetch,WebSearch,TodoWrite,Agent,Skill"

// SessionBuiltinTools is the warm `ai session` --tools value with the chat
// built-ins on: the one chat set (ChatBuiltinTools).
const SessionBuiltinTools = ChatBuiltinTools

// ClaudeAISessionBuiltinTools is the warm `ai session` --tools value in
// claude.ai mode with the chat built-ins on: the chat set plus Artifact,
// which publishes to the owner's claude.ai account.
const ClaudeAISessionBuiltinTools = ChatBuiltinTools + ",Artifact"

// ChatPreAllowed are the chat built-ins in --allowedTools (P5): they name no
// path and run nothing on the Mac by themselves. No gated built-in is ever
// pre-allowed (TestAllowedTools_NeverPreAllowsGatedTools): a sub-agent's
// call of Bash or Edit then reaches the gate like the parent's. Skill is
// gated (P5 amended, ask #2119): an active skill's own allowed-tools skip
// the gate, so the Skill call itself gets the card.
const ChatPreAllowed = "ToolSearch,WebSearch,TodoWrite,Agent"

// ChatDisallowedTools is the deny list of a chat run with the chat built-ins
// on: every known built-in outside ChatBuiltinTools (defence in depth behind
// --tools, kept in step with the snapshot by
// TestChatBuiltins_DenyListCoversSnapshot).
var ChatDisallowedTools = withoutTools(DisallowedTools, append(strings.Split(ChatBuiltinTools, ","), chatToolAliases...))

// chatToolAliases are other names of tools in ChatBuiltinTools the deny
// list must not carry: Task is Agent's former name, and the CLI matches a
// --disallowedTools entry against both — denying Task hides Agent (seen
// live with claude 2.1.336: the chat had no Agent tool).
var chatToolAliases = []string{"Task"}

// claudeAIChatDisallowedTools is ChatDisallowedTools minus Artifact: the
// warm session's deny list in claude.ai mode with the chat built-ins on.
var claudeAIChatDisallowedTools = withoutTools(ChatDisallowedTools, []string{"Artifact"})

// BuiltinLists are one chat run's built-in flags: Tools is --tools,
// PreAllowed what --allowedTools adds after the MCP tokens, Disallowed the
// --disallowedTools base (before the Quick Connections' denied tools).
type BuiltinLists struct {
	Tools, PreAllowed, Disallowed string
}

// SessionBuiltins is the warm `ai session`'s built-in flags (claudeAI: in
// claude.ai mode, whose PreAllowed the session keeps from the plain one):
// the chat set with the chat built-ins on, the earlier set otherwise.
func SessionBuiltins(claudeAI bool) BuiltinLists {
	switch {
	case ChatBuiltinsOn() && claudeAI:
		return BuiltinLists{ClaudeAISessionBuiltinTools, ChatPreAllowed, claudeAIChatDisallowedTools}
	case ChatBuiltinsOn():
		return BuiltinLists{SessionBuiltinTools, ChatPreAllowed, ChatDisallowedTools}
	case claudeAI:
		return BuiltinLists{legacyClaudeAISessionBuiltinTools, WebSearchTool, ClaudeAISessionDisallowedTools}
	}
	return BuiltinLists{legacySessionBuiltinTools, WebSearchTool, SessionDisallowedTools}
}

// LegacyChatBuiltinTools is the one-shot client's --tools value with the
// chat built-ins off, and on any run that is not a gated chat run (a
// pipeline, an automation agent(), a chat without its gate): ToolSearch
// alone, which loads the deferred watchtower tool schemas.
const LegacyChatBuiltinTools = ToolSearchTool

// legacySessionBuiltinTools is the warm session's --tools value with the
// chat built-ins off: ToolSearch plus WebSearch (see SessionDisallowedTools).
const legacySessionBuiltinTools = LegacyChatBuiltinTools + "," + WebSearchTool

// legacyClaudeAISessionBuiltinTools is the warm session's --tools value in
// claude.ai mode with the chat built-ins off: plus Artifact, which publishes
// to the owner's claude.ai account, and Write, which writes the page's
// source file. The session's permission gate confines both to the
// conversation's publish dir. Read and Edit stay hidden: Claude Code may run
// a read-only built-in without asking, so the gate could not confine a Read.
var legacyClaudeAISessionBuiltinTools = legacySessionBuiltinTools + "," + strings.Join(claudeAITools, ",")

// claudeAITools are the built-ins claude.ai mode adds to the session and
// unhides with the chat built-ins off.
var claudeAITools = []string{"Artifact", "Write"}

// fileReadTools are the built-ins a read-folder run allows and unhides.
var fileReadTools = []string{"Read", "Grep", "Glob", "LS"}

// ReadFolderBuiltinTools is the --tools value of a read-folder run (a
// workbench code question, the Claude client's SetReadFolder) without the chat gate:
// ToolSearch plus the four file reads. A gated read-folder run sees the chat
// set, its reads inside the folder allowed by the gate.
var ReadFolderBuiltinTools = LegacyChatBuiltinTools + "," + strings.Join(fileReadTools, ",")

// ReadOnlyFolderDisallowedTools is DisallowedTools minus Read, Grep, Glob
// and LS: the hidden set of a read-folder run (the Claude client's SetReadFolder).
var ReadOnlyFolderDisallowedTools = withoutTools(DisallowedTools, fileReadTools)

// withoutTools drops the named tools from a comma-separated tool list.
func withoutTools(list string, drop []string) string {
	kept := slices.DeleteFunc(strings.Split(list, ","), func(tool string) bool {
		return slices.Contains(drop, tool)
	})
	return strings.Join(kept, ",")
}

// ToolSearchTool is Claude Code's built-in deferred-tool loader.
const ToolSearchTool = "ToolSearch"

// DisallowedTools hides every built-in Claude Code tool from the chat model
// (see the Claude client's buildArgs, internal/harness/claude, for why each
// group is hidden) on a run without the chat
// built-ins. Shared by the one-shot client and the warm `ai session`
// backend. It is defence in depth behind the --tools allowlist: the lines after the first
// three are the newer CLI built-ins (scheduling/remote triggers, workflows,
// agent/task plumbing, MCP resource readers that would bypass the Quick
// Connections allowlist, host-UI tools) — an unknown name is ignored by older
// CLIs. TestChatBuiltins_DenyListCoversSnapshot keeps it in step with the
// pinned CLI built-in snapshot. ToolSearch stays allowed: it loads the
// deferred watchtower tool schemas.
const DisallowedTools = sessionDisallowedTools + "," + WebSearchTool

// SessionDisallowedTools is DisallowedTools minus WebSearch: the main chat's
// warm `ai session` (Claude backend) may search the public web. WebFetch stays
// hidden there too — fetching an arbitrary URL is the exfiltration channel a
// prompt-injection payload in synced content would use, while a search query
// only reaches the provider's own search backend.
const SessionDisallowedTools = sessionDisallowedTools

// ClaudeAISessionDisallowedTools is SessionDisallowedTools minus Artifact and
// Write: the hidden set of the warm session in claude.ai mode with the chat
// built-ins off. Every other such run — the one-shot client and the session
// outside claude.ai mode — keeps both hidden, and ArtifactCheck,
// ArtifactComments and ArtifactData stay hidden here too.
var ClaudeAISessionDisallowedTools = withoutTools(SessionDisallowedTools, claudeAITools)

// WebSearchTool is Claude Code's built-in web search tool.
const WebSearchTool = "WebSearch"

const sessionDisallowedTools = "Edit,Write,NotebookEdit,TodoWrite,Task,TodoRead," +
	"Bash,BashOutput,KillShell,WebFetch,Read,Grep,Glob,LS," +
	"ExitPlanMode,SlashCommand,Skill," +
	"CronCreate,CronDelete,CronList,RemoteTrigger,ScheduleWakeup,PushNotification,Workflow,Monitor," +
	"EnterWorktree,ExitWorktree,ListAgents,SendMessage,TaskCreate,TaskGet,TaskList,TaskStop,TaskUpdate," +
	"ListMcpResourcesTool,ReadMcpResourceTool,ReadMcpResourceDirTool," +
	"Agent,AskUserQuestion,EnterPlanMode,PowerShell,SendUserMessage,SubagentHandback,StructuredOutput," +
	"Artifact,ArtifactCheck,ArtifactComments,ArtifactData,ConnectGitHub," +
	"DesignSync,ReportFindings,ShareOnboardingGuide,WaitForMcpServers"

// AllowedTools builds the --allowedTools value: the built-in watchtower
// server plus one mcp__<Name>__<tool> token per allowed external tool, in
// slice order. An external server is never granted whole (QC-02): a whole
// `mcp__<Name>` token would let the chat call its write tools unapproved.
func AllowedTools(ext []ExternalMCPServer) string {
	return AllowedToolsFrom([]string{"mcp__watchtower"}, ext)
}

// AllowedToolsFrom joins the base tokens and every allowed external tool token.
func AllowedToolsFrom(base []string, ext []ExternalMCPServer) string {
	tokens := slices.Clone(base)
	for _, s := range ext {
		for _, t := range s.AllowTools {
			tokens = append(tokens, ExternalToolToken(s.Name, t))
		}
	}
	return strings.Join(tokens, ",")
}

// ExternalDisallowedTools lists every external tool the chat must not call
// (each server's DenyTools) as mcp__<Name>__<tool> tokens, for appending to
// --disallowedTools so the model never sees them; "" when there are none.
func ExternalDisallowedTools(ext []ExternalMCPServer) string {
	var tokens []string
	for _, s := range ext {
		for _, t := range s.DenyTools {
			tokens = append(tokens, ExternalToolToken(s.Name, t))
		}
	}
	return strings.Join(tokens, ",")
}

// WithExternalDisallowed appends ExternalDisallowedTools(ext) to a base
// --disallowedTools value.
func WithExternalDisallowed(base string, ext []ExternalMCPServer) string {
	if extra := ExternalDisallowedTools(ext); extra != "" {
		return base + "," + extra
	}
	return base
}

// ExternalToolToken is the name Claude Code gives an MCP tool,
// mcp__<server>__<tool>, with every character outside [A-Za-z0-9_-] replaced
// by '_' the way the CLI normalizes it — which also keeps a hostile tool name
// from injecting a comma-separated token into the flag.
func ExternalToolToken(server, tool string) string {
	return "mcp__" + server + "__" + nonToolNameChars.ReplaceAllString(tool, "_")
}

var nonToolNameChars = regexp.MustCompile(`[^A-Za-z0-9_-]`)

// ChatMCPConfig renders the chat's mcp-config JSON: the watchtower server
// (this binary as `mcp --db-path <db>` plus mcpArgs) and every external
// server. Shared by the one-shot client and the warm `ai session` backend.
func ChatMCPConfig(dbPath string, mcpArgs []string, ext []ExternalMCPServer) string {
	return ChatMCPConfigEnv(dbPath, mcpArgs, nil, ext)
}

// ChatMCPConfigEnv is ChatMCPConfig with env set on the watchtower server
// (omitted when empty).
func ChatMCPConfigEnv(dbPath string, mcpArgs []string, env map[string]string, ext []ExternalMCPServer) string {
	args := append([]string{"mcp", "--db-path", dbPath}, mcpArgs...)
	watchtower := map[string]any{
		"command": WatchtowerBinary(),
		"args":    args,
	}
	if len(env) > 0 {
		watchtower["env"] = env
	}
	servers := map[string]any{"watchtower": watchtower}
	for _, s := range ext {
		servers[s.Name] = externalServerConfig(s)
	}
	data, err := json.Marshal(map[string]any{"mcpServers": servers})
	if err != nil {
		return "{}"
	}
	return string(data)
}

// externalServerConfig renders one owner-added external MCP server into its
// mcp-config entry shape. Empty env/headers maps are omitted from the JSON.
func externalServerConfig(s ExternalMCPServer) map[string]any {
	if s.Kind == "http" {
		entry := map[string]any{
			"type": "http",
			"url":  s.URL,
		}
		if len(s.Headers) > 0 {
			entry["headers"] = s.Headers
		}
		return entry
	}
	entry := map[string]any{
		"command": s.Command,
		"args":    s.Args,
	}
	if len(s.Env) > 0 {
		entry["env"] = s.Env
	}
	return entry
}

// WatchtowerBinary is the path used to relaunch this binary as an MCP server.
// In the desktop flow the running process IS the watchtower CLI (`ai query`),
// so os.Executable() is the correct self-path; fall back to a bare "watchtower"
// on the caller's PATH if it cannot be determined.
func WatchtowerBinary() string {
	if exe, err := os.Executable(); err == nil && exe != "" {
		return exe
	}
	return "watchtower"
}

// claudeInternalTools are Claude Code's own plumbing tools (ToolSearch loads
// deferred MCP tool schemas). They are not steps the owner asked for, so they
// never surface as tool steps. They stay allowed: hiding ToolSearch would
// leave the deferred watchtower tools unloadable.
var claudeInternalTools = map[string]bool{"ToolSearch": true}

// IsClaudeInternalTool reports whether a raw Claude tool name is one of
// Claude Code's plumbing tools, never shown as a step.
func IsClaudeInternalTool(name string) bool { return claudeInternalTools[name] }

// ToolResultText flattens a tool_result's content: a string, or the text
// parts of a content array; "" for any other shape.
func ToolResultText(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return s
	}
	var parts []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if err := json.Unmarshal(raw, &parts); err != nil {
		return ""
	}
	var b strings.Builder
	for _, p := range parts {
		if p.Type == "text" {
			b.WriteString(p.Text)
		}
	}
	return b.String()
}

// GroupKillGrace is how long a CLI child (ConfigureChild, e.g. an
// automation's agent() child) has between SIGINT and the group's SIGKILL. It
// stays under the automation sandbox's 2 s AbandonGrace, so a cancelled or
// stopped run's call returns — the whole group dead — before the run would
// be abandoned and before the daemon, which waits for its runs, can exit and
// leave a SIGINT-ignoring child behind.
const GroupKillGrace = time.Second

// groupKillGrace is the grace ConfigureChild applies: GroupKillGrace, which
// a test replaces to tell the reap's kill from the timer's without waiting
// out a real second.
var groupKillGrace = GroupKillGrace

// SetGroupKillGraceForTest replaces ConfigureChild's grace for t (restored
// at its cleanup), so a test tells the reap's kill from the timer's without
// waiting out a real second. Outside a test binary it panics
// (testing.Testing).
func SetGroupKillGraceForTest(t testing.TB, d time.Duration) {
	if !testing.Testing() {
		panic("ai.SetGroupKillGraceForTest called outside a test binary")
	}
	prev := groupKillGrace
	groupKillGrace = d
	t.Cleanup(func() { groupKillGrace = prev })
}

// ConfigureChild applies the one cancel policy of every CLI child (spec
// 2026-11-05 §3.4: group-only, so no caller can forget it): a process group
// of its own that is interrupted and then killed as a whole (the leader's
// grandchildren included) after GroupKillGrace. Shared with the codex
// client. The caller runs the returned reap once cmd.Wait has returned (or
// the child never started): a cancelled group's pending SIGKILL is then
// sent at once and its timer stopped, so the group is dead when the call
// returns — even when WaitDelay ended the wait first — and no timer
// outlives the call to signal a reused process group id later.
func ConfigureChild(cmd *exec.Cmd) (reap func()) {
	grace := groupKillGrace
	cmd.WaitDelay = grace
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	var mu sync.Mutex
	var kill *time.Timer
	var pgid int
	cmd.Cancel = func() error {
		mu.Lock()
		defer mu.Unlock()
		leader := cmd.Process.Pid // Setpgid: the leader's pid is the group id
		pgid = leader
		kill = time.AfterFunc(grace, func() { _ = syscall.Kill(-leader, syscall.SIGKILL) })
		return syscall.Kill(-pgid, syscall.SIGINT)
	}
	return func() {
		mu.Lock()
		defer mu.Unlock()
		if kill != nil && kill.Stop() {
			_ = syscall.Kill(-pgid, syscall.SIGKILL)
		}
	}
}
