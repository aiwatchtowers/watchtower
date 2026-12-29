package transporttest

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"

	"watchtower/internal/agentkind"
	"watchtower/internal/agentlog"
	"watchtower/internal/agentlogdb"
	"watchtower/internal/automations"
	"watchtower/internal/db"
	"watchtower/internal/devpack"
	"watchtower/internal/harness"
	"watchtower/internal/harness/codex"
	"watchtower/internal/harness/opencode/opencodetest"
	"watchtower/internal/hub/actions/handlers"
	"watchtower/internal/sessionagent"
	"watchtower/internal/sessionfeed"
	"watchtower/internal/sessionhost"
	"watchtower/internal/sessionline"
	"watchtower/internal/sessionstart"
	"watchtower/internal/terminal"
)

// The Workbench session rows (spec §4.1, second table): each drives the
// agent's real hook commands — the ones `integrate` installs — through the
// built watchtower binary against a temp workspace, and reads the
// terminal_sessions row they write. A step is an intent ("prompt", "stop",
// …); the agent turns it into its own hook events and payloads (the hook
// payload fixtures of cmd/testdata), or into a pull signal, which no agent
// has yet (S1, S2: the rollout watch of §3.5 plugs into sessionAgent.pull).

// sessionStep is one intent of a session script.
type sessionStep string

const (
	stepPrompt        sessionStep = "prompt"
	stepTool          sessionStep = "tool"
	stepPermission    sessionStep = "permission"
	stepStop          sessionStep = "stop"
	stepFailure       sessionStep = "failure"
	stepInterrupt     sessionStep = "interrupt"
	stepSubagentStart sessionStep = "subagent-start"
	stepSubagentStop  sessionStep = "subagent-stop"
	stepForeignPrompt sessionStep = "foreign-prompt"
	// stepIdle: the agent sits at an empty prompt (Claude Code's
	// idle_prompt notice); an agent without an idle signal reports nothing.
	stepIdle sessionStep = "idle"
	// Pull-only intents (§3.5): the watch gives up on an unreadable
	// rollout and writes the row's watch issue; an automation's session()
	// waiting on the row ends.
	stepWatchGiveUp    sessionStep = "watch-give-up"
	stepAutomationWait sessionStep = "automation-wait"
)

// sessionStart is the SessionStart intent of one source.
func sessionStart(source string) sessionStep { return sessionStep("session-start:" + source) }

// sessionAgent is a Workbench agent kind as the suite drives it.
type sessionAgent struct {
	kind string
	// hooks returns the installed hook commands per event for the
	// workbench folder dir.
	hooks func(t *testing.T, dir string, workbenchID int64) map[string][]string
	// installed returns every hook command per event devpack installs for
	// the agent, including guards. TestLLMTRANSPORT01_SessionHarnessComplete checks each
	// of the adapter's HookSpecs is among them.
	installed func(t *testing.T, dir string, workbenchID int64) map[string][]string
	// sessionStart is the SessionStart hook call of a source; nil = Claude
	// Code's name with a minimal payload, or codex's captured one.
	sessionStart func(source string) hookCall
	// events maps an intent to the hook events it fires, each with the
	// payload fixture it starts from ("" = a minimal payload) and fields
	// to set.
	events map[sessionStep][]hookCall
	// pull reads the agent's transcript for an intent the hooks do not
	// report (§3.5 Watch) and writes what it finds, or reads what it
	// observes into res; nil = no pull signal.
	pull func(t *testing.T, e *sessionEnv, step sessionStep, res *sessionResult) error
	// transcriptPath is where the agent keeps the session's transcript.
	transcriptPath func(e *sessionEnv) string
	// transcript writes the session's transcript (or rollout) from the
	// fixture of kind at path ("zstd": compressed; "missing": not at all).
	transcript func(t *testing.T, path, kind string)
	// agentHome is the agent's home for its adapter's Transcript.
	agentHome func(e *sessionEnv) string
	// noPermissionHook: no hook of the agent reports its permission prompt.
	// Without it the prompt must show as "approval".
	noPermissionHook bool
	// toolWindow: the row keeps the agent's open tool calls
	// (db.OpenTools), read after each hook of stepTool.
	toolWindow bool
	// conversationID is the row's agent session id; "" = sessionID.
	conversationID string
	// config is what the agent adds to the cell's config.yaml; nil = none.
	config func(t *testing.T) string
}

func (ag *sessionAgent) conversation() string {
	if ag.conversationID != "" {
		return ag.conversationID
	}
	return sessionID
}

type hookCall struct {
	event   string
	payload string // cmd/testdata/<payload>; "" = minimal
	line    int    // the line of a payload file with one event a line, from 1
	set     map[string]any
}

// sessionEnv is one session cell's workspace.
type sessionEnv struct {
	t          *testing.T
	runStarted time.Time
	home       string
	folder     string
	db         *db.DB
	workbench  int64
	row        int64
	sessionID  string
	transcript string
	hooks      map[string][]string
	background []*exec.Cmd
	stderr     []string
}

const (
	sessionID        = "00000000-0000-4000-8000-0000000000a1"
	foreignSessionID = "00000000-0000-4000-8000-0000000000f0"
)

// nextSessionIDs is the conversation a SessionStart of each source moves to.
var nextSessionIDs = map[string]string{
	"resume":  "00000000-0000-4000-8000-0000000000b1",
	"clear":   "00000000-0000-4000-8000-0000000000b2",
	"compact": "00000000-0000-4000-8000-0000000000b3",
}

// sessionResult is what a session cell observed.
type sessionResult struct {
	// States is the row's agent_state after each step ("" = none).
	States []string
	Row    *db.TerminalSession
	// PendingPermissions counts the row's pending permission_requests.
	PendingPermissions int
	// SessionIDs is the row's agent session id after each step.
	SessionIDs []string
	// OpenTurns is the number of open subagent turns after each step.
	OpenTurns []int
	// ToolOpen says whether a tool call was open after each hook of
	// stepTool (sessionAgent.toolWindow only).
	ToolOpen []bool
	// PullErr is the pull signal's error for a step only it reports.
	PullErr error
	// WatchIssue is the row's agent_watch_issue after the steps (§3.5);
	// WatchColumn is false while the column does not exist (before G5).
	WatchIssue  string
	WatchColumn bool
	// WaitStatus and WaitReason are an automation session() wait's end,
	// filled by the stepAutomationWait pull.
	WaitStatus, WaitReason string
	// FeedEntries, FeedLiveOK and FeedErr are `workbench session-feed
	// --json`'s; Title and TitleErr the AI title's owner text
	// (the session adapter's Transcript).
	FeedEntries   int
	FeedSubagents int
	FeedLiveOK    bool
	FeedErr       error
	Title         string
	TitleErr      error
	// LineHolds and LineBusy are the hub's phone-line gate after each step
	// (sessionline.Gate, the live run started with the env): the hold
	// reason ("" = the line goes) and whether it goes while the agent works.
	LineHolds []string
	LineBusy  []bool
	// OlderWrote says a write stamped before the stored state landed.
	OlderWrote bool
	// Imported is the analytics session the import stored for the row's
	// conversation ("" = none) and ImportErr why it did not (S9).
	Imported  string
	ImportErr error
	Stderr    []string
}

// installClaudeHooks installs the claude workbench hooks the session cells
// fire (the brief, the drift check, the state hooks) and returns them.
func installClaudeHooks(t *testing.T, dir string, wb int64) map[string][]string {
	for _, install := range []func() (bool, error){
		func() (bool, error) {
			return devpack.InstallSessionStartHook(dir, devpack.WorkbenchHookCommand(bins.watchtower, wb), wb)
		},
		func() (bool, error) {
			return devpack.InstallStopHook(dir, devpack.WorkbenchStopHookCommand(bins.watchtower, wb), wb)
		},
		func() (bool, error) { return devpack.InstallStateHooks(dir, bins.watchtower, wb) },
	} {
		if _, err := install(); err != nil {
			t.Fatal(err)
		}
	}
	return claudeSettingsHooks(t, filepath.Join(dir, ".claude", "settings.local.json"))
}

