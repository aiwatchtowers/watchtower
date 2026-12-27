package claude

import (
	"context"
	"database/sql"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/agentlog"
	"watchtower/internal/db"
	"watchtower/internal/harness"
	"watchtower/internal/sessionagent"
)

// startProc answers every pid as alive, started at the registry fixture's
// procStart.
type startProc struct{ start string }

func (startProc) Exists(int) bool             { return true }
func (p startProc) Start(int) (string, error) { return p.start, nil }

func homeEnv(home string) harness.Env {
	return harness.Env{Overrides: map[harness.ID]harness.Override{ID: {Home: func() string { return home }}}}
}

// The module's SessionAgent facet answers what the session adapter does.
func TestModule_SessionAgentFacetIsTheAdapter(t *testing.T) {
	m, a := module{}, adapter{}
	assert.NotNil(t, m.Setup())
	assert.Equal(t, a.ComposerNewline(), m.ComposerNewline())
	assert.True(t, m.ComposerExactBackspace())
	assert.Equal(t, "claude_not_found", m.NotFoundReason())
	assert.Contains(t, m.NotFoundMessage(), "login-shell PATH")
	assert.False(t, m.StoresTranscriptPath())
	ev, err := m.Normalize([]byte(`{"hook_event_name":"Stop","session_id":"s"}`))
	require.NoError(t, err)
	assert.Equal(t, "Stop", ev.Event)
	_, err = m.Normalize(nil)
	assert.ErrorIs(t, err, io.EOF)
}

func TestAdapter_HookSpecsIsACopy(t *testing.T) {
	a := adapter{}.HookSpecs()
	require.NotEmpty(t, a)
	a[0].Event = "changed"
	assert.NotEqual(t, "changed", HookSpecs()[0].Event)
}

func TestAdapter_StaticAnswers(t *testing.T) {
	a := adapter{}
	assert.Nil(t, a.NewProgramStatus())
	p, ok := a.Watch()
	assert.Nil(t, p)
	assert.False(t, ok)
	assert.Equal(t, "claude_code", a.WireAgent())
	assert.Equal(t, "/h/.claude", a.Home(homeEnv("/h/.claude")))
}

func TestAdapter_LaunchCommand(t *testing.T) {
	a := adapter{}
	id := "00000000-0000-4000-8000-000000000001"
	assert.Equal(t, "exec claude --resume "+id, a.LaunchCommand(sessionagent.Start{SessionID: id, Resume: true}).Command)
	assert.Equal(t, "exec claude --session-id "+id, a.LaunchCommand(sessionagent.Start{SessionID: id}).Command)
	prompt := "-starts with a dash"
	lc := a.LaunchCommand(sessionagent.Start{SessionID: id, Prompt: &prompt})
	assert.True(t, lc.Runs)
	assert.Contains(t, lc.Command, "env -u "+sessionagent.FirstPromptEnv+" claude --session-id "+id)
	require.NotNil(t, lc.Prompt)
	assert.Equal(t, " "+prompt, *lc.Prompt, "a leading dash is never read as a flag")
	plain := "hello"
	assert.Equal(t, plain, *a.LaunchCommand(sessionagent.Start{SessionID: id, Prompt: &plain}).Prompt)
}

func TestAdapter_Probe(t *testing.T) {
	a := adapter{}
	_, _, err := a.Probe(sessionagent.Row{SessionID: busyID}, startProc{}, time.Now())
	assert.ErrorContains(t, err, "claude config dir unknown")

	home := writeRegistry(t)
	alive := startProc{start: "Thu Jan  1 00:00:00 2026"}
	out, raw, err := a.Probe(sessionagent.Row{Home: home, SessionID: busyID}, alive, time.Now())
	require.NoError(t, err)
	assert.Equal(t, sessionagent.ProbeBusy, out)
	assert.Equal(t, "busy", raw)

	out, _, err = a.Probe(sessionagent.Row{Home: home, SessionID: busyID}, pidProc{}, time.Now())
	require.NoError(t, err)
	assert.Equal(t, sessionagent.ProbeGone, out, "a dead pid is gone")

	out, _, err = a.Probe(sessionagent.Row{Home: home, SessionID: "00000000-0000-4000-8000-000000000999"}, alive, time.Now())
	require.NoError(t, err)
	assert.Equal(t, sessionagent.ProbeGone, out, "no registry entry is gone")
}

