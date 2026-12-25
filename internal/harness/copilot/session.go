package copilot

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"watchtower/internal/db"
	"watchtower/internal/devpack"
	"watchtower/internal/harness"
	"watchtower/internal/sessionagent"
	"watchtower/internal/sessionfeed"
	"watchtower/internal/terminal"
)

// adapter is GitHub Copilot CLI as a workbench session agent: a live TUI
// the app starts with its own session id, hooks from the user-level file
// ~/.copilot/hooks/watchtower.json (hooks_file.go), each finding its row
// through WATCHTOWER_TERMINAL_SESSION_ID like Codex's launch hooks. The
// feed reader is feed_events.go, the pull watch feed_turn.go; there is no
// registry to probe (Probe).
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
// with "Bash" kept and a missing session id or folder taken from the
// camelCase sessionId and cwd. A camelCase payload names no event, so its event is
// read from its shape — each captured event carries a field no other one
// does: hookName "permissionRequest", source (sessionStart), prompt
// (userPromptSubmitted), toolResult (postToolUse), toolName alone
// (preToolUse), stopReason or stop_hook_active (agentStop), reason
// (sessionEnd). A shape none of those match keeps an empty event, which
// every hook ignores. So does a permissionRequest for our own MCP server's
// tools: Copilot sends one for each call, also one --allow-tool lets through
// with no dialog (live, 1.0.129). Another call allowed that way has the same
// payload as a real dialog and still reads as one. The transcript path comes
// with agentStop only. Copilot's shell tool "bash" reads as "Bash", the name
// the Watchman guard and the permission summary know; sessionStart's
// source "new" reads as "startup", a new run.
func (adapter) Normalize(raw []byte) (sessionagent.Event, error) {
	ev, err := harness.DecodeEvent(raw)
	if err != nil {
		return sessionagent.Event{}, err
	}
	var p copilotPayload
	if err := json.Unmarshal(bytes.TrimSpace(raw), &p); err != nil {
		return sessionagent.Event{}, err
	}
	if ev.Event != "" {
		// Copilot's Notification is Claude-named but keeps its camelCase
		// sessionId (capture 0.2): without it session-state records nothing.
		if ev.SessionID == "" {
			ev.SessionID = p.SessionID
		}
		if ev.Cwd == "" {
			ev.Cwd = p.Cwd
		}
		return ev, nil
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
		if strings.HasPrefix(p.ToolName, devpack.WorkbenchMCPServerName+"/") {
			return "" // allowed at launch (launchFlags): no dialog
		}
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
// result's own words are not captured (CAPTURE.md follow-ups: the post-Esc
// postToolUse is unverified), so both the SDK's "rejected" result type and
// the abort text count — the text only on a result that is not "success",
// so a tool whose output merely quotes the phrase still reads as done; a
// tool the Watchman guard denied ("denied") keeps the turn going and stays
// a PostToolUse.
func toolCancelled(raw json.RawMessage) bool {
	var r struct {
		ResultType string `json:"resultType"`
		Text       string `json:"textResultForLlm"`
	}
	if json.Unmarshal(raw, &r) != nil {
		return false
	}
	if r.ResultType == "rejected" {
		return true
	}
	return r.ResultType != "success" && strings.Contains(strings.ToLower(r.Text), "aborted by user")
}

func (adapter) Home(e harness.Env) string { return homeDir(e) }

func (adapter) Transcript(row sessionagent.Row) sessionagent.Transcript {
	return copilotTranscript{row}
}

// Conversations are the row's sessions' events.jsonl files, each found under
// its own Copilot home (homeDir): one row's conversations can be in several.
func (adapter) Conversations(_ context.Context, d *db.DB, rowID int64, _, storedPath string, e harness.Env) ([]sessionfeed.Conversation, error) {
	all, err := conversations(d, rowID, storedPath, e)
	return slices.DeleteFunc(all, func(c sessionfeed.Conversation) bool { return c.Path == "" }), err
}

// AllConversations is Conversations keeping a ledger id whose events file
// is not found (an empty Path).
func (adapter) AllConversations(_ context.Context, d *db.DB, rowID int64, _, storedPath string, e harness.Env) ([]sessionfeed.Conversation, error) {
	return conversations(d, rowID, storedPath, e)
}

// conversations are the row's ledger ids in order. The launch files are
// found beside d unless e names their folder.
func conversations(d *db.DB, rowID int64, storedPath string, e harness.Env) ([]sessionfeed.Conversation, error) {
	e.LaunchDir = cmp.Or(e.LaunchDir, harness.LaunchFilesDir(d.Path()))
	ledger, err := d.ListTerminalAgentSessions(rowID)
	if err != nil {
		return nil, err //nolint:wrapcheck // the db package names the read
	}
	homes := sync.OnceValue(func() []string { // one read of the folder for all ids
		homes, _ := recordedHomes(e.LaunchDir) // unreadable: no record
		return homes
	})
	var all []sessionfeed.Conversation
	for _, l := range ledger {
		e.Session = l.AgentSessionID
		path, _ := LocateEvents(homeDirIn(e, homes, holdsSession), e.Session, storedPath)
		all = append(all, sessionfeed.Conversation{AgentSessionID: e.Session, Path: path, Harness: ID})
	}
	return all, nil
}

// SessionModel: unknown. The events file names the model, but nothing reads
// it for the row yet.
func (adapter) SessionModel(context.Context, *db.DB, *db.TerminalSession, harness.Env) (string, error) {
	return "", nil
}

// Probe: Copilot keeps no session registry the probe reads, so the verdict
// is unknown, which ends the count.
func (adapter) Probe(sessionagent.Row, sessionagent.ProcInfo, time.Time) (outcome, raw string, err error) {
	return sessionagent.ProbeUnknown, "", nil
}

// Watch is the feed's pull reader (feed_turn.go): a turn the owner cancels
// fires no hook, its end is the events.jsonl `abort` line. InterruptSignal
// pull turns Caps.RolloutWatch on, so the session host's watch and the
// app's background probe poll it.
func (adapter) Watch() (sessionagent.Puller, bool) { return NewPuller(), true }

func (adapter) NewProgramStatus() sessionagent.ProgramStatus { return nil }

// Caps: the state events the hook file sends to session-state (plus the
// brief's SessionStart and the ask guard's Stop), found through the env
// var (LaunchHooks: the env-row handlers); the app picks the session id
// (--session-id). A turn ended with Esc fires no agentStop (capture 0.4):
// a cancelled tool's postToolUse reads as Interrupt (toolCancelled), and
// an Esc with no tool to cancel is heard only by the feed's abort line,
// which Watch's reader pulls: InterruptSignal is pull. Failure is not
// heard yet, so FailureSignal is none; Caps.RolloutWatch is on through
// InterruptSignal. Analytics: the session's events.jsonl is imported
// (ParseSessionLog, Task C5). PhoneInput: a phone line is typed into the
// idle composer (capture 0.4). MidturnInput stays off although a line sent
// during a shell command steered the turn and was taken once (capture 0.4):
// that is one run, and an Enter between sessionStart and the first
// userPromptSubmitted was not observed. So a line waits for the turn's end
// (sessionline), the first prompt's turn included. PermissionWait is off.
func (adapter) Caps() sessionagent.Caps {
	return sessionagent.Caps{
		StateEvents:     []string{"SessionStart", "UserPromptSubmit", "PermissionRequest", "Notification", "PostToolUse", "Interrupt", "Stop"},
		FailureSignal:   sessionagent.SignalNone,
		InterruptSignal: sessionagent.SignalPull,
		PhoneInput:      true,
		LaunchHooks:     true,
		AppSessionID:    true,
		Analytics:       true,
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

// StoresTranscriptPath: the row keeps the path of the session's events file,
// which the first agentStop reports (StopReportsTranscript).
func (adapter) StoresTranscriptPath() bool { return true }

func (adapter) Binary(e harness.Env) (string, string) { return setup{}.Binary(e) }

// LegacyHookCommands: Copilot only ever installed the generic command.
func (adapter) LegacyHookCommands() []harness.LegacyHook { return nil }

// copilotTranscript is one session's events.jsonl. Analytics finds its own
// files (SessionLogs), so there is no import file here.
type copilotTranscript struct{ row sessionagent.Row }

// OwnerText is the owner's prompts as the feed shows them: without the
// workbench brief and the notices the feed tells apart from typed text.
func (t copilotTranscript) OwnerText(capChars int) (string, error) {
	path, ok := LocateEvents(t.row.Home, t.row.SessionID, t.row.TranscriptPath)
	if !ok {
		return "", fmt.Errorf("%w %s", terminal.ErrNoTranscript, t.row.SessionID)
	}
	f, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("opening copilot events: %w", err)
	}
	defer f.Close()
	var stats ParseStats
	return terminal.ScanOwnerText(bufio.NewReader(f), capChars, func(line []byte) string {
		var l eventLine
		if json.Unmarshal(line, &l) != nil {
			return ""
		}
		if e, ok, _ := eventEntry(l, &stats); ok && e.Kind == sessionfeed.KindOwner {
			return e.Text
		}
		return ""
	})
}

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

// RunsForeignHooks marks that Copilot runs a trusted folder's Claude Code hooks
// (.claude/settings.json, capture 0.3) in its own session; LaunchCommand
// sets sessionagent.ForeignHookRowEnv to the row id, so those hooks do
// nothing there (spec P4) while the owner's own Claude Code runs as today.
func (Module) RunsForeignHooks() {}

var _ harness.ForeignHookRunner = Module{}

// StopReportsTranscript marks that sessionStart names no transcript and
// agentStop does (live, 1.0.129).
func (Module) StopReportsTranscript() {}

var _ harness.StopTranscriptReporter = Module{}
