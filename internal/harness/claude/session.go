package claude

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"watchtower/internal/agentfiles"
	"watchtower/internal/agentkind"
	"watchtower/internal/db"
	"watchtower/internal/harness"
	"watchtower/internal/sessionagent"
	"watchtower/internal/sessionfeed"
	"watchtower/internal/terminal"
)

// adapter is Claude Code: hooks installed into the folder's
// .claude/settings.local.json, transcripts under ~/.claude/projects, the
// session registry under ~/.claude/sessions.
type adapter struct{}

func (adapter) Kind() sessionagent.Kind { return agentkind.Claude }

// claudeStateHook is a session-state hook row: async, so a prompt or a tool
// call never waits for it.
func claudeStateHook(event string) sessionagent.HookSpec {
	return sessionagent.HookSpec{Event: event, Subcommand: "workbench session-state --workbench", TimeoutSec: 5, Async: true}
}

// claudeHookSpecs is every hook event the workbench install owns an entry
// in (devpack's ownedHookSpecs reads its rows by event and subcommand).
var claudeHookSpecs = []sessionagent.HookSpec{
	// The brief. The timeout bounds it so a stuck DB can never stall a
	// Claude Code session start (`workbench brief` itself always exits 0).
	{Event: "SessionStart", Subcommand: "workbench brief --workbench",
		LegacySubcommand: "project brief --project", TimeoutSec: 10},
	// The board drift check at the end of every agent turn (PROJ-07).
	// `workbench check --stop-hook` bounds its own git work well under this
	// timeout and always exits 0.
	{Event: "Stop", Subcommand: "workbench check --workbench",
		LegacySubcommand: "project check --project", Flags: " --stop-hook", TimeoutSec: 15},
	// The Stop command hook that sends a request the agent left as plain
	// text back to ask_owner unless the owner is there to answer it (spec
	// 2026-10-10-owner-asks-v2 Part 4, PROJ-13). It replaces the v1–v3 marker
	// prompt hook (Part 4.8). `workbench ask-guard --stop` bounds its model
	// call at 20 s, well under this timeout, and always exits 0.
	{Event: "Stop", Subcommand: "workbench ask-guard --workbench",
		Flags: " --stop", TimeoutSec: 30, ReplacesMarkerPrompt: true},
	// The PreToolUse hook denying AskUserQuestion, so a question to the
	// owner goes through ask_owner (§6.3). `workbench ask-guard` bounds its
	// own DB wait well under this timeout and always exits 0.
	{Event: "PreToolUse", Subcommand: "workbench ask-guard --workbench",
		Flags: " --pre-tool-use", TimeoutSec: 5, Matcher: "AskUserQuestion"},
	// The Watchman guard (spec 2026-11-16-watchman-design §5 item 3,
	// WATCHMAN-05): every tool call of a session handed to Watchman is
	// checked against the hard limits. Its own group with matcher "*", beside
	// the ask tool block and the state hook. `workbench watchman-guard`
	// bounds its own DB wait well under this timeout and always exits 0.
	{Event: "PreToolUse", Subcommand: "workbench watchman-guard --workbench", TimeoutSec: 5, Matcher: "*"},
	// The synchronous PermissionRequest hook that holds a permission dialog
	// open for an answer from the phone (#517). 86400 s holds past the 600 s
	// default (probe on Claude Code 2.1.302).
	{Event: "PermissionRequest", Subcommand: "workbench permission-wait --workbench",
		TimeoutSec: 86400, Matcher: "*"},
	// The session state the Desktop shows for an embedded terminal
	// (`workbench session-state` reads the event from its input, so one
	// command line serves every state hook).
	claudeStateHook("UserPromptSubmit"),
	claudeStateHook("Notification"),
	claudeStateHook("PostToolUse"),
	claudeStateHook("StopFailure"),
	claudeStateHook("SubagentStop"),
	claudeStateHook("SubagentStart"),
	// The tool start (PreToolUse, every tool: matcher "*", in its own group
	// beside, never inside, the ask tool block's AskUserQuestion group) and
	// the failed tool (PostToolUseFailure) keep a working agent Working
	// (board #988, ask #525).
	withMatcher(claudeStateHook("PreToolUse"), "*"),
	claudeStateHook("PostToolUseFailure"),
	// The outside-bench detection (spec 2026-11-18 §6.7): a synchronous
	// PostToolUse entry of its own, beside the silent state hook, that counts
	// the tool's path arguments outside the bench and adds a context line on
	// the third touch of one repository. `workbench outside-touch` bounds its
	// one write well under this timeout and always exits 0.
	{Event: "PostToolUse", Subcommand: "workbench outside-touch --workbench", TimeoutSec: 5,
		Matcher: sessionagent.OutsideTouchMatcher},
}

func withMatcher(spec sessionagent.HookSpec, matcher string) sessionagent.HookSpec {
	spec.Matcher = matcher
	return spec
}

func (adapter) HookSpecs() []sessionagent.HookSpec { return HookSpecs() }

