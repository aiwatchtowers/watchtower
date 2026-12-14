package copilot

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"strings"
	"time"

	"watchtower/internal/db"
	"watchtower/internal/harness"
	"watchtower/internal/sessionagent"
	"watchtower/internal/sessionfeed"
	"watchtower/internal/terminal"
)

// adapter is GitHub Copilot CLI as a workbench session agent: a live TUI
// the app starts with its own session id, hooks from the user-level file
// ~/.copilot/hooks/watchtower.json (hooks_file.go), each finding its row
// through WATCHTOWER_TERMINAL_SESSION_ID like Codex's launch hooks. The
// feed, the probe and the transcript readers arrive with Task C3.
type adapter struct{}

func (adapter) Kind() sessionagent.Kind { return sessionagent.Kind(ID) }

// HookSpecs is empty: Copilot's hooks live in the user-level hook file,
// not in a folder's settings or the launch flags (spec P2).
func (adapter) HookSpecs() []sessionagent.HookSpec { return nil }

// copilotPayload is a camelCase Copilot hook input (capture 1.0.125, 0.2):
// the fields the generic event needs, under Copilot's names. A Claude-named
// payload (a folder .claude/settings.json hook, capture 0.3) has
// hook_event_name and decodes through harness.DecodeEvent instead.
type copilotPayload struct {
	HookName       string          `json:"hookName"`
	SessionID      string          `json:"sessionId"`
	Cwd            string          `json:"cwd"`
	Source         *string         `json:"source"`
	Prompt         *string         `json:"prompt"`
	ToolName       string          `json:"toolName"`
	ToolArgs       json.RawMessage `json:"toolArgs"`
	ToolInput      json.RawMessage `json:"toolInput"`
	ToolCallID     string          `json:"toolCallId"`
	ToolResult     json.RawMessage `json:"toolResult"`
	TranscriptPath string          `json:"transcriptPath"`
	StopReason     *string         `json:"stopReason"`
	StopHookActive *bool           `json:"stop_hook_active"`
	Reason         *string         `json:"reason"`
}

// Normalize decodes one Copilot hook input into the generic event. A
// Claude-named payload (hook_event_name present) decodes as Claude Code's,
// with "Bash" kept. A camelCase payload names no event, so its event is
// read from its shape — each captured event carries a field no other one
// does: hookName "permissionRequest", source (sessionStart), prompt
// (userPromptSubmitted), toolResult (postToolUse), toolName alone
// (preToolUse), stopReason or stop_hook_active (agentStop), reason
// (sessionEnd). A shape none of those match keeps an empty event, which
// every hook ignores. Copilot's shell tool "bash" reads as "Bash", the name
// the Watchman guard and the permission summary know; sessionStart's
// source "new" reads as "startup", a new run.
func (adapter) Normalize(raw []byte) (sessionagent.Event, error) {
	ev, err := harness.DecodeEvent(raw)
	if err != nil {
		return sessionagent.Event{}, err
	}
	if ev.Event != "" {
		return ev, nil
	}
	var p copilotPayload
	if err := json.Unmarshal(bytes.TrimSpace(raw), &p); err != nil {
		return sessionagent.Event{}, err
	}
	out := sessionagent.Event{
		Event:     copilotEvent(p),
		SessionID: p.SessionID,
		Cwd:       p.Cwd,
		ToolName:  p.ToolName,
		ToolUseID: p.ToolCallID,
		ToolInput: p.ToolArgs,
	}
	if out.ToolName == "bash" {
		out.ToolName = "Bash"
	}
	if len(p.ToolInput) > 0 {
		out.ToolInput = p.ToolInput
	}
	if p.Source != nil {
		out.Source = *p.Source
		if out.Source == "new" {
			out.Source = "startup"
		}
	}
	if out.Event == "Stop" {
		out.TranscriptPath = p.TranscriptPath
		out.StopHookActive = p.StopHookActive != nil && *p.StopHookActive
	}
	return out, nil
}