var claudeSession = &sessionAgent{
	kind:  "claude",
	hooks: installClaudeHooks,
	installed: func(t *testing.T, dir string, wb int64) map[string][]string {
		installClaudeHooks(t, dir, wb)
		if _, err := devpack.InstallAskGuardHooks(dir, bins.watchtower, wb); err != nil {
			t.Fatal(err)
		}
		return claudeSettingsHooks(t, filepath.Join(dir, ".claude", "settings.local.json"))
	},
	events: map[sessionStep][]hookCall{
		stepPrompt: {{event: "UserPromptSubmit"}},
		stepTool:   {{event: "PostToolUse", set: map[string]any{"tool_name": "Read", "tool_use_id": "toolu_fixture_1"}}},
		stepPermission: {
			{event: "PermissionRequest", set: map[string]any{"tool_name": "Bash", "tool_input": map[string]any{"command": "touch example.txt"}}},
			{event: "Notification", set: map[string]any{"notification_type": "permission_prompt", "message": "Claude needs your permission"}},
		},
		stepStop:    {{event: "Stop", payload: "stop_no_background_tasks.json"}},
		stepFailure: {{event: "StopFailure", payload: "stopfailure_rate_limit.json"}},
		// An Esc fires no Stop in Claude Code; the idle notice moves the row.
		stepInterrupt:     {{event: "Notification", set: map[string]any{"notification_type": "idle_prompt", "message": "Claude is waiting for your input"}}},
		stepIdle:          {{event: "Notification", set: map[string]any{"notification_type": "idle_prompt", "message": "Claude is waiting for your input"}}},
		stepSubagentStart: {{event: "SubagentStart", payload: "subagentstart_teammate.json"}},
		stepSubagentStop:  {{event: "SubagentStop", payload: "subagentstop_teammate.json"}},
		stepForeignPrompt: {{event: "UserPromptSubmit", set: map[string]any{"session_id": foreignSessionID}}},
	},
	transcriptPath: func(e *sessionEnv) string {
		return filepath.Join(e.home, ".claude", "projects", agentlog.Slug(e.folder), sessionID+".jsonl")
	},
	transcript: writeClaudeTranscript,
	agentHome:  func(e *sessionEnv) string { return filepath.Join(e.home, ".claude") },
}

var codexSession = &sessionAgent{
	kind: "codex",
	hooks: func(t *testing.T, _ string, _ int64) map[string][]string {
		out := map[string][]string{}
		for _, h := range codex.CodexHookSet(bins.watchtower) {
			if h.Event != "Stop" && strings.Contains(h.Command, "ask-guard") {
				continue // Only the Stop guard also writes session state.
			}
			out[h.Event] = append(out[h.Event], h.Command)
		}
		return out
	},
	installed: func(*testing.T, string, int64) map[string][]string {
		out := map[string][]string{}
		for _, h := range codex.CodexHookSet(bins.watchtower) {
			out[h.Event] = append(out[h.Event], h.Command)
		}
		return out
	},
	events: map[sessionStep][]hookCall{
		stepPrompt:     {{event: "UserPromptSubmit", payload: "codex_hooks/user_prompt_submit.json"}},
		stepTool:       {{event: "PostToolUse", payload: "codex_hooks/post_tool_use.json"}},
		stepPermission: {{event: "PermissionRequest", payload: "codex_hooks/permission_request.json"}},
		// An empty final message exercises the installed Stop handler without calling its classifier.
		stepStop:          {{event: "Stop", payload: "codex_hooks/stop.json", set: map[string]any{"last_assistant_message": ""}}},
		stepSubagentStart: {{event: "SubagentStart", payload: "codex_hooks/subagent_start.json"}},
		stepSubagentStop:  {{event: "SubagentStop", payload: "codex_hooks/subagent_stop.json"}},
		stepForeignPrompt: {{event: "UserPromptSubmit", payload: "codex_hooks/user_prompt_submit.json",
			set: map[string]any{"session_id": foreignSessionID}}},
		stepInterrupt: {{event: "Interrupt", payload: "codex_hooks/interrupt.json"}},
		// stepFailure: no hook — the rollout pull below.
	},
	pull: codexPull,
	transcriptPath: func(e *sessionEnv) string {
		return filepath.Join(e.home, ".codex", "sessions", "2026", "11", "05", "rollout-2026-11-05T12-00-00-"+sessionID+".jsonl")
	},
	transcript: writeCodexRollout,
	agentHome:  func(e *sessionEnv) string { return filepath.Join(e.home, ".codex") },
}

// The OpenCode conversations of the suite (`ses_` + 26, as the launch mints).
const (
	opencodeSessionID = "ses_00000000000000000000000000"
	opencodeForeignID = "ses_ffffffffffffffffffffffffff"
)

// opencodeCall is one `workbench hook` call of the plugin: the hook event it
// stands for and the envelope the plugin writes on stdin, less the payload
// fields the command does not read. The suite adds transcript_path and
// hook_event_name, which it ignores too. A Stop call has no state key.
func opencodeCall(hook, event, state string, extra map[string]any) hookCall {
	set := map[string]any{"event": event, "tool_guard": true,
		"payload": map[string]any{"sessionID": opencodeSessionID}}
	if state != "" {
		set["state"] = state
	}
	for k, v := range extra {
		set[k] = v
	}
	return hookCall{event: hook, set: set}
}

// installedOpenCodeHooks prepares a session folder as a start does and
// returns the adapter's hook specs the written plugin names.
func installedOpenCodeHooks(t *testing.T, dir string, wb int64) map[string][]string {
	t.Helper()
	ws := t.TempDir()
	env := map[string]string{"HOME": ws, "XDG_CONFIG_HOME": filepath.Join(ws, "config")}
	if _, err := sessionstart.PrepareSession(context.Background(), "opencode", dir, harness.PrepareInput{
		Workspace: ws, DBPath: filepath.Join(ws, "watchtower.db"), Row: 1, SessionID: opencodeSessionID,
		HookBinary: bins.watchtower, LoginEnv: func() map[string]string { return env }}, wb); err != nil {
		t.Fatal(err)
	}
	plugin, err := os.ReadFile(filepath.Join(ws, "sessions", "1", "opencode", "plugins", "watchtower", "index.ts"))
	if err != nil {
		t.Fatal(err)
	}
	a, ok := sessionagent.Of("opencode")
	if !ok {
		t.Fatal("no opencode session adapter")
	}
	out := map[string][]string{}
	for _, h := range a.HookSpecs() {
		if strings.Contains(string(plugin), `"`+path.Base(strings.ReplaceAll(h.Subcommand, " ", "/"))+`"`) {
			out[h.Event] = append(out[h.Event], sessionagent.ShellQuote(bins.watchtower)+" "+h.Subcommand)
		}
	}
	return out
}

// opencodeSession checks the hook commands the written plugin names, the
// database they write and the feed. The fixtures below restate the plugin's
// calls: which of OpenCode's events makes which call is plugin_test.ts's
// (TestOpenCodePluginScript), the log folder the plugin is pointed at is
// TestOpenCodePluginInstalled's, and that opencode.json lists the plugin is
// TestOpenCodeSessionConfigDefaultAsk's.
var opencodeSession = &sessionAgent{
	kind:           "opencode",
	conversationID: opencodeSessionID,
	config: func(t *testing.T) string {
		// The feed's export fallback asks the CLI: never the machine's own.
		return "agents:\n  opencode:\n    path: " + strconv.Quote(opencodetest.FakeBinary(t, opencodetest.Script{})) + "\n"
	},
	// Only the calls that write the session's state: the guards of a tool
	// call and the permission verdict are cmd's own tests. So is a failed
	// turn's session-state: the plugin sends it only when the stop hook
	// recorded nothing, and here it would hide that.
	hooks: func(t *testing.T, dir string, wb int64) map[string][]string {
		out := map[string][]string{}
		for event, commands := range installedOpenCodeHooks(t, dir, wb) {
			for _, c := range commands {
				if (strings.HasSuffix(c, " session-state") && event != "StopFailure") || strings.HasSuffix(c, " ask-guard-stop") {
					out[event] = append(out[event], c)
				}
			}
		}
		return out
	},
	installed: installedOpenCodeHooks,
	events: map[sessionStep][]hookCall{
		stepPrompt: {opencodeCall("UserPromptSubmit", "session.execution.started", "working", nil)},
		// No stepTool: the plugin makes no state call after a tool.
		stepPermission: {opencodeCall("PermissionRequest", "permission.asked", "approval", nil)},
		stepStop: {opencodeCall("Stop", "session.execution.succeeded", "",
			map[string]any{"stop_hook_active": false, "last_assistant_message": ""})},
		// The plugin runs the Stop guard on a failed turn too; its handler
		// records the failure.
		stepFailure: {opencodeCall("StopFailure", "session.execution.failed", "",
			map[string]any{"stop_hook_active": false, "last_assistant_message": "",
				"payload": map[string]any{"sessionID": opencodeSessionID, "error": map[string]any{"type": "provider.free-limit"}}})},
		stepInterrupt: {opencodeCall("Interrupt", "session.execution.interrupted", "idle", nil)},
		// The plugin never sends this one: it names its own session_id and
		// drops another conversation's events. It checks the command's own.
		stepForeignPrompt: {opencodeCall("UserPromptSubmit", "session.execution.started", "working",
			map[string]any{"session_id": opencodeForeignID, "payload": map[string]any{"sessionID": opencodeForeignID}})},
	},
	transcriptPath: func(e *sessionEnv) string {
		return filepath.Join(e.home, ".local", "share", "watchtower", "test", "sessions",
			strconv.FormatInt(e.row, 10), "opencode", "events.jsonl")
	},
	transcript: writeOpenCodeLog,
	agentHome:  func(e *sessionEnv) string { return filepath.Join(e.home, ".local", "share", "opencode") },
}