func TestAdapter_TranscriptAndSessionModel(t *testing.T) {
	home := t.TempDir()
	folder := t.TempDir()
	id := "00000000-0000-4000-8000-0000000000aa"
	dir := filepath.Join(home, "projects", agentlog.Slug(folder))
	require.NoError(t, os.MkdirAll(dir, 0o755))
	path := filepath.Join(dir, id+".jsonl")
	lines := `{"type":"user","uuid":"u1","timestamp":"2026-01-01T00:00:00Z","message":{"role":"user","content":"owner words"}}` + "\n" +
		`{"type":"assistant","uuid":"a1","timestamp":"2026-01-01T00:00:01Z","message":{"role":"assistant","model":"claude-opus-test","content":[{"type":"text","text":"ok"}]}}` + "\n"
	require.NoError(t, os.WriteFile(path, []byte(lines), 0o600))

	tr := adapter{}.Transcript(sessionagent.Row{Home: home, SessionID: id})
	text, err := tr.OwnerText(100)
	require.NoError(t, err)
	assert.Contains(t, text, "owner words")
	got, ok := tr.ImportFile()
	assert.True(t, ok)
	resolved, err := filepath.EvalSymlinks(path)
	require.NoError(t, err)
	assert.Equal(t, resolved, got)
	child, ok, err := tr.ChildImportFile("x", nil)
	assert.Empty(t, child)
	assert.False(t, ok)
	assert.NoError(t, err)
	rc, compressed, err := tr.Open(path)
	require.NoError(t, err)
	assert.False(t, compressed)
	require.NoError(t, rc.Close())
	_, _, err = tr.Open(filepath.Join(home, "missing.jsonl"))
	assert.Error(t, err)

	missing := adapter{}.Transcript(sessionagent.Row{Home: home, SessionID: "00000000-0000-4000-8000-0000000000bb"})
	_, err = missing.OwnerText(10)
	assert.Error(t, err)
	_, ok = missing.ImportFile()
	assert.False(t, ok)

	sess := &db.TerminalSession{FolderPath: folder, AgentSessionID: sql.NullString{String: id, Valid: true}}
	model, err := adapter{}.SessionModel(context.Background(), nil, sess, homeEnv(home))
	require.NoError(t, err)
	assert.Equal(t, "claude-opus-test", model)

	bad := &db.TerminalSession{FolderPath: folder, AgentSessionID: sql.NullString{String: "../x", Valid: true}}
	_, err = adapter{}.SessionModel(context.Background(), nil, bad, homeEnv(home))
	assert.ErrorContains(t, err, "invalid main conversation id")

	none := &db.TerminalSession{FolderPath: folder, AgentSessionID: sql.NullString{String: "00000000-0000-4000-8000-0000000000cc", Valid: true}}
	model, err = adapter{}.SessionModel(context.Background(), nil, none, homeEnv(home))
	require.NoError(t, err)
	assert.Empty(t, model, "no transcript is no model")
}

func TestAdapter_ConversationsUseTheClaudeHome(t *testing.T) {
	d, err := db.Open(filepath.Join(t.TempDir(), "wt.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = d.Close() })
	// A row with no ledger has no conversations; the call reaches the feed
	// with the module's id and home.
	convs, err := adapter{}.Conversations(context.Background(), d, 1, t.TempDir(), "", homeEnv(t.TempDir()))
	require.NoError(t, err)
	assert.Empty(t, convs)
	convs, err = adapter{}.AllConversations(context.Background(), d, 1, t.TempDir(), "", homeEnv(t.TempDir()))
	require.NoError(t, err)
	assert.Empty(t, convs)
}

func TestAdapter_Binary(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "claude")
	require.NoError(t, os.WriteFile(bin, []byte("#!/bin/sh\n"), 0o755))
	e := harness.Env{Overrides: map[harness.ID]harness.Override{ID: {Binary: func() (string, error) { return bin, nil }}}}
	p, bare := adapter{}.Binary(e)
	assert.Equal(t, bin, p)
	assert.Equal(t, "claude", bare)
}

func TestTokens_SplitsCacheWrites(t *testing.T) {
	got := Tokens(10, 20, 30, 10, 20, 5)
	assert.Equal(t, int64(10), got.Input)
	assert.Equal(t, int64(20), got.CacheRead)
	assert.Equal(t, int64(5), got.Output)
	assert.Equal(t, int64(30), got.CacheWrite5m+got.CacheWrite1h)
}

func TestUsageCommand_ConfiguredFileWins(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "claude")
	require.NoError(t, os.WriteFile(bin, []byte("#!/bin/sh\n"), 0o755))
	got, env := UsageCommand(context.Background(), bin)
	assert.Equal(t, bin, got)
	assert.NotEmpty(t, env)
}

// #3700: exactly the two calls whose dialog Claude Code draws itself, on
// every tool event of theirs; no other tool of the same server.
func TestNormalize_DrawsDialog(t *testing.T) {
	for tool, want := range map[string]bool{
		"mcp__computer-use__request_access":       true,
		"mcp__computer-use__request_full_control": true,
		"mcp__computer-use__release_full_control": false,
		"mcp__computer-use__screenshot":           false,
		"request_access":                          false,
		"Bash":                                    false,
	} {
		for _, event := range []string{"PreToolUse", "PostToolUse", "PostToolUseFailure"} {
			ev, err := module{}.Normalize([]byte(`{"hook_event_name":"` + event + `","session_id":"s","tool_use_id":"toolu_D","tool_name":"` + tool + `"}`))
			require.NoError(t, err)
			assert.Equal(t, want, ev.DrawsDialog, "%s of %s", event, tool)
			assert.Equal(t, want && event == "PreToolUse", ev.OpensTerminalDialog(), "%s of %s", event, tool)
			assert.Equal(t, want && event != "PreToolUse", ev.EndsTerminalDialog(), "%s of %s", event, tool)
		}
	}
	ev, err := module{}.Normalize([]byte(`{"hook_event_name":"PreToolUse","session_id":"s","tool_name":"mcp__computer-use__request_access"}`))
	require.NoError(t, err)
	assert.False(t, ev.OpensTerminalDialog(), "a call with no id opens nothing")
}