// copilotEvent is the generic event name of a camelCase payload, "" when
// its shape is none of the captured ones.
func copilotEvent(p copilotPayload) string {
	switch {
	case p.HookName == "permissionRequest":
		return "PermissionRequest"
	case p.Source != nil:
		return "SessionStart"
	case p.Prompt != nil:
		return "UserPromptSubmit"
	case p.ToolName != "" && len(p.ToolResult) > 0:
		if toolCancelled(p.ToolResult) {
			return "Interrupt"
		}
		return "PostToolUse"
	case p.ToolName != "":
		return "PreToolUse"
	case p.StopReason != nil || p.StopHookActive != nil:
		return "Stop"
	case p.Reason != nil:
		return "SessionEnd"
	}
	return ""
}

// toolCancelled says a postToolUse reports a tool the owner cancelled:
// Esc in the permission dialog aborts the tool ("Operation aborted by
// user", capture 0.4) and ends the turn with no agentStop. Such a result
// reads as Interrupt (the turn ended, the row waits), never as a
// PostToolUse — a working state written by the hook would land after the
// feed's abort line and leave the row working with no stop to come. The
// result's own words are not captured, so both the SDK's "rejected"
// result type and the abort text count; a tool the Watchman guard denied
// ("denied") keeps the turn going and stays a PostToolUse.
func toolCancelled(raw json.RawMessage) bool {
	var r struct {
		ResultType string `json:"resultType"`
		Text       string `json:"textResultForLlm"`
	}
	if json.Unmarshal(raw, &r) != nil {
		return false
	}
	return r.ResultType == "rejected" || strings.Contains(strings.ToLower(r.Text), "aborted by user")
}

func (adapter) Home(e harness.Env) string { return homeDir(e) }

func (adapter) Transcript(sessionagent.Row) sessionagent.Transcript {
	return copilotTranscript{}
}

// Conversations: none until the feed reader (Task C3).
func (adapter) Conversations(context.Context, *db.DB, int64, string, string, harness.Env) ([]sessionfeed.Conversation, error) {
	return nil, nil
}

// AllConversations: none until the feed reader (Task C3).
func (adapter) AllConversations(context.Context, *db.DB, int64, string, string, harness.Env) ([]sessionfeed.Conversation, error) {
	return nil, nil
}

// SessionModel: unknown until the feed reader (Task C3).
func (adapter) SessionModel(context.Context, *db.DB, *db.TerminalSession, harness.Env) (string, error) {
	return "", nil
}

// Probe: Copilot keeps no session registry the probe reads, so the verdict
// is unknown, which ends the count.
func (adapter) Probe(sessionagent.Row, sessionagent.ProcInfo, time.Time) (outcome, raw string, err error) {
	return sessionagent.ProbeUnknown, "", nil
}

// Watch is the feed's pull reader (feed_turn.go): a turn the owner cancels
// fires no hook, its end is the events.jsonl `abort` line. Caps.RolloutWatch
// stays off (no not-watched mark lands on a Copilot row yet).
func (adapter) Watch() (sessionagent.Puller, bool) { return NewPuller(), true }

func (adapter) NewProgramStatus() sessionagent.ProgramStatus { return nil }

// Caps: the state events the hook file sends to session-state (plus the
// brief's SessionStart and the ask guard's Stop), found through the env
// var (LaunchHooks: the env-row handlers); the app picks the session id
// (--session-id). A turn ended with Esc fires no agentStop (capture 0.4):
// a cancelled tool's postToolUse reads as Interrupt (toolCancelled), and
// an Esc with no tool to cancel is heard only by the feed's abort line,
// which Watch's reader pulls: InterruptSignal is pull. Failure is not
// heard yet, so FailureSignal is none and Caps.RolloutWatch stays off.
func (adapter) Caps() sessionagent.Caps {
	return sessionagent.Caps{
		StateEvents:     []string{"SessionStart", "UserPromptSubmit", "PermissionRequest", "PostToolUse", "Interrupt", "Stop"},
		FailureSignal:   sessionagent.SignalNone,
		InterruptSignal: sessionagent.SignalPull,
		LaunchHooks:     true,
		AppSessionID:    true,
	}
}