// writeOpenCodeLog writes the session's event log as the plugin does: the
// module's recorded log, under the suite's conversation id and prompt. OpenCode never
// compresses it, so "zstd" puts the same log, compressed, where it belongs.
func writeOpenCodeLog(t *testing.T, path, kind string) {
	t.Helper()
	src := filepath.Join("..", "harness", "opencode", "testdata", "conformance", "feed", "transcript.jsonl")
	if kind == "missing" {
		return
	}
	raw, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	raw = bytes.ReplaceAll(raw, []byte(`"conformance"`), []byte(`"`+opencodeSessionID+`"`))
	raw = bytes.ReplaceAll(raw, []byte(`"Check the acme build."`), []byte(`"please add a flag"`)) // the suite's prompt
	if kind == "zstd" {
		raw = zstdOf(t, raw)
	}
	writeFile(t, path, string(raw))
}

func zstdOf(t *testing.T, raw []byte) []byte {
	t.Helper()
	enc, err := zstd.NewWriter(nil)
	if err != nil {
		t.Fatal(err)
	}
	out := enc.EncodeAll(raw, nil)
	if err := enc.Close(); err != nil {
		t.Fatal(err)
	}
	return out
}

// claudeSettingsHooks reads the command hooks of a Claude Code settings file.
func claudeSettingsHooks(t *testing.T, path string) map[string][]string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var settings struct {
		Hooks map[string][]struct {
			Hooks []struct {
				Type    string `json:"type"`
				Command string `json:"command"`
			} `json:"hooks"`
		} `json:"hooks"`
	}
	if err := json.Unmarshal(raw, &settings); err != nil {
		t.Fatal(err)
	}
	out := map[string][]string{}
	for event, groups := range settings.Hooks {
		for _, g := range groups {
			for _, h := range g.Hooks {
				if h.Type == "command" {
					out[event] = append(out[event], h.Command)
				}
			}
		}
	}
	return out
}

