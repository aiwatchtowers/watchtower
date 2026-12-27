package cmd

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/harness"
)

// hookModule is the registered harness module id.
func hookModule(t *testing.T, id string) harness.Harness {
	t.Helper()
	h, err := harness.Lookup(harness.ID(id))
	require.NoError(t, err)
	return h
}

// hookArgv is the argv after `watchtower workbench` a hook of module id runs
// for event (a harness.Hook* name), with workbench pid for a folder hook.
type hookArgv func(id, event string, pid int64) []string

// legacyHookArgv is the argv the previous release installed: the folder
// hooks of Claude Code name the workbench, the Codex launch hooks name the
// agent. Spelled out here, not read from the modules, so the test pins what
// the installs on disk carry.
func legacyHookArgv(id, event string, pid int64) []string {
	n := strconv.FormatInt(pid, 10)
	if id == "codex" {
		switch event {
		case "session-state":
			return []string{"session-state", "--agent", "codex"}
		case "ask-guard-stop":
			return []string{"ask-guard", "--agent", "codex", "--stop"}
		}
	}
	switch event {
	case "session-state":
		return []string{"session-state", "--workbench", n}
	case "ask-guard-stop":
		return []string{"ask-guard", "--workbench", n, "--stop"}
	case "permission-wait":
		return []string{"permission-wait", "--workbench", n}
	}
	panic("no legacy argv for " + id + " " + event)
}

// hookTranscript runs one hook step and appends what it did: stdout,
// stderr and the row's state and chat question afterwards.
type hookTranscript struct {
	t        *testing.T
	database *db.DB
	row      int64
	b        strings.Builder
}

func (h *hookTranscript) step(name, stdin string, argv []string) {
	h.t.Helper()
	rootCmd.SetIn(strings.NewReader(stdin))
	out, errOut, err := runWorkbench(h.t, argv...)
	rootCmd.SetIn(nil)
	require.NoError(h.t, err, "a hook always exits 0")
	state, question := "-", "-"
	if h.database != nil {
		state = storedAgentState(h.t, h.database, h.row)
		if q := storedChatQuestion(h.t, h.database, h.row); q != nil {
			question = q.Question
		}
	}
	fmt.Fprintf(&h.b, "step %s\nstdout: %q\nstderr: %q\nstate: %q\nquestion: %q\n\n", name, out, errOut, state, question)
}

// hookGoldenScenarios is the behaviour an install of the previous release
// sees: askguard stop, session state and permission wait for both modules.
// Each returns its transcript.
func hookGoldenScenarios(argv hookArgv) map[string]func(t *testing.T) string {
	return map[string]func(t *testing.T) string{
		"claude_session_state": func(t *testing.T) string {
			database, pid, row := briefSessionFixture(t)
			t.Setenv(terminalSessionEnv, strconv.FormatInt(row, 10))
			stepClock(t)
			h := &hookTranscript{t: t, database: database, row: row}
			for _, s := range []struct{ event, notification string }{
				{"UserPromptSubmit", ""}, {"Notification", "permission_prompt"}, {"PostToolUse", ""},
				{"Notification", "idle_prompt"}, {"SessionEnd", ""},
			} {
				h.step(s.event+"/"+s.notification, statePayload(s.event, briefLaunchID, s.notification),
					argv("claude", "session-state", pid))
			}
			h.step("empty stdin", "", argv("claude", "session-state", pid))
			return h.b.String()
		},
		"claude_ask_guard_stop": func(t *testing.T) string {
			database, pid, row := stopGuardFixture(t)
			h := &hookTranscript{t: t, database: database, row: row}
			useAskGuardGen(t, &stubAskGuardGen{reply: e1Verdict})
			h.step("E2 away", guardPayload(e1Message, false), argv("claude", "ask-guard-stop", pid))
			setOwnerPresence(t, database, row, time.Now())
			h.step("E1 present", guardPayload(e1Message, false), argv("claude", "ask-guard-stop", pid))
			useAskGuardGen(t, &stubAskGuardGen{reply: verdictJSON("full")})
			h.step("E5 full", guardPayload("review it", false), argv("claude", "ask-guard-stop", pid))
			h.step("continued turn", guardPayload("review it", true), argv("claude", "ask-guard-stop", pid))
			return h.b.String()
		},
		"claude_permission_wait": func(t *testing.T) string {
			unsetTerminalEnv(t)
			h := &hookTranscript{t: t}
			h.step("no terminal env", `{"hook_event_name":"PermissionRequest"}`, argv("claude", "permission-wait", 7))
			return h.b.String()
		},
		"codex_session_state": func(t *testing.T) string {
			database, pid, row := codexRowFixture(t, codexTUISession)
			stepClock(t)
			h := &hookTranscript{t: t, database: database, row: row}
			for _, name := range []string{"user_prompt_submit", "permission_request", "post_tool_use", "interrupt"} {
				h.step(name, string(codexHookFixture(t, name)), argv("codex", "session-state", pid))
			}
			return h.b.String()
		},
		"codex_ask_guard_stop": func(t *testing.T) string {
			database, pid, row := codexRowFixture(t, codexTUISession)
			h := &hookTranscript{t: t, database: database, row: row}
			useAskGuardGen(t, &stubAskGuardGen{reply: e1Verdict})
			stop := codexPayload(t, "stop", map[string]any{"last_assistant_message": e1Message})
			h.step("away", stop, argv("codex", "ask-guard-stop", pid))
			setOwnerPresence(t, database, row, time.Now())
			h.step("present", stop, argv("codex", "ask-guard-stop", pid))
			return h.b.String()
		},
	}
}