func (adapter) WireAgent() string { return "copilot" }

// ComposerNewline: not captured (0.4), so none beyond the shared keys.
func (adapter) ComposerNewline() []byte { return nil }

// ComposerExactBackspace: 0x7f removes exactly one character (capture 0.4).
func (adapter) ComposerExactBackspace() bool { return true }

func (adapter) NotFoundReason() string { return "copilot_not_found" }

// NotFoundMessage: the start found no copilot binary.
func (adapter) NotFoundMessage() string {
	return "GitHub Copilot CLI was not found. Install it, or set its path in Watchtower's config, then try again."
}

// StoresTranscriptPath: the row keeps the path of the session's events file
// (spec: the app picks the id, so the path is known up front).
func (adapter) StoresTranscriptPath() bool { return true }

func (adapter) Binary(e harness.Env) (string, string) { return setup{}.Binary(e) }

// LegacyHookCommands: Copilot only ever installed the generic command.
func (adapter) LegacyHookCommands() []harness.LegacyHook { return nil }

// copilotTranscript reads nothing until the feed reader (Task C3).
type copilotTranscript struct{}

func (copilotTranscript) OwnerText(int) (string, error) { return "", terminal.ErrNoTranscript }

func (copilotTranscript) ImportFile() (string, bool) { return "", false }

func (copilotTranscript) Open(path string) (io.ReadCloser, bool, error) {
	f, err := os.Open(path)
	return f, false, err
}

func (copilotTranscript) ChildImportFile(string, []string) (string, bool, error) {
	return "", false, nil
}

// SessionAgent facet: the session adapter's answers.

func (Module) SessionAdapter() sessionagent.Adapter { return adapter{} }

func (Module) Normalize(raw []byte) (harness.Event, error) { return adapter{}.Normalize(raw) }
func (Module) ComposerNewline() []byte                     { return adapter{}.ComposerNewline() }
func (Module) ComposerExactBackspace() bool                { return adapter{}.ComposerExactBackspace() }
func (Module) NotFoundReason() string                      { return adapter{}.NotFoundReason() }
func (Module) NotFoundMessage() string                     { return adapter{}.NotFoundMessage() }
func (Module) StoresTranscriptPath() bool                  { return adapter{}.StoresTranscriptPath() }
func (Module) LegacyHookCommands() []harness.LegacyHook    { return adapter{}.LegacyHookCommands() }

var _ harness.SessionAgent = Module{}

// ToolDenial is preToolUse's deny output (capture 0.2,
// hooks/preToolUse.stdout.json): flat, no hookSpecificOutput.
func (Module) ToolDenial(reason string) []byte {
	out, err := json.Marshal(struct {
		PermissionDecision       string `json:"permissionDecision"`
		PermissionDecisionReason string `json:"permissionDecisionReason"`
	}{"deny", reason})
	if err != nil {
		panic(err) // two strings always marshal
	}
	return append(out, '\n')
}

var _ harness.ToolDenier = Module{}

// HookProcessEnv names COPILOT_CLI: Copilot sets COPILOT_CLI in every process it starts,
// the hooks it runs from a trusted folder's .claude/settings.json included
// (capture 0.3), so those Claude Code hooks do nothing (spec P4).
// Presentation's EnvScrub names it for the terminal launch to drop (the
// Kit reads it in Task C8), so one leaked into the app's environment does
// not silence a Claude Code session started in a Watchtower terminal.
func (Module) HookProcessEnv() string { return "COPILOT_CLI" }

var _ harness.ForeignHookRunner = Module{}