// newSessionEnv makes the cell's workspace: a config naming workspace
// "test" under a fresh HOME, a workbench on a temp folder with the agent's
// hooks installed, and the agent's terminal_sessions row.
func newSessionEnv(t *testing.T, ag *sessionAgent) *sessionEnv {
	// The folder as a real path (t.TempDir sits under a symlink on macOS),
	// as a workbench folder is: the analytics import matches a session's cwd
	// against it resolved.
	folder, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	e := &sessionEnv{t: t, home: t.TempDir(), folder: folder, sessionID: ag.conversation(),
		runStarted: time.Now().Add(-time.Minute)}
	config := "active_workspace: test\n"
	if ag.config != nil {
		config += ag.config(t)
	}
	writeFile(t, filepath.Join(e.home, ".config", "watchtower", "config.yaml"), config)
	path := filepath.Join(e.home, ".local", "share", "watchtower", "test", "watchtower.db")
	raw, err := os.ReadFile(migratedDB(t))
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, path, string(raw))
	d, err := db.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	e.db = d
	if e.workbench, err = d.CreateWorkbench("acme", e.folder); err != nil {
		t.Fatal(err)
	}
	e.transcript = ag.transcriptPath(e)
	res, err := d.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path, agent_session_id, agent_transcript_path)
		VALUES (?, ?, 's', ?, ?, NULLIF(?, ''))`, e.workbench, ag.kind, e.folder, e.sessionID, storedTranscriptPath(t, ag.kind, e.transcript))
	if err != nil {
		t.Fatal(err)
	}
	e.row, _ = res.LastInsertId()
	e.transcript = ag.transcriptPath(e) // may sit in the row's own folder
	e.hooks = ag.hooks(t, e.folder, e.workbench)
	t.Cleanup(e.stopBackground)
	return e
}

// payload builds a hook input: the fixture (or a minimal one) with the
// row's session id, folder and transcript, then the call's own fields.
func (e *sessionEnv) payload(c hookCall) []byte {
	m := map[string]any{}
	if c.payload != "" {
		raw, err := os.ReadFile(filepath.Join("..", "..", "cmd", "testdata", c.payload))
		if err != nil {
			e.t.Fatal(err)
		}
		if c.line > 0 {
			lines := bytes.Split(raw, []byte("\n"))
			if c.line > len(lines) {
				e.t.Fatalf("%s has no line %d", c.payload, c.line)
			}
			raw = lines[c.line-1]
		}
		if err := json.Unmarshal(raw, &m); err != nil {
			e.t.Fatal(err)
		}
	}
	m["cwd"] = e.folder
	if _, conversation := m["conversationId"]; conversation {
		// Antigravity's own names. The captured line is the event itself.
		if m["hookEventName"] != c.event {
			e.t.Fatalf("%s line %d is %v, not %s", c.payload, c.line, m["hookEventName"], c.event)
		}
		m["conversationId"], m["rootConversationId"] = e.sessionID, e.sessionID
		m["transcriptPath"] = strings.ReplaceAll(e.transcript, sessionID, e.sessionID)
	} else if _, camel := m["sessionId"]; camel {
		// Copilot's own names; the payload's shape says which event it is.
		m["sessionId"] = e.sessionID
		if _, ok := m["transcriptPath"]; ok {
			m["transcriptPath"] = e.transcript
		}
	} else {
		m["session_id"] = e.sessionID
		m["transcript_path"] = e.transcript
		m["hook_event_name"] = c.event
	}
	for k, v := range c.set {
		m[k] = v
	}
	b, err := json.Marshal(m)
	if err != nil {
		e.t.Fatal(err)
	}
	return b
}

// fire runs every installed command of the call's event with its payload.
// A PermissionRequest hook holds its prompt open for an answer, so it runs
// in the background until the cell ends.
func (e *sessionEnv) fire(c hookCall) {
	if len(e.hooks[c.event]) == 0 {
		e.t.Fatalf("no %s hook is installed", c.event)
	}
	for _, command := range e.hooks[c.event] {
		cmd := exec.Command("/bin/sh", "-c", command)
		cmd.Dir = e.folder
		cmd.Env = append(e.environ(), "WATCHTOWER_TERMINAL_SESSION_ID="+strconv.FormatInt(e.row, 10))
		cmd.Stdin = bytes.NewReader(e.payload(c))
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		if c.event == "PermissionRequest" && strings.Contains(command, "permission-wait") {
			if err := cmd.Start(); err != nil {
				e.t.Fatal(err)
			}
			e.background = append(e.background, cmd)
			continue
		}
		// A hook that never finishes is go test -timeout's to report.
		if err := cmd.Run(); err != nil {
			e.t.Errorf("%s hook %q: %v", c.event, command, err)
		}
		if s := strings.TrimSpace(stderr.String()); s != "" {
			e.stderr = append(e.stderr, s)
		}
	}
}

// environ is the hooks' environment: the cell's own HOME, CODEX_HOME and
// COPILOT_HOME, so session cells run in parallel, and no WATCHTOWER_* variable of the
// developer's shell (a config path would point the hooks at a real
// workspace).
func (e *sessionEnv) environ() []string {
	var env []string
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "HOME=") && !strings.HasPrefix(kv, "CODEX_HOME=") &&
			!strings.HasPrefix(kv, "XDG_") &&
			!strings.HasPrefix(kv, "COPILOT_HOME=") &&
			!strings.HasPrefix(kv, "WATCHTOWER_") {
			env = append(env, kv)
		}
	}
	return append(env, "HOME="+e.home, "CODEX_HOME="+filepath.Join(e.home, ".codex"),
		"COPILOT_HOME="+filepath.Join(e.home, ".copilot"))
}

func (e *sessionEnv) stopBackground() {
	for _, cmd := range e.background {
		// The prompt is closed the way the agent closes it; the hook's own
		// SIGTERM handling is under test. One that ignores it is go test
		// -timeout's to report.
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
		_ = cmd.Wait()
	}
	e.background = nil
}

func (e *sessionEnv) rowNow() *db.TerminalSession {
	s, err := e.db.GetTerminalSession(e.row)
	if err != nil {
		e.t.Fatal(err)
	}
	return s
}

// openTurns counts the row's subagent turns still open (agent_turns JSON:
// start > stop).
func (e *sessionEnv) openTurns() int {
	var raw sql.NullString
	if err := e.db.QueryRow(`SELECT agent_turns FROM terminal_sessions WHERE id = ?`, e.row).Scan(&raw); err != nil {
		e.t.Fatal(err)
	}
	var turns struct {
		Turns map[string]struct{ Start, Stop string } `json:"turns"`
	}
	if raw.Valid {
		_ = json.Unmarshal([]byte(raw.String), &turns)
	}
	n := 0
	for _, tr := range turns.Turns {
		if tr.Start > tr.Stop {
			n++
		}
	}
	return n
}

// watchIssue is the row's agent_watch_issue; present is false while the
// column does not exist (before G5's migration).
func (e *sessionEnv) watchIssue() (issue string, present bool) {
	var v sql.NullString
	err := e.db.QueryRow(`SELECT agent_watch_issue FROM terminal_sessions WHERE id = ?`, e.row).Scan(&v)
	if err != nil && strings.Contains(err.Error(), "no such column") {
		return "", false
	}
	if err != nil {
		e.t.Fatal(err)
	}
	return v.String, true
}

// lineGate is the shared line gate (the hub's phone lines, the daemon's
// agent messages) on the row now, as the live run the env started.
func (e *sessionEnv) lineGate() (hold string, whileBusy bool) {
	now := time.Now()
	_, row, err := sessionline.Load(context.Background(), e.db, e.row, e.runStarted, now)
	if err != nil {
		e.t.Fatal(err)
	}
	return sessionline.Gate(row, now)
}

func (e *sessionEnv) pendingPermissions() int {
	var n int
	if err := e.db.QueryRow(`SELECT COUNT(*) FROM permission_requests WHERE terminal_session_id = ? AND status = 'pending'`, e.row).Scan(&n); err != nil {
		e.t.Fatal(err)
	}
	return n
}

// run plays a session scenario's script and reports what the row went
// through.
func (ag *sessionAgent) run(t *testing.T, s *Scenario) *sessionResult {
	e := newSessionEnv(t, ag)
	res := &sessionResult{}
	if s.Fixture.File != "" {
		ag.transcript(t, e.transcript, s.Fixture.File)
	}
	for _, step := range s.Fixture.Session {
		ag.play(e, step, res)
		if step == stepPermission {
			// The request row is written by the permission-wait hook running
			// in the background; with none (no permission wait) every hook
			// has finished and the count is final.
			if len(e.background) > 0 {
				e.waitFor(func() bool { return e.pendingPermissions() > 0 })
			}
			res.PendingPermissions = e.pendingPermissions()
		}
		row := e.rowNow()
		res.States = append(res.States, row.AgentState.String)
		res.SessionIDs = append(res.SessionIDs, row.AgentSessionID.String)
		res.OpenTurns = append(res.OpenTurns, e.openTurns())
		hold, busy := e.lineGate()
		res.LineHolds = append(res.LineHolds, hold)
		res.LineBusy = append(res.LineBusy, busy)
	}
	if s.Fixture.OlderWrite {
		// A write stamped before the stored state writes nothing, through
		// the one writer both hook paths share.
		row := e.rowNow()
		wrote, err := e.db.SetTerminalAgentState(e.row, e.workbench, e.sessionID, "working",
			row.AgentStateAt.Add(-time.Minute), "", nil, true, db.AgentOrder{})
		if err != nil {
			t.Fatal(err)
		}
		res.OlderWrote = wrote
	}
	if s.Fixture.ReadFeed {
		res.FeedEntries, res.FeedSubagents, res.FeedLiveOK, res.FeedErr = e.feed()
		res.Title, res.TitleErr = e.title(ag)
	}
	if s.Fixture.Analytics {
		res.Imported, res.ImportErr = e.importAnalytics(ag)
	}
	e.stopBackground()
	res.Row = e.rowNow()
	res.WatchIssue, res.WatchColumn = e.watchIssue()
	res.Stderr = e.stderr
	return res
}

// play fires one intent: its hook events, or the pull signal when the
// agent's hooks do not report it.
func (ag *sessionAgent) play(e *sessionEnv, step sessionStep, res *sessionResult) {
	if source, ok := strings.CutPrefix(string(step), "session-start:"); ok {
		if id, ok := nextSessionIDs[source]; ok && ag.reportsSessionStart(e) {
			e.sessionID = id // a new conversation per source
		}
		if ag.sessionStart != nil {
			e.fire(ag.sessionStart(source))
			return
		}
		if len(e.hooks["SessionStart"]) == 0 {
			res.PullErr = fmt.Errorf("%s: no SessionStart hook reports %q", ag.kind, source)
			return
		}
		payload := "codex_hooks/session_start_" + source + ".json"
		if ag.kind == "claude" {
			payload = ""
		}
		e.fire(hookCall{event: "SessionStart", payload: payload, set: map[string]any{"source": source}})
		return
	}
	calls, ok := ag.events[step]
	if !ok {
		if ag.pull == nil {
			res.PullErr = fmt.Errorf("%s: no hook reports %q and no pull signal reads it", ag.kind, step)
			return
		}
		if err := ag.pull(e.t, e, step, res); err != nil {
			res.PullErr = err
		}
		return
	}
	for _, c := range calls {
		e.fire(c)
		if step == stepTool && ag.toolWindow {
			open, err := e.db.OpenTools(e.row, e.runStarted)
			if err != nil {
				e.t.Fatal(err)
			}
			res.ToolOpen = append(res.ToolOpen, open)
		}
	}
}

// reportsSessionStart: one of the agent's hooks tells of a SessionStart.
func (ag *sessionAgent) reportsSessionStart(e *sessionEnv) bool {
	return ag.sessionStart != nil || len(e.hooks["SessionStart"]) > 0
}

// waitFor polls cond, which another process's write makes true (the
// database is the only signal). No deadline: a wait that never ends is go
// test -timeout's to report.
func (e *sessionEnv) waitFor(cond func() bool) {
	for !cond() {
		time.Sleep(20 * time.Millisecond)
	}
}

// feed runs `workbench session-feed --json` for the row and counts its
// entries.
func (e *sessionEnv) feed() (entries, subagents int, liveOK bool, err error) {
	cmd := exec.Command(bins.watchtower, "workbench", "session-feed", "--session", strconv.FormatInt(e.row, 10), "--json")
	cmd.Dir = e.folder
	cmd.Env = e.environ()
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return 0, 0, false, fmt.Errorf("session-feed: %w: %s", err, strings.TrimSpace(stderr.String()))
	}
	var out struct {
		Entries []struct {
			ID string `json:"id"`
		} `json:"entries"`
		Subagents []json.RawMessage `json:"subagents"`
		LiveOK    bool              `json:"live_ok"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &out); err != nil {
		return 0, 0, false, fmt.Errorf("session-feed output: %w", err)
	}
	// A reader's own card ("couldn't read the transcript", "not in a format we
	// know") is no entry of it.
	for _, m := range out.Entries {
		if !strings.HasSuffix(m.ID, ":feed-error") && !strings.HasSuffix(m.ID, ":feed-format") {
			entries++
		}
	}
	return entries, len(out.Subagents), out.LiveOK, nil
}