// checkHookGolden compares got with testdata/hook_legacy/<name>.golden; the
// goldens were captured from the release before the generic hook command.
func checkHookGolden(t *testing.T, name, got string) {
	t.Helper()
	path := filepath.Join("testdata", "hook_legacy", name+".golden")
	if *updateSessionReportGolden {
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
		require.NoError(t, os.WriteFile(path, []byte(got), 0o600))
		return
	}
	want, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, string(want), got)
}

// TestHookLegacyCommandAliases: every command an older install runs still
// does what it did, byte for byte.
func TestHookLegacyCommandAliases(t *testing.T) {
	for name, run := range hookGoldenScenarios(legacyHookArgv) {
		t.Run(name, func(t *testing.T) { checkHookGolden(t, name, run(t)) })
	}
	t.Run("unsupported agent", func(t *testing.T) {
		h := &hookTranscript{t: t}
		unsetTerminalEnv(t)
		h.step("session-state --agent bogus", "{}", []string{"session-state", "--agent", "bogus"})
		h.step("ask-guard --agent claude", "{}", []string{"ask-guard", "--agent", "claude", "--stop"})
		h.step("brief --agent codex --workbench", "{}", []string{"brief", "--agent", "codex", "--workbench", "3"})
		checkHookGolden(t, "unsupported_agent", h.b.String())
	})
}

// newHookArgv is the generic command's argv: `hook --agent <id> <event>`,
// with --workbench for an agent whose hooks are installed into the folder.
func newHookArgv(id, event string, pid int64) []string {
	argv := []string{"hook", "--agent", id, event}
	if id == "claude" {
		argv = append(argv, "--workbench", strconv.FormatInt(pid, 10))
	}
	return argv
}

// defaultAgentHookArgv is newHookArgv with an empty --agent for Claude
// Code, the default agent (P1) of a config that names none.
func defaultAgentHookArgv(id, event string, pid int64) []string {
	argv := newHookArgv(id, event, pid)
	if id == "claude" {
		argv[2] = ""
	}
	return argv
}

// TestHookNewArgv: `workbench hook --agent <id> <event>` does exactly what
// the command line it replaces did (the same goldens), for a named agent
// and for an empty --agent that resolves to the default.
func TestHookNewArgv(t *testing.T) {
	for name, run := range hookGoldenScenarios(newHookArgv) {
		t.Run(name, func(t *testing.T) { checkHookGolden(t, name, run(t)) })
	}
	for name, run := range hookGoldenScenarios(defaultAgentHookArgv) {
		if !strings.HasPrefix(name, "claude_") {
			continue
		}
		t.Run("default agent/"+name, func(t *testing.T) { checkHookGolden(t, name, run(t)) })
	}
}

// TestHookUnknownAgent: an id no module registers, an unknown event and a
// launch-hook agent given --workbench each exit 0 with exactly one stderr
// line, nothing on stdout, and leave the row as it was.
func TestHookUnknownAgent(t *testing.T) {
	database, pid, row := briefSessionFixture(t)
	t.Setenv(terminalSessionEnv, strconv.FormatInt(row, 10))
	n := strconv.FormatInt(pid, 10)
	before := storedAgentState(t, database, row)
	for _, c := range []struct {
		name string
		argv []string
		want string
	}{
		{"unknown agent", []string{"hook", "--agent", "bogus", "session-state", "--workbench", n}, `unknown agent "bogus"`},
		{"unknown event", []string{"hook", "--agent", "claude", "no-such-hook", "--workbench", n}, `unknown event "no-such-hook"`},
		{"no event", []string{"hook", "--agent", "claude", "--workbench", n}, `unknown event ""`},
		{"launch hooks with --workbench", []string{"hook", "--agent", "codex", "session-state", "--workbench", n},
			"codex hooks find their row through " + terminalSessionEnv},
		{"whitespace agent is unknown, not the default", []string{"hook", "--agent", " ", "session-state", "--workbench", n},
			`unknown agent " "`},
		{"unknown flag", []string{"hook", "--agnt", "codex", "session-state", "--workbench", n}, "unknown flag: --agnt"},
		{"trailing --agent without a value", []string{"hook", "session-state", "--workbench", n, "--agent"},
			"flag needs an argument"},
		{"folder-only event for a launch-hook agent", []string{"hook", "--agent", "codex", "outside-touch"},
			"codex hooks have no outside-touch event"},
		{"permission wait for an agent that cannot hold one", []string{"hook", "--agent", "codex", "permission-wait"},
			"codex cannot hold a permission prompt"},
	} {
		t.Run(c.name, func(t *testing.T) {
			rootCmd.SetIn(failOnRead{t})
			out, errOut, err := runWorkbench(t, c.argv...)
			rootCmd.SetIn(nil)
			require.NoError(t, err, "a hook always exits 0")
			assert.Empty(t, out)
			assert.Equal(t, 1, strings.Count(errOut, "\n"), "exactly one line: %q", errOut)
			assert.True(t, strings.HasPrefix(errOut, "watchtower: workbench hook skipped: "), errOut)
			assert.Contains(t, errOut, c.want)
			assert.Equal(t, before, storedAgentState(t, database, row), "the row is untouched")
		})
	}
}