// HookSpecs is the Claude workbench install's hook rows (a copy). devpack
// reads it at package init, so it calls this directly: the import puts this
// package's init (and the module's registration) before devpack's.
func HookSpecs() []sessionagent.HookSpec {
	return append([]sessionagent.HookSpec(nil), claudeHookSpecs...)
}

// dialogTools are the tools whose dialog Claude Code draws itself, with no
// PermissionRequest hook (#3700): app access and "Take over the screen?" of
// its computer-use MCP server.
var dialogTools = map[string]bool{
	"mcp__computer-use__request_access":       true,
	"mcp__computer-use__request_full_control": true,
}

func (adapter) Normalize(raw []byte) (sessionagent.Event, error) {
	ev, err := harness.DecodeEvent(raw)
	ev.DrawsDialog = dialogTools[ev.ToolName]
	return ev, err
}

// Home is ~/.claude (never $CLAUDE_CONFIG_DIR), or e's Claude override.
func (adapter) Home(e harness.Env) string { return home(e) }

func (adapter) Transcript(row sessionagent.Row) sessionagent.Transcript {
	return claudeTranscript{row: row}
}

func (adapter) Conversations(ctx context.Context, d *db.DB, rowID int64, folder, storedPath string, e harness.Env) ([]sessionfeed.Conversation, error) {
	return sessionfeed.SessionConversations(ctx, d, rowID, ID, folder, storedPath, home(e))
}

func (adapter) AllConversations(ctx context.Context, d *db.DB, rowID int64, folder, storedPath string, e harness.Env) ([]sessionfeed.Conversation, error) {
	return sessionfeed.SessionConversationsAll(ctx, d, rowID, ID, folder, storedPath, home(e))
}

// Probe is Claude Code's session registry verdict on the conversation, with
// the entry's raw status ("" when there is no live entry). row.Home is
// ~/.claude only, never $CLAUDE_CONFIG_DIR: the transcript readers' dual
// path rule.
func (adapter) Probe(row sessionagent.Row, procs sessionagent.ProcInfo, _ time.Time) (outcome, raw string, err error) {
	if row.Home == "" {
		return "", "", errors.New("claude config dir unknown: no home dir")
	}
	entry, found, err := FindSessionWith(row.Home, row.SessionID, procs)
	if err != nil {
		return "", "", fmt.Errorf("reading the claude session registry: %w", err)
	}
	if !found {
		return sessionagent.ProbeGone, "", nil
	}
	// A process table that cannot answer (a ps timeout or failed fork) is
	// ok: false, never gone: ending a live count cannot be undone.
	alive, err := AliveWith(entry, procs)
	if err != nil {
		return "", "", fmt.Errorf("checking claude process %d: %w", entry.PID, err)
	}
	if !alive {
		return sessionagent.ProbeGone, "", nil
	}
	switch entry.Status {
	case sessionagent.ProbeBusy, sessionagent.ProbeWaiting, sessionagent.ProbeIdle, sessionagent.ProbeShell:
		return entry.Status, entry.Status, nil
	}
	return sessionagent.ProbeUnknown, entry.Status, nil
}

func (adapter) NewProgramStatus() sessionagent.ProgramStatus { return nil }

// Watch: Claude Code reports a failed turn through StopFailure and an
// interrupt through Stop, so nothing is pulled.
func (adapter) Watch() (sessionagent.Puller, bool) { return nil, false }

func (adapter) Caps() sessionagent.Caps {
	return sessionagent.Caps{
		StateEvents: []string{"SessionStart", "UserPromptSubmit", "Notification", "PermissionRequest",
			"PreToolUse", "PostToolUse", "PostToolUseFailure", "StopFailure", "SubagentStart",
			"SubagentStop", "Stop"},
		FailureSignal: sessionagent.SignalHook, InterruptSignal: sessionagent.SignalHook,
		IdleSignal: true, PermissionWait: true, MidturnInput: true, PhoneInput: true, Elicitation: true,
		RegistryProbe: true, SubagentFeed: true, Analytics: true, BackgroundTasks: true,
		AppSessionID: true, AnalyticsContext: true, ClaudeSessionFiles: true, Wake: true,
		NativeRoute: sessionagent.RouteMessagingSocket,
	}
}

func (adapter) WireAgent() string { return "claude_code" }

func (adapter) ComposerNewline() []byte { return nil }

func (adapter) ComposerExactBackspace() bool { return true }

// LaunchCommand: `exec claude` with the app's id, `--resume` for a resume.
// A first prompt travels in FirstPromptEnv: /bin/sh reads it whatever the
// login shell, and `env -u` keeps it out of everything Claude Code runs.
// claude is found on the login shell's PATH, so it always runs.
func (adapter) LaunchCommand(s sessionagent.Start) sessionagent.LaunchCommand {
	switch {
	case s.Resume:
		return sessionagent.LaunchCommand{Command: "exec claude --resume " + s.SessionID, Runs: true}
	case s.Prompt == nil:
		return sessionagent.LaunchCommand{Command: "exec claude --session-id " + s.SessionID, Runs: true}
	}
	return sessionagent.LaunchCommand{
		Command: "exec /bin/sh -c 'exec env -u " + sessionagent.FirstPromptEnv + " claude --session-id " + s.SessionID +
			` "$` + sessionagent.FirstPromptEnv + `"'`,
		Prompt: new(positionalPrompt(*s.Prompt)),
		Runs:   true,
	}
}