// openCodeExport is a one-turn conversation as `session export` prints it.
func openCodeExport(id, folder string) string {
	return fmt.Sprintf(`{"info":{"id":%q,"location":{"directory":%q},"time":{"updated":1793880001000}},"messages":[
		{"id":"msg_1","type":"user","time":{"created":1793880000000},"text":"please add a flag","files":[],"agents":[]},
		{"id":"msg_2","type":"assistant","time":{"created":1793880000500,"completed":1793880001000},"model":{"id":"fixture","providerID":"acme"},
			"cost":0,"tokens":{"input":10,"output":5,"reasoning":0,"cache":{"read":0,"write":0}},"content":[{"type":"text","text":"done, flag added"}]}]}`, id, folder)
}

// importAnalytics gives the row's agent a one-turn conversation run in the
// workbench folder (synthetic: transcript lines, or the CLI's export) and imports the workbench into agent analytics through
// the production importer and its default session adapters. It returns the
// agent of the analytics session stored for the row's conversation, "" when
// none was.
func (e *sessionEnv) importAnalytics(ag *sessionAgent) (string, error) {
	t := e.t
	override := harness.Override{Home: func() string { return ag.agentHome(e) }}
	switch ag.kind {
	case "opencode": // the importer asks the CLI
		bin := opencodetest.FakeBinary(t, opencodetest.Script{"session export " + e.sessionID + " --standalone": {Stdout: openCodeExport(e.sessionID, e.folder)}})
		override.Binary = func() (string, error) { return bin, nil }
		// The importer reads an idle conversation; its row says so.
		if _, err := e.db.Exec(`UPDATE terminal_sessions SET agent_state = 'waiting', agent_state_at = '2026-11-05T12:00:02.000Z' WHERE id = ?`, e.row); err != nil {
			t.Fatal(err)
		}
	case "claude":
		lines := []map[string]any{
			{"type": "user", "sessionId": e.sessionID, "cwd": e.folder, "timestamp": "2026-11-05T12:00:00.000Z",
				"uuid": "00000000-0000-0000-0000-0000000000e1", "message": map[string]any{"role": "user", "content": "please add a flag"}},
			{"type": "assistant", "sessionId": e.sessionID, "cwd": e.folder, "timestamp": "2026-11-05T12:00:01.000Z",
				"uuid": "00000000-0000-0000-0000-0000000000e2", "requestId": "req_fixture_1",
				"message": map[string]any{"id": "msg_fixture_1", "role": "assistant", "model": fakeModel,
					"content": []any{map[string]any{"type": "text", "text": "done, flag added"}},
					"usage":   map[string]any{"input_tokens": 10, "output_tokens": 5}}},
		}
		var b strings.Builder
		for _, l := range lines {
			l["synthetic"] = true
			raw, err := json.Marshal(l)
			if err != nil {
				t.Fatal(err)
			}
			b.Write(append(raw, '\n'))
		}
		writeFile(t, e.transcript, b.String())
	case "agy":
		writeAgyTranscript(t, e.transcript, "plain")
	default:
		file := "session_rollout_ok.jsonl"
		if ag.kind == "copilot" {
			file = "session_events_ok.jsonl"
		}
		raw, err := os.ReadFile(filepath.Join("testdata", ag.kind, file))
		if err != nil {
			t.Fatal(err)
		}
		raw = bytes.ReplaceAll(raw, []byte("SESSION"), []byte(e.sessionID))
		raw = bytes.ReplaceAll(raw, []byte(`"cwd":"/work"`), []byte(`"cwd":`+strconv.Quote(e.folder)))
		writeFile(t, e.transcript, string(raw))
	}
	dir := filepath.Join(e.home, ".local", "share", "watchtower", "test")
	al, err := agentlogdb.Open(filepath.Join(dir, "agentlog.db"))
	if err != nil {
		return "", err
	}
	defer al.Close()
	if _, err := agentlogdb.MoveFromMain(context.Background(), e.db, al, filepath.Join(dir, "agentlog.db.move.lock")); err != nil {
		return "", err
	}
	res, err := agentlog.Scan(context.Background(), e.db, al, e.workbench,
		agentlog.Options{ClaudeDir: filepath.Join(e.home, ".claude"), CodexHome: filepath.Join(e.home, ".codex"),
			Env: harness.Env{Overrides: map[harness.ID]harness.Override{harness.ID(ag.kind): override}}})
	if err != nil {
		return "", err
	}
	if res.FirstFailure != nil {
		return "", res.FirstFailure
	}
	var agent string
	var row sql.NullInt64
	err = al.QueryRow(`SELECT agent, terminal_session_id FROM agent_log_sessions WHERE session_uuid = ?`, e.sessionID).Scan(&agent, &row)
	if errors.Is(err, sql.ErrNoRows) {
		return "", fmt.Errorf("%w (missing %d, outside the workbench %d)", errNothingImported, res.CodexRolloutsMissing, res.CodexOutsideWorkbench)
	}
	if err != nil {
		return "", err
	}
	if !row.Valid || row.Int64 != e.row {
		return "", fmt.Errorf("the analytics session is not attached to row %d (%v)", e.row, row)
	}
	return agent, nil
}

// errNothingImported: the scan ran and stored no session for the row.
var errNothingImported = errors.New("nothing imported")

// storedTranscriptPath is what the row of an agent of kind holds: path where
// production can store one (the adapter asks for it, or a SessionStart
// reports it), else "".
func storedTranscriptPath(t *testing.T, kind, path string) string {
	t.Helper()
	a, ok := sessionagent.Of(kind)
	if !ok {
		t.Fatalf("no session adapter for %s", kind)
	}
	if a.StoresTranscriptPath() || slices.ContainsFunc(a.HookSpecs(), func(h sessionagent.HookSpec) bool {
		return h.Event == "SessionStart"
	}) {
		return path
	}
	return ""
}

// title is the owner text the AI title is made from.
func (e *sessionEnv) title(ag *sessionAgent) (string, error) {
	a, ok := sessionagent.Of(ag.kind)
	if !ok {
		return "", fmt.Errorf("no session adapter for %s", ag.kind)
	}
	row := sessionagent.Row{SessionID: e.sessionID, TranscriptPath: e.transcript, Home: ag.agentHome(e), Dir: harness.SessionDir(e.db.Path(), e.row)}
	return a.Transcript(row).OwnerText(400)
}

// writeClaudeTranscript writes a two-line Claude Code transcript (owner
// prompt, assistant answer) at path, zstd-compressed for kind "zstd".
func writeClaudeTranscript(t *testing.T, path, kind string) {
	if kind == "subagents" {
		// An Agent call in the main transcript, the subagent's own
		// transcript and meta beside it (<session>/subagents/).
		writeTranscript(t, path, kind, filepath.Join("testdata", "claude", "session_subagents.jsonl"))
		sub := filepath.Join(strings.TrimSuffix(path, ".jsonl"), "subagents")
		writeTranscript(t, filepath.Join(sub, "agent-ag1.meta.json"), kind, filepath.Join("testdata", "claude", "session_subagent.meta.json"))
		writeTranscript(t, filepath.Join(sub, "agent-ag1.jsonl"), kind, filepath.Join("testdata", "claude", "session_subagent.jsonl"))
		return
	}
	writeTranscript(t, path, kind, filepath.Join("testdata", "claude", "session_transcript.jsonl"))
}

// writeCodexRollout writes a codex rollout at path from the fixture of
// kind: "rollout_ok", "rollout_failed", "rollout_aborted" or "zstd".
func writeCodexRollout(t *testing.T, path, kind string) {
	src := kind
	if kind == "zstd" || kind == "plain" {
		src = "rollout_ok"
	}
	writeTranscript(t, path, kind, filepath.Join("testdata", "codex", "session_"+src+".jsonl"))
	if kind == "subagents" {
		// The spawned agent's own rollout, beside its parent's.
		child := filepath.Join(filepath.Dir(path), "rollout-2026-11-05T12-00-01-"+codexChildID+".jsonl")
		writeTranscript(t, child, kind, filepath.Join("testdata", "codex", "session_rollout_child.jsonl"))
	}
}