// failOnRead is a hook's stdin that fails the test when read: a refused
// hook never reads (so never blocks on) its input.
type failOnRead struct{ t *testing.T }

func (r failOnRead) Read([]byte) (int, error) {
	r.t.Error("the refused hook read stdin")
	return 0, io.EOF
}

// The watchman guard's alias command resolves its module through the cobra
// command, both forms: the folder line (`--workbench N`, Claude) and the
// launch line (`--agent codex`). An armed session's push to main is denied
// either way.
func TestHookWatchmanGuardAliasCommand(t *testing.T) {
	wb := agentsFixture(t)
	id, folder := armSession(t, wb, "claude", nil, false)
	t.Setenv(terminalSessionEnv, strconv.FormatInt(id, 10))
	var path string
	d := openAgentsTestMain(t, &path)
	require.NoError(t, d.UpsertWatchmanArming(db.WatchmanArming{Scope: "session", RefID: id, ArmedAt: time.Now(), ArmedBy: "cli"}))
	input := guardInput(t, "Bash", map[string]any{"command": "git push origin main"}, folder)
	for _, argv := range [][]string{
		{"watchman-guard", "--workbench", strconv.FormatInt(wb, 10)},
		{"watchman-guard", "--agent", "codex"},
	} {
		t.Run(strings.Join(argv, " "), func(t *testing.T) {
			rootCmd.SetIn(strings.NewReader(input))
			out, _, err := runWorkbench(t, argv...)
			rootCmd.SetIn(nil)
			require.NoError(t, err, "a hook always exits 0")
			assert.NotEmpty(t, guardDenial(t, out), "the push to main is denied")
		})
	}
	t.Run("watchman-guard --agent claude is refused", func(t *testing.T) {
		rootCmd.SetIn(failOnRead{t})
		out, errOut, err := runWorkbench(t, "watchman-guard", "--agent", "claude")
		rootCmd.SetIn(nil)
		require.NoError(t, err)
		assert.Empty(t, out)
		assert.Contains(t, errOut, "watchtower: watchman guard skipped: unsupported --agent \"claude\" (only codex)")
	})
}

// TestHookLegacyFormsResolve: every line a module declares in
// LegacyHookCommands finds that module through its command name, the way
// the alias commands resolve it.
func TestHookLegacyFormsResolve(t *testing.T) {
	for _, h := range harness.With[harness.SessionAgent]() {
		sa, _ := harness.As[harness.SessionAgent](h)
		for _, l := range sa.LegacyHookCommands() {
			f := strings.Fields(l.Command)
			require.GreaterOrEqual(t, len(f), 4, l.Command)
			byAgent, byWorkbench := legacyHookForms(f[1])
			switch f[2] {
			case "--agent":
				assert.Equal(t, h.ID(), byAgent[f[3]].ID(), l.Command)
			case "--workbench":
				require.NotNil(t, byWorkbench, l.Command)
				assert.Equal(t, h.ID(), byWorkbench.ID(), l.Command)
			default:
				t.Errorf("%q names neither --agent nor --workbench", l.Command)
			}
			assert.Contains(t, hookHandlers, l.Event, l.Command)
		}
	}
}

// codexStateEvents are the Codex events `session-state --agent codex`
// records (spec 2026-10-12 §6.3), as the hook gated on before the gate read
// the module's declared StateEvents (launchStateEvent).
var codexStateEvents = map[string]bool{
	"UserPromptSubmit": true, "PermissionRequest": true, "PostToolUse": true,
	"SubagentStart": true, "SubagentStop": true, "Interrupt": true,
}

// The launch-hook state gate reads the module's StateEvents and records
// exactly the events the Codex list did.
func TestLaunchStateEventKeepsTheCodexSet(t *testing.T) {
	h := hookModule(t, "codex")
	events := []string{"Notification", "StopFailure", "SessionEnd", "PreToolUse", "PostToolUseFailure", ""}
	events = append(events, h.Caps().Session.StateEvents...)
	for ev := range codexStateEvents {
		events = append(events, ev)
	}
	for _, ev := range events {
		assert.Equal(t, codexStateEvents[ev], launchStateEvent(h, ev), "event %q", ev)
	}
}