func (adapter) NotFoundReason() string { return "claude_not_found" }

// NotFoundMessage: `exec claude` found no claude on the login shell's PATH.
func (adapter) NotFoundMessage() string {
	return "Claude Code was not found on your login-shell PATH. Install it, or add it to PATH, then Restart."
}

// StoresTranscriptPath: Claude readers find a transcript by session id.
func (adapter) StoresTranscriptPath() bool { return false }

// positionalPrompt gives a prompt starting with "-" a leading space, so
// claude never reads it as a flag (its usage documents no `--`).
func positionalPrompt(p string) string {
	if strings.HasPrefix(p, "-") {
		return " " + p
	}
	return p
}

// claudeTranscript is a Claude Code transcript (projects/*/<id>.jsonl).
type claudeTranscript struct{ row sessionagent.Row }

func (t claudeTranscript) OwnerText(capChars int) (string, error) {
	tr, err := terminal.OpenClaudeTranscript(t.row.Home, t.row.SessionID)
	if err != nil {
		return "", err
	}
	return tr.OwnerText(capChars)
}

func (t claudeTranscript) ImportFile() (string, bool) {
	path, err := terminal.FindTranscript(t.row.Home, t.row.SessionID)
	return path, err == nil
}

// ChildImportFile: no child rollouts; Claude sub-agents are listed by folder.
func (claudeTranscript) ChildImportFile(string, []string) (string, bool, error) {
	return "", false, nil
}

func (claudeTranscript) Open(path string) (io.ReadCloser, bool, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, false, err
	}
	return f, false, nil
}

func (adapter) Binary(e harness.Env) (string, string) { return setup{}.Binary(e) }

// resolveBinary: a configured path that exists and is not a directory wins
// over the lookup (FindBinary's rule).
func resolveBinary(override string, find func() string) string {
	if override != "" {
		if info, err := os.Stat(override); err == nil && !info.IsDir() {
			return override
		}
	}
	return find()
}

// SessionModel reads only the selected session's main conversation. Discovery
// and transcript syntax belong to the adapter, not to review consumers.
func (adapter) SessionModel(ctx context.Context, database *db.DB, session *db.TerminalSession, e harness.Env) (string, error) {
	path, err := claudeMainTranscript(ctx, database, session, home(e))
	if err != nil || path == "" {
		return "", err
	}
	return sessionagent.TranscriptModel(ctx, path, false)
}

// Locate only this session's main transcript; discovery errors must fail the
// review rather than silently selecting the default model.
func claudeMainTranscript(ctx context.Context, database *db.DB, session *db.TerminalSession, home string) (string, error) {
	id := session.AgentSessionID.String
	if id == "" {
		ledger, err := database.ListTerminalAgentSessions(session.ID)
		if err != nil {
			return "", err
		}
		if len(ledger) == 0 {
			return "", nil
		}
		id = ledger[len(ledger)-1].AgentSessionID
	}
	if filepath.Base(id) != id {
		return "", fmt.Errorf("invalid main conversation id")
	}
	roots := append([]string{session.FolderPath}, agentfiles.WorktreeRoots(ctx, session.FolderPath)...)
	dirs, err := agentfiles.CandidateDirs(filepath.Join(home, "projects"), roots)
	if err != nil {
		return "", err
	}
	for _, dir := range dirs {
		path := filepath.Join(dir, id+".jsonl")
		info, err := os.Lstat(path)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return "", err
		}
		if !info.Mode().IsRegular() {
			continue
		}
		return path, nil
	}
	return "", nil
}

// LegacyHookCommands is the folder install's hook lines (claudeHookSpecs),
// each naming the workbench. The pre-rename `project …` lines are not here:
// the `project` tombstone answers them (ask #312).
func (adapter) LegacyHookCommands() []harness.LegacyHook {
	w := " --workbench " + harness.PlaceholderWorkbenchID
	return []harness.LegacyHook{
		{Command: "workbench brief" + w, Event: harness.HookBrief},
		{Command: "workbench check" + w + " --stop-hook", Event: harness.HookCheck},
		{Command: "workbench ask-guard" + w + " --stop", Event: harness.HookAskGuardStop},
		{Command: "workbench ask-guard" + w + " --pre-tool-use", Event: harness.HookAskGuardPreToolUse},
		{Command: "workbench watchman-guard" + w, Event: harness.HookWatchmanGuard},
		{Command: "workbench permission-wait" + w, Event: harness.HookPermissionWait},
		{Command: "workbench session-state" + w, Event: harness.HookSessionState},
		{Command: "workbench outside-touch" + w, Event: harness.HookOutsideTouch},
	}
}