// codexChildID is the subagent thread the codex subagents fixture spawns.
const codexChildID = "00000000-0000-4000-8000-0000000000c1"

func writeTranscript(t *testing.T, path, kind, src string) {
	t.Helper()
	if kind == "missing" {
		return
	}
	if kind == "zstd" {
		// The compressed copy is committed (no zstd binary or package is
		// needed), its session id already the suite's: `sed s/SESSION/<id>/
		// <src> | zstd -q -c > <src>.zst` after any change of src.
		src += ".zst"
	}
	raw, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	if kind != "zstd" {
		raw = bytes.ReplaceAll(raw, []byte("SESSION"), []byte(sessionID))
	}
	writeFile(t, path, string(raw))
}

// ---- session scenarios -----------------------------------------------------

// sessionScenario is a session row. A hook that reported "not recorded"
// fails the cell whatever its assertion says: the hook ran into an error,
// not the agent's behaviour.
func sessionScenario(name string, requires []Cap, file string, steps []sessionStep, assert func(c *Cell, r *sessionResult) error) *Scenario {
	return &Scenario{Name: name, Levels: []Level{LevelSession}, Requires: requires,
		Fixture: Fixture{File: file, Session: steps},
		Assert: func(c *Cell) error {
			for _, line := range c.O.Session.Stderr {
				if strings.Contains(line, "not recorded") {
					return fmt.Errorf("a hook failed: %s", line)
				}
			}
			return assert(c, c.O.Session)
		}}
}

func withFixture(s *Scenario, set func(*Fixture)) *Scenario {
	set(&s.Fixture)
	return s
}

// transcriptReadable checks the session's transcript reaches the feed, the
// live line and the AI title.
func transcriptReadable(r *sessionResult) error {
	switch {
	case r.FeedErr != nil:
		return r.FeedErr
	case r.FeedEntries == 0:
		return errors.New("no feed entries")
	case !r.FeedLiveOK:
		return errors.New("no live line")
	}
	return nil
}

// titleReadable checks the owner's text reaches the AI title; an agent whose
// adapter gives none must say so, never an empty or a foreign title.
func titleReadable(c *Cell, r *sessionResult) error {
	if !c.A.Caps.Has(CapOwnerText) {
		if !errors.Is(r.TitleErr, terminal.ErrNoTranscript) || r.Title != "" {
			return fmt.Errorf("an agent without owner text gave the title %q (%v)", r.Title, r.TitleErr)
		}
		return nil
	}
	if r.TitleErr != nil || !strings.Contains(r.Title, "please add a flag") {
		return fmt.Errorf("no title text (%v)", r.TitleErr)
	}
	return nil
}

// wantStates checks the row's state after each step.
func wantStates(want ...string) func(c *Cell, r *sessionResult) error {
	return func(_ *Cell, r *sessionResult) error {
		if r.PullErr != nil {
			return r.PullErr
		}
		for i, w := range want {
			if i >= len(r.States) {
				return fmt.Errorf("no step %d", i+1)
			}
			if w != "*" && r.States[i] != w {
				return fmt.Errorf("after step %d the row is %q, want %q (%s)", i+1, r.States[i], w, strings.Join(r.Stderr, "; "))
			}
		}
		return nil
	}
}

var sessionScenarios = []*Scenario{
	sessionScenario("session-prompt", nil, "", []sessionStep{stepPrompt}, wantStates("working")),
	sessionScenario("session-tool", []Cap{CapToolState}, "", []sessionStep{stepPrompt, stepTool},
		func(c *Cell, r *sessionResult) error {
			if c.A.Session.toolWindow && !slices.Equal(r.ToolOpen, []bool{true, false}) {
				return fmt.Errorf("open tool call after each hook: %v, want open, then closed", r.ToolOpen)
			}
			if c.Supported {
				return wantStates("working", "working")(c, r)
			}
			// Nothing reports the call: the prompt's state stays.
			if r.PullErr == nil || !slices.Equal(r.States, []string{"working", "working"}) {
				return fmt.Errorf("without a tool state the row went %v (%v)", r.States, r.PullErr)
			}
			return nil
		}),
	sessionScenario("session-permission", []Cap{CapPermissionWait}, "", []sessionStep{stepPrompt, stepPermission},
		func(c *Cell, r *sessionResult) error {
			if !c.Supported && c.A.Session.noPermissionHook {
				// The prompt is seen by nobody: the row stays working, and
				// there is no request to answer.
				if r.PullErr == nil || !slices.Equal(r.States, []string{"working", "working"}) || r.PendingPermissions != 0 {
					return fmt.Errorf("without a permission hook the row went %v with %d pending requests (%v)",
						r.States, r.PendingPermissions, r.PullErr)
				}
				return nil
			}
			if err := wantStates("working", "approval")(c, r); err != nil {
				return err
			}
			if !c.Supported {
				// S3: no permission wait, so no request the phone could
				// answer; the hub refuses the answer as not_supported (S4).
				if r.PendingPermissions != 0 {
					return fmt.Errorf("%d pending permission requests without a permission wait", r.PendingPermissions)
				}
				return nil
			}
			if r.PendingPermissions != 1 {
				return fmt.Errorf("%d pending permission requests, want 1: the prompt cannot be answered off the TUI", r.PendingPermissions)
			}
			return nil
		}),
	sessionScenario("session-stop", nil, "", []sessionStep{stepPrompt, stepStop}, wantStates("working", "waiting")),
	sessionScenario("session-failure", []Cap{CapFailureSignal}, "rollout_failed", []sessionStep{stepPrompt, stepFailure},
		func(c *Cell, r *sessionResult) error {
			if !c.Supported {
				// Nothing tells of a failed turn, and nothing makes one up.
				if err := hooksOnly(r); err != nil {
					return err
				}
				if r.PullErr == nil || r.Row.AgentFailure != nil {
					return errors.New("an agent without a failure signal reported a failed turn")
				}
				return nil
			}
			if err := wantStates("working", "waiting")(c, r); err != nil {
				return err
			}
			if r.Row.AgentFailure == nil {
				return errors.New("no agent_failed_at")
			}
			return nil
		}),
	sessionScenario("session-interrupt", []Cap{CapInterruptSignal}, "rollout_aborted", []sessionStep{stepPrompt, stepInterrupt},
		wantStates("working", "waiting")),
	sessionScenario("session-subagents", []Cap{CapSubagentTurns}, "", []sessionStep{stepPrompt, stepSubagentStart, stepSubagentStop},
		func(c *Cell, r *sessionResult) error {
			if !c.Supported {
				// No hook tells of a subagent, so none is ever counted.
				if err := hooksOnly(r); err != nil {
					return err
				}
				if r.PullErr == nil || !slices.Equal(r.OpenTurns, []int{0, 0, 0}) {
					return fmt.Errorf("open subagent turns %v of an agent that reports none (%v)", r.OpenTurns, r.PullErr)
				}
				// The row stays working.
				if len(r.States) != 3 || r.States[2] != "working" {
					return fmt.Errorf("without subagent turns the row went %v", r.States)
				}
				return nil
			}
			if err := wantStates("working", "*", "*")(c, r); err != nil {
				return err
			}
			if r.OpenTurns[1] != 1 || r.OpenTurns[2] != 0 {
				return fmt.Errorf("open subagent turns %v, want 1 after the start and 0 after the stop", r.OpenTurns[1:])
			}
			return nil
		}),
	sessionScenario("session-start-sources", []Cap{CapSessionStart}, "",
		[]sessionStep{sessionStart("startup"), stepPrompt, sessionStart("resume"), sessionStart("clear"), sessionStart("compact")},
		func(c *Cell, r *sessionResult) error {
			if !c.Supported {
				// The row keeps its conversation and its prompt's state.
				for _, id := range r.SessionIDs {
					if id != r.SessionIDs[0] || id == "" {
						return fmt.Errorf("the row's conversation moved without a SessionStart: %v", r.SessionIDs)
					}
				}
				if r.Row.AgentState.String != "working" {
					return fmt.Errorf("the row is %q after the prompt", r.Row.AgentState.String)
				}
				return nil
			}
			if r.SessionIDs[0] != sessionID {
				return fmt.Errorf("startup moved the row to %q", r.SessionIDs[0])
			}
			for i, source := range []string{"resume", "clear", "compact"} {
				if got := r.SessionIDs[2+i]; got != nextSessionIDs[source] {
					return fmt.Errorf("after %s the row names session %q, want %q", source, got, nextSessionIDs[source])
				}
			}
			return nil
		}),
	// The row's own prompt after the foreign one is the control: the hook
	// did run and would have written.
	sessionScenario("session-foreign-id", nil, "", []sessionStep{stepForeignPrompt, stepPrompt}, wantStates("", "working")),
	withFixture(sessionScenario("session-older-event", nil, "", []sessionStep{stepPrompt, stepStop},
		func(c *Cell, r *sessionResult) error {
			if err := wantStates("working", "waiting")(c, r); err != nil {
				return err
			}
			if r.OlderWrote || r.Row.AgentState.String != "waiting" {
				return errors.New("an older event was written over a newer state")
			}
			return nil
		}), func(f *Fixture) { f.OlderWrite = true }),
	withFixture(sessionScenario("session-transcript", nil, "plain", nil,
		func(c *Cell, r *sessionResult) error {
			if err := transcriptReadable(r); err != nil {
				return err
			}
			return titleReadable(c, r)
		}),
		func(f *Fixture) { f.ReadFeed = true }),
	withFixture(sessionScenario("session-compressed-transcript", []Cap{CapCompressedTranscript}, "zstd", nil,
		func(c *Cell, r *sessionResult) error {
			if !c.Supported {
				// The agent never compresses its transcript; one found
				// compressed anyway is refused or read as nothing, never
				// shown as garbage.
				if r.FeedErr == nil && r.FeedEntries > 0 {
					return fmt.Errorf("a compressed transcript the agent never writes gave %d feed entries", r.FeedEntries)
				}
				return nil
			}
			if err := transcriptReadable(r); err != nil {
				return fmt.Errorf("compressed transcript: %w", err)
			}
			if err := titleReadable(c, r); err != nil {
				return fmt.Errorf("compressed transcript: %w", err)
			}
			return nil
		}), func(f *Fixture) { f.ReadFeed = true }),
	// S9: the session's transcript reaches agent analytics, attached to its
	// row, through the session adapter's Transcript.
	withFixture(sessionScenario("session-analytics", []Cap{CapAnalytics}, "", nil,
		func(c *Cell, r *sessionResult) error {
			if !c.Supported {
				if r.Imported != "" || !errors.Is(r.ImportErr, errNothingImported) {
					return fmt.Errorf("an agent without analytics was imported as %q (%v), want a scan that stores nothing",
						r.Imported, r.ImportErr)
				}
				return nil
			}
			if r.ImportErr != nil {
				return r.ImportErr
			}
			if r.Imported != c.A.Name {
				return fmt.Errorf("imported as %q, want %q", r.Imported, c.A.Name)
			}
			return nil
		}), func(f *Fixture) { f.Analytics = true }),
	// The session's subagents reach the feed's Subagents list (S8).
	withFixture(sessionScenario("session-subagent-feed", []Cap{CapSubagentFeed}, "subagents", nil,
		func(c *Cell, r *sessionResult) error {
			if r.FeedErr != nil {
				return r.FeedErr
			}
			if !c.Supported {
				if r.FeedSubagents != 0 {
					return fmt.Errorf("%d subagents listed for an agent whose feed has none", r.FeedSubagents)
				}
				return nil
			}
			if r.FeedSubagents != 1 {
				return fmt.Errorf("%d subagents listed in the feed, want 1", r.FeedSubagents)
			}
			return nil
		}), func(f *Fixture) { f.ReadFeed = true }),
	// S4: what the phone asks of the session. An agent row without a
	// capability refuses it as not_supported with the agent's name, never
	// "no longer exists"; one with it takes it (handlers.PhoneRefusal).
	sessionScenario("session-phone-refusals", []Cap{CapPermissionWait}, "", []sessionStep{stepPrompt},
		func(c *Cell, r *sessionResult) error {
			if err := wantStates("working")(c, r); err != nil {
				return err
			}
			agent, ok := agentkind.Parse(c.A.Name)
			if !ok {
				return fmt.Errorf("%s is not an agent kind", c.A.Name)
			}
			want := map[string]string{"session_input": "", "session_finish_request": ""}
			if c.Supported {
				want["permission_answer"], want["session_interrupt"] = "", ""
			} else {
				name := agent.DisplayName()
				want["permission_answer"] = name + " sessions can't answer this permission from the phone yet. Answer it on your tower."
				want["session_interrupt"] = name + " sessions can't be interrupted from the phone yet. Stop it on your tower."
			}
			if !c.A.Caps.PhoneInput {
				msg := agent.DisplayName() + " sessions can't take messages from the phone yet. Type it on your tower."
				want["session_input"], want["session_finish_request"] = msg, msg
			}
			for kind, msg := range want {
				got, refused := handlers.PhoneRefusal(kind, agent)
				if refused != (msg != "") || got != msg {
					return fmt.Errorf("%s: refused=%v %q, want %q", kind, refused, got, msg)
				}
			}
			return nil
		}),
	// S5: a phone or Workchat line while the agent works. An agent that
	// takes it mid-turn gets it at once (while busy); any other holds it
	// until idle (agent_busy), and both take it once the turn stops.
	sessionScenario("session-midturn-line", []Cap{CapMidturnInput}, "", []sessionStep{stepPrompt, stepStop},
		func(c *Cell, r *sessionResult) error {
			if err := wantStates("working", "waiting")(c, r); err != nil {
				return err
			}
			wantHold, wantBusy := "", true
			if !c.Supported {
				wantHold, wantBusy = "agent_busy", false
			}
			if r.LineHolds[0] != wantHold || r.LineBusy[0] != wantBusy {
				return fmt.Errorf("while working the line gate says hold %q busy %v, want %q %v",
					r.LineHolds[0], r.LineBusy[0], wantHold, wantBusy)
			}
			if r.LineHolds[1] != "" || r.LineBusy[1] {
				return fmt.Errorf("at idle the line gate says hold %q busy %v, want it to go", r.LineHolds[1], r.LineBusy[1])
			}
			return nil
		}),
	// S10: an idle prompt. An agent with an idle signal moves the row to
	// waiting; one without reports nothing, so the row stays working rather
	// than going silently idle, and its capability row (the Settings
	// caption's source) says so.
	sessionScenario("session-idle-notice", []Cap{CapIdleSignal}, "", []sessionStep{stepPrompt, stepIdle},
		func(c *Cell, r *sessionResult) error {
			if c.Supported {
				return wantStates("working", "waiting")(c, r)
			}
			if r.PullErr == nil {
				return errors.New("an agent without an idle signal reported the idle prompt")
			}
			if len(r.States) != 2 || r.States[1] != "working" {
				return fmt.Errorf("the row went %v, want it to stay working", r.States)
			}
			if a, ok := sessionagent.Of(c.A.Name); !ok || a.Caps().IdleSignal {
				return fmt.Errorf("%s: the capability row claims an idle signal", c.A.Name)
			}
			return nil
		}),
	// A rollout the watch cannot read: the row never stays a silent
	// working (§3.5). Without a transcript watch the hooks alone drive
	// the row, which is the unsupported branch.
	sessionScenario("session-unreadable-rollout", []Cap{CapTranscriptWatch}, "missing",
		[]sessionStep{stepPrompt, stepWatchGiveUp},
		func(c *Cell, r *sessionResult) error {
			if !c.Supported {
				return hooksOnly(r)
			}
			if r.PullErr != nil {
				return r.PullErr
			}
			if r.WatchIssue != "missing" {
				return fmt.Errorf("watch issue %q, want missing", r.WatchIssue)
			}
			return nil
		}),
	sessionScenario("session-not-watched", []Cap{CapTranscriptWatch}, "missing",
		[]sessionStep{stepPrompt, stepWatchGiveUp, stepAutomationWait},
		func(c *Cell, r *sessionResult) error {
			if !c.Supported {
				return hooksOnly(r)
			}
			if r.PullErr != nil {
				return r.PullErr
			}
			if r.WaitStatus != "not_watched" || r.WaitReason != "missing" {
				return fmt.Errorf("session() ended %q (%q), want not_watched (missing)", r.WaitStatus, r.WaitReason)
			}
			return nil
		}),
}

// hooksOnly is the branch of an agent without the row's capability: its hooks
// drive the row, and nothing in this suite marks it. That does not say the
// session host has no watch for it: Antigravity's transcript is watched there
// (sessionhost's TestAgyWatch_MarksALostTranscript), which this suite does not
// run. A hook may also report a watch issue of its own:
// OpenCode's plugin does when its event stream is lost
// (TestOpenCodeLostStreamHoldsEveryLine).
func hooksOnly(r *sessionResult) error {
	if len(r.States) == 0 || r.States[0] != "working" {
		return fmt.Errorf("the prompt hook left the row %v", r.States)
	}
	if r.WatchColumn && r.WatchIssue != "" {
		return fmt.Errorf("a hook-driven row got watch issue %q", r.WatchIssue)
	}
	return nil
}

var migrated struct {
	once sync.Once
	path string
	err  error
}

// migratedDB is a workspace database migrated once for the whole run:
// every session cell starts from a copy, so the migrations (slow under
// -race) run once, not per cell.
func migratedDB(t *testing.T) string {
	t.Helper()
	migrated.once.Do(func() {
		migrated.path = filepath.Join(bins.dir, "migrated.db")
		d, err := db.Open(migrated.path)
		if err != nil {
			migrated.err = err
			return
		}
		// One file to copy: the WAL folded in.
		if _, err := d.Exec(`PRAGMA wal_checkpoint(TRUNCATE)`); err != nil {
			migrated.err = err
		}
		if err := d.Close(); err != nil && migrated.err == nil {
			migrated.err = err
		}
	})
	if migrated.err != nil {
		t.Fatalf("migrating the template database: %v", migrated.err)
	}
	return migrated.path
}

// codexPull is codex's pull signal (§3.5): a failed turn is read by
// `workbench session-probe`, the app's bridge for a session the session
// host does not watch (the rollout is rewritten first with its turn ending
// now, as codex appends it after the prompt); the give-up is the session
// host's own watch (sessionhost.CodexWatch over the workspace database, on a
// clock moved past the 30 s missing give-up); the automation wait reads the
// row the way session() does (automations.SessionWaitEnd).
func codexPull(t *testing.T, e *sessionEnv, step sessionStep, res *sessionResult) error {
	switch step {
	case stepFailure:
		return codexProbe(t, e)
	case stepWatchGiveUp:
		return codexWatchGiveUp(e)
	case stepAutomationWait:
		st, err := e.db.SessionEnds(e.row)
		if err != nil {
			return err
		}
		status, reason, ended := automations.SessionWaitEnd(st)
		if !ended {
			return fmt.Errorf("codex: session() is still waiting on a row %+v", st)
		}
		res.WaitStatus, res.WaitReason = status, reason
		return nil
	default:
		return fmt.Errorf("codex: no hook reports %q and no pull signal reads it", step)
	}
}

func codexProbe(t *testing.T, e *sessionEnv) error {
	writeCodexRollout(t, e.transcript, "rollout_failed")
	restampRollout(t, e.transcript, time.Now())
	return sessionProbe(e)
}

// sessionProbe runs `workbench session-probe` on the row.
func sessionProbe(e *sessionEnv) error {
	cmd := exec.Command(bins.watchtower, "workbench", "session-probe",
		"--workbench", strconv.FormatInt(e.workbench, 10), "--session", strconv.FormatInt(e.row, 10))
	cmd.Dir = e.folder
	cmd.Env = e.environ()
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("session-probe: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// codexWatchGiveUp runs the session host's watch on the row for 32 s of its
// clock, ticking every CodexWatchEvery: a rollout missing that long marks
// the row not watched. The store never sees a turn (there is no rollout).
func codexWatchGiveUp(e *sessionEnv) error {
	var turnErr error
	store := &sessionhost.DBWatchStore{DB: e.db, Record: func(*db.DB, db.CodexWatchRow, sessionfeed.Turn) error {
		turnErr = errors.New("codex: the watch recorded a turn from a missing rollout")
		return turnErr
	}}
	p, ok := sessionagent.PullerOf(string(agentkind.Codex))
	if !ok {
		return errors.New("codex: the adapter pulls nothing")
	}
	w := sessionhost.NewCodexWatch(e.row, string(agentkind.Codex), p, store, filepath.Join(e.home, ".codex"), func(string, ...any) {})
	now := time.Now()
	for range 16 {
		now = now.Add(sessionhost.CodexWatchEvery)
		if w.Tick(now) {
			return errors.New("codex: the watch ended on a live row")
		}
	}
	return turnErr
}

var rolloutStamp = regexp.MustCompile(`"timestamp":"[^"]*"`)

// restampRollout gives the rollout's lines consecutive times ending at end.
func restampRollout(t *testing.T, path string, end time.Time) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	n := len(rolloutStamp.FindAll(raw, -1))
	i := 0
	raw = rolloutStamp.ReplaceAllFunc(raw, func([]byte) []byte {
		at := end.Add(time.Duration(i-n+1) * time.Millisecond).UTC().Format("2006-01-02T15:04:05.000Z")
		i++
		return []byte(`"timestamp":"` + at + `"`)
	})
	writeFile(t, path, string(raw))
}

// TestTransportSuite_SessionCapsMatchAgentKind: the suite's session
// capability rows are the ones the consumers decide by: the session
// adapters' Caps (internal/sessionagent, shared with Swift and the phone
// through agent_capabilities.json).
func TestTransportSuite_SessionCapsMatchAgentKind(t *testing.T) {
	for _, a := range adapters {
		if a.Session == nil {
			continue
		}
		sa, ok := sessionagent.Of(a.Name)
		if !ok {
			t.Fatalf("%s has a session row but no session adapter", a.Name)
		}
		ak := sa.Caps()
		if a.Caps.PermissionWait != ak.PermissionWait || a.Caps.IdleSignal != ak.IdleSignal ||
			a.Caps.MidturnInput != ak.TakesLineWhileWorking() || a.Caps.FailureSignal != ak.FailureSignal ||
			a.Caps.InterruptSignal != ak.InterruptSignal || a.Caps.RegistryProbe != ak.RegistryProbe ||
			a.Caps.CompressedTranscript != ak.CompressedTranscript || a.Caps.SubagentFeed != ak.SubagentFeed ||
			a.Caps.SubagentTurns != slices.Contains(ak.StateEvents, "SubagentStart") ||
			a.Caps.PhoneInput != ak.PhoneInput || a.Caps.Analytics != ak.Analytics {
			t.Errorf("%s: suite caps %+v disagree with the session adapter %+v", a.Name, a.Caps, ak)
		}
	}
}

// The suite's session claims that no session capability names are
// pinned to the adapter's hook table. OwnerText has no table to read: its
// transcript cells hold it both ways (a title, or ErrNoTranscript).
func TestTransportSuite_SessionHookCapsMatchAdapter(t *testing.T) {
	for _, a := range adapters {
		if a.Session == nil {
			continue
		}
		sa, ok := sessionagent.Of(a.Name)
		if !ok {
			t.Fatalf("%s has a session row but no session adapter", a.Name)
		}
		events := map[string]bool{}
		for _, h := range sa.HookSpecs() {
			events[h.Event] = true
		}
		if len(events) == 0 { // its hooks live in a user-level file, not in a table
			for _, e := range sa.Caps().StateEvents {
				events[e] = true
			}
		}
		if got := events["SessionStart"]; a.Caps.SessionStart != got {
			t.Errorf("%s: suite SessionStart = %v, the adapter's hook table says %v", a.Name, a.Caps.SessionStart, got)
		}
		if events["SubagentStart"] != events["SubagentStop"] {
			t.Errorf("%s: the hook table has only one of SubagentStart and SubagentStop", a.Name)
		}
		if got := events["SubagentStart"] && events["SubagentStop"]; a.Caps.SubagentTurns != got {
			t.Errorf("%s: suite SubagentTurns = %v, the adapter's hook table says %v", a.Name, a.Caps.SubagentTurns, got)
		}
		// Every table names PostToolUse (OpenCode's for an answered
		// permission), so the fact here is the row's own tool call.
		if got := len(a.Session.events[stepTool]) > 0; a.Caps.ToolState != got {
			t.Errorf("%s: suite ToolState = %v, its session row reports a tool call: %v", a.Name, a.Caps.ToolState, got)
		}
	}
}
