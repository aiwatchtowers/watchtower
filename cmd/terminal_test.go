package cmd

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/digest"
)

const terminalTestSessionUUID = "3f2a1b4c-0000-4000-8000-0000000000aa"

func stubTerminalTitleGenerator(t *testing.T, gen digest.Generator) {
	t.Helper()
	old := terminalTitleGeneratorFactory
	t.Cleanup(func() { terminalTitleGeneratorFactory = old })
	terminalTitleGeneratorFactory = func(*config.Config) digest.Generator { return gen }
}

// seedTerminalSession inserts a claude session row and, when transcript is
// non-empty, a transcript under a temp claude dir wired into the seam.
func seedTerminalSession(t *testing.T, titleSource, kind, transcript string) int64 {
	t.Helper()
	d, err := db.Open(filepath.Join(os.Getenv("HOME"), ".local", "share", "watchtower", "test-ws", "watchtower.db"))
	require.NoError(t, err)
	defer d.Close()
	var sid any
	if kind == "claude" {
		sid = terminalTestSessionUUID
	}
	res, err := d.Exec(`INSERT INTO terminal_sessions (kind, title, title_source, folder_path, claude_session_id)
		VALUES (?, 'Session', ?, '/tmp/acme', ?)`, kind, titleSource, sid)
	require.NoError(t, err)
	id, err := res.LastInsertId()
	require.NoError(t, err)

	claudeDir := t.TempDir()
	old := terminalClaudeDir
	t.Cleanup(func() { terminalClaudeDir = old })
	terminalClaudeDir = func() string { return claudeDir }
	if transcript != "" {
		sub := filepath.Join(claudeDir, "projects", "-tmp-acme")
		require.NoError(t, os.MkdirAll(sub, 0o700))
		require.NoError(t, os.WriteFile(filepath.Join(sub, terminalTestSessionUUID+".jsonl"), []byte(transcript), 0o600))
	}
	return id
}

func runTerminalTitleCmd(t *testing.T, id int64) (map[string]any, error) {
	t.Helper()
	var buf bytes.Buffer
	terminalTitleCmd.SetOut(&buf)
	t.Cleanup(func() { terminalTitleCmd.SetOut(nil) })
	if err := terminalTitleCmd.RunE(terminalTitleCmd, []string{strconv.FormatInt(id, 10)}); err != nil {
		return nil, err
	}
	var out map[string]any
	require.NoError(t, json.Unmarshal(buf.Bytes(), &out))
	return out, nil
}

const terminalOwnerLine = `{"type":"user","message":{"role":"user","content":"fix the login redirect"}}`

func TestTerminalTitle_NoOwnerMessageMakesNoCall(t *testing.T) {
	defer setupWatchTestEnv(t)()
	gen := &chatTitleMockGen{reply: "x"}
	stubTerminalTitleGenerator(t, gen)
	for name, transcript := range map[string]string{
		"no transcript file": "",
		"no owner message":   `{"type":"mode","mode":"default"}`,
	} {
		id := seedTerminalSession(t, "auto", "claude", transcript)
		out, err := runTerminalTitleCmd(t, id)
		require.NoError(t, err, name)
		assert.Equal(t, "", out["title"], name)
		assert.Equal(t, false, out["written"], name)
	}
	assert.Zero(t, gen.calls)
}

func TestTerminalTitle_OwnerTitleIsNeverTouched(t *testing.T) {
	defer setupWatchTestEnv(t)()
	gen := &chatTitleMockGen{reply: "AI title"}
	stubTerminalTitleGenerator(t, gen)
	id := seedTerminalSession(t, "user", "claude", terminalOwnerLine)

	out, err := runTerminalTitleCmd(t, id)
	require.NoError(t, err)
	assert.Equal(t, "Session", out["title"])
	assert.Equal(t, false, out["written"])
	assert.Zero(t, gen.calls)
}

func TestTerminalTitle_ShellSessionIsLeftAlone(t *testing.T) {
	defer setupWatchTestEnv(t)()
	gen := &chatTitleMockGen{reply: "AI title"}
	stubTerminalTitleGenerator(t, gen)
	id := seedTerminalSession(t, "auto", "shell", "")

	out, err := runTerminalTitleCmd(t, id)
	require.NoError(t, err)
	assert.Equal(t, false, out["written"])
	assert.Zero(t, gen.calls)
}

// A session bound to a target is named after it (board #2464): no AI call,
// and the target's name stays.
func TestTerminalTitle_TargetBoundSessionIsLeftAlone(t *testing.T) {
	defer setupWatchTestEnv(t)()
	gen := &chatTitleMockGen{reply: "AI title"}
	stubTerminalTitleGenerator(t, gen)
	id := seedTerminalSession(t, "auto", "claude", terminalOwnerLine)
	d, err := db.Open(filepath.Join(os.Getenv("HOME"), ".local", "share", "watchtower", "test-ws", "watchtower.db"))
	require.NoError(t, err)
	target, err := d.CreateTarget(db.Target{Text: "Fix login", Level: "day", Status: "todo",
		Priority: "medium", Ownership: "mine", SourceType: "manual"})
	require.NoError(t, err)
	_, err = d.Exec(`UPDATE terminal_sessions SET target_id = ? WHERE id = ?`, target, id)
	require.NoError(t, err)
	require.NoError(t, d.Close())

	out, err := runTerminalTitleCmd(t, id)
	require.NoError(t, err)
	assert.Equal(t, false, out["written"])
	assert.Zero(t, gen.calls)
}

// bindingTitleGen binds the session to a target while its title call runs:
// the race between `terminal title` and set_session_target.
type bindingTitleGen struct {
	bind  func()
	calls int
}

func (g *bindingTitleGen) Generate(context.Context, string, string, string) (string, *digest.Usage, string, error) {
	g.calls++
	g.bind()
	return "AI title", &digest.Usage{}, "", nil
}

// A binding that lands during the AI title's LLM call wins (board #2464):
// the AI title is not written and the target's name stays.
func TestTerminalTitle_BindingDuringTheCallWins(t *testing.T) {
	defer setupWatchTestEnv(t)()
	id := seedTerminalSession(t, "auto", "claude", terminalOwnerLine)
	d, err := db.Open(filepath.Join(os.Getenv("HOME"), ".local", "share", "watchtower", "test-ws", "watchtower.db"))
	require.NoError(t, err)
	defer d.Close()
	_, err = d.Exec(`UPDATE terminal_sessions SET title = 'New session · 22:38' WHERE id = ?`, id)
	require.NoError(t, err)
	target, err := d.CreateTarget(db.Target{Text: "Fix login", Level: "day", Status: "todo",
		Priority: "medium", Ownership: "mine", SourceType: "manual"})
	require.NoError(t, err)
	gen := &bindingTitleGen{bind: func() {
		require.NoError(t, d.SetSessionTarget(id, sql.NullInt64{Int64: target, Valid: true}))
	}}
	stubTerminalTitleGenerator(t, gen)

	out, err := runTerminalTitleCmd(t, id)
	require.NoError(t, err)
	assert.Equal(t, 1, gen.calls)
	assert.Equal(t, false, out["written"])
	s, err := d.GetTerminalSession(id)
	require.NoError(t, err)
	assert.Equal(t, "Fix login", s.Title)
	assert.Equal(t, "auto", s.TitleSource)
}

func TestTerminalTitle_WritesAITitle(t *testing.T) {
	defer setupWatchTestEnv(t)()
	gen := &chatTitleMockGen{reply: "\"Fix login redirect.\"\n"}
	stubTerminalTitleGenerator(t, gen)
	id := seedTerminalSession(t, "auto", "claude", terminalOwnerLine)

	out, err := runTerminalTitleCmd(t, id)
	require.NoError(t, err)
	assert.Equal(t, "Fix login redirect", out["title"])
	assert.Equal(t, true, out["written"])
	assert.Equal(t, "terminal.title", gen.source)
	assert.Equal(t, "fix the login redirect", gen.lastMsg)

	d, err := db.Open(filepath.Join(os.Getenv("HOME"), ".local", "share", "watchtower", "test-ws", "watchtower.db"))
	require.NoError(t, err)
	defer d.Close()
	s, err := d.GetTerminalSession(id)
	require.NoError(t, err)
	assert.Equal(t, "Fix login redirect", s.Title)
	assert.Equal(t, "ai", s.TitleSource)
}

// A reply to the owner's message ("I cannot see the image: …") is not a
// name: the row keeps its title and the call fails, so the Desktop counts a
// failed attempt and may try again.
func TestTerminalTitle_ReplyInsteadOfNameIsNotWritten(t *testing.T) {
	defer setupWatchTestEnv(t)()
	gen := &chatTitleMockGen{reply: "I cannot see the image: the message only has a placeholder, please paste it again"}
	stubTerminalTitleGenerator(t, gen)
	id := seedTerminalSession(t, "auto", "claude", `{"type":"user","message":{"role":"user","content":"what does this mean? [Image #1]"}}`)

	_, err := runTerminalTitleCmd(t, id)
	require.ErrorContains(t, err, "answered instead of naming")

	d, err := db.Open(filepath.Join(os.Getenv("HOME"), ".local", "share", "watchtower", "test-ws", "watchtower.db"))
	require.NoError(t, err)
	defer d.Close()
	s, err := d.GetTerminalSession(id)
	require.NoError(t, err)
	assert.Equal(t, "Session", s.Title)
	assert.Equal(t, "auto", s.TitleSource)
}

// The guard counts the words of the line the title is taken from: 8 pass,
// 9 are refused, and markdown or a "Title:" prefix count for nothing.
func TestTerminalTitle_WordLimitUsesTheTitleLine(t *testing.T) {
	defer setupWatchTestEnv(t)()
	for reply, ok := range map[string]bool{
		"one two three four five six seven eight":           true,
		"Title: one two three four five six seven eight":    true,
		"# one two three four five six seven eight":         true,
		"one two three four five six seven eight nine":      false,
		"---\none two three four five six seven eight nine": false,
	} {
		gen := &chatTitleMockGen{reply: reply}
		stubTerminalTitleGenerator(t, gen)
		id := seedTerminalSession(t, "auto", "claude", terminalOwnerLine)
		_, err := runTerminalTitleCmd(t, id)
		if ok {
			assert.NoError(t, err, reply)
		} else {
			assert.ErrorContains(t, err, "answered instead of naming", reply)
		}
	}
}

func TestTerminalTitle_PromptForbidsAnsweringTheMessages(t *testing.T) {
	defer setupWatchTestEnv(t)()
	gen := &chatTitleMockGen{reply: "Fix login redirect"}
	stubTerminalTitleGenerator(t, gen)
	id := seedTerminalSession(t, "auto", "claude", terminalOwnerLine)

	_, err := runTerminalTitleCmd(t, id)
	require.NoError(t, err)
	assert.Contains(t, gen.system, "never answer them")
	assert.Contains(t, gen.system, "[Image #N]")
}

func TestTerminalTitle_IgnoresAStoredProjectBoardLanguage(t *testing.T) {
	defer setupWatchTestEnv(t)()
	gen := &chatTitleMockGen{reply: "Fix the login redirect"}
	stubTerminalTitleGenerator(t, gen)
	id := seedTerminalSession(t, "auto", "claude", terminalOwnerLine)

	d, err := db.Open(filepath.Join(os.Getenv("HOME"), ".local", "share", "watchtower", "test-ws", "watchtower.db"))
	require.NoError(t, err)
	defer d.Close()
	pid, err := d.CreateWorkbench("acme", t.TempDir())
	require.NoError(t, err)
	// A value stored before board item #153 retired the override.
	_, err = d.Exec(`UPDATE projects SET board_language = 'Russian' WHERE id = ?`, pid)
	require.NoError(t, err)
	_, err = d.Exec(`UPDATE terminal_sessions SET project_id = ? WHERE id = ?`, pid, id)
	require.NoError(t, err)

	_, err = runTerminalTitleCmd(t, id)
	require.NoError(t, err)
	assert.NotContains(t, gen.system, "Write the name in", "the title follows the owner's language")
}

func TestTerminalTitle_UnknownIDFails(t *testing.T) {
	defer setupWatchTestEnv(t)()
	stubTerminalTitleGenerator(t, &chatTitleMockGen{})
	_, err := runTerminalTitleCmd(t, 9999)
	require.Error(t, err)
}

func TestTerminalTitle_UnknownClaudeDirIsAnError(t *testing.T) {
	defer setupWatchTestEnv(t)()
	gen := &chatTitleMockGen{reply: "x"}
	stubTerminalTitleGenerator(t, gen)
	id := seedTerminalSession(t, "auto", "claude", terminalOwnerLine)
	terminalClaudeDir = func() string { return "" }

	_, err := runTerminalTitleCmd(t, id)
	require.Error(t, err)
	assert.Zero(t, gen.calls)
}

const terminalTestCodexUUID = "01a10000-0000-7000-8000-000000000101"

// seedCodexTerminalSession inserts a codex session row and, when rollout is
// non-nil, its rollout file. With storePath the file lives outside the temp
// CODEX_HOME wired into the seam and only the row's stored path finds it;
// without it only the CODEX_HOME glob does.
func seedCodexTerminalSession(t *testing.T, rollout []byte, storePath bool) int64 {
	t.Helper()
	d, err := db.Open(filepath.Join(os.Getenv("HOME"), ".local", "share", "watchtower", "test-ws", "watchtower.db"))
	require.NoError(t, err)
	defer d.Close()

	codexHome := t.TempDir()
	old := terminalCodexHome
	t.Cleanup(func() { terminalCodexHome = old })
	terminalCodexHome = func() string { return codexHome }
	var stored any
	if rollout != nil {
		base := codexHome
		if storePath {
			base = t.TempDir()
		}
		dir := filepath.Join(base, "sessions", "2026", "10", "12")
		require.NoError(t, os.MkdirAll(dir, 0o700))
		path := filepath.Join(dir, "rollout-2026-10-12T12-57-00-"+terminalTestCodexUUID+".jsonl")
		require.NoError(t, os.WriteFile(path, rollout, 0o600))
		if storePath {
			stored = path
		}
	}
	res, err := d.Exec(`INSERT INTO terminal_sessions (kind, title, title_source, folder_path, claude_session_id, agent_transcript_path)
		VALUES ('codex', 'Session', 'auto', '/tmp/acme', ?, ?)`, terminalTestCodexUUID, stored)
	require.NoError(t, err)
	id, err := res.LastInsertId()
	require.NoError(t, err)
	return id
}

func codexFixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "internal", "terminal", "testdata", "codex", name))
	require.NoError(t, err)
	return b
}

func TestTerminalTitle_CodexRowUsesRollout(t *testing.T) {
	// zstd_header.jsonl is paginated.jsonl as a zstd frame (S7).
	for name, tc := range map[string]struct {
		fixture   string
		storePath bool
	}{
		"stored path": {"paginated.jsonl", true},
		"glob":        {"paginated.jsonl", false},
		"compressed":  {"zstd_header.jsonl", true},
	} {
		t.Run(name, func(t *testing.T) {
			defer setupWatchTestEnv(t)()
			gen := &chatTitleMockGen{reply: "Example title"}
			stubTerminalTitleGenerator(t, gen)
			id := seedCodexTerminalSession(t, codexFixture(t, tc.fixture), tc.storePath)

			out, err := runTerminalTitleCmd(t, id)
			require.NoError(t, err)
			assert.Equal(t, "Example title", out["title"])
			assert.Equal(t, true, out["written"])
			assert.Equal(t, "example 1\nexample 2\nexample 2b\nexample 3", gen.lastMsg)
		})
	}
}

func TestTerminalTitle_CodexUnsupportedLeavesTitle(t *testing.T) {
	for name, rollout := range map[string][]byte{
		"corrupt zstd":   []byte("\x28\xb5\x2f\xfdnot a frame\n"),
		"unknown format": []byte("example 1\n"),
		"empty":          {},
		"meta only":      codexFixture(t, "meta_only.jsonl"),
		"missing":        nil,
	} {
		t.Run(name, func(t *testing.T) {
			defer setupWatchTestEnv(t)()
			gen := &chatTitleMockGen{reply: "Example title"}
			stubTerminalTitleGenerator(t, gen)
			id := seedCodexTerminalSession(t, rollout, true)

			out, err := runTerminalTitleCmd(t, id)
			require.NoError(t, err)
			assert.Equal(t, "", out["title"])
			assert.Equal(t, false, out["written"])
			assert.Zero(t, gen.calls)

			d, err := db.Open(filepath.Join(os.Getenv("HOME"), ".local", "share", "watchtower", "test-ws", "watchtower.db"))
			require.NoError(t, err)
			defer d.Close()
			s, err := d.GetTerminalSession(id)
			require.NoError(t, err)
			assert.Equal(t, "Session", s.Title)
			assert.Equal(t, "auto", s.TitleSource)
		})
	}
}

func TestTerminalCodexHome_HonoursAbsoluteCodexHome(t *testing.T) {
	home, err := os.UserHomeDir()
	require.NoError(t, err)
	t.Setenv("CODEX_HOME", "/tmp/acme-codex")
	assert.Equal(t, "/tmp/acme-codex", defaultTerminalCodexHome())
	for _, v := range []string{"", "relative/codex"} {
		t.Setenv("CODEX_HOME", v)
		assert.Equal(t, filepath.Join(home, ".codex"), defaultTerminalCodexHome(), "CODEX_HOME=%q", v)
	}
}

// Both sides read transcripts from ~/.claude only (ClaudeTranscript.defaultConfigDir).
func TestTerminalClaudeDir_IgnoresClaudeConfigDir(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", "/tmp/acme-claude")
	home, err := os.UserHomeDir()
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(home, ".claude"), defaultTerminalClaudeDir())
}

// TestChat04_TerminalTitleArgvCarriesNoContent pins CHAT-04 for `terminal
// title`: the production generator (terminalTitleGeneratorFactory) puts the
// owner's typed messages on stdin, never on the child's argv. A fake
// claude/codex binary records both; the real CLIs are never invoked.
func TestChat04_TerminalTitleArgvCarriesNoContent(t *testing.T) {
	const marker = "OWNER-SECRET-terminal-title-4b1e"
	cases := []struct {
		provider string
		reply    string
	}{
		{"claude", `{"type":"result","result":"A title","is_error":false}`},
		{"codex", `{"type":"item.completed","item":{"type":"agent_message","text":"A title"}}` + "\n" + `{"type":"turn.completed"}`},
	}
	for _, tc := range cases {
		t.Run(tc.provider, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			dir := t.TempDir()
			argvFile := filepath.Join(dir, "argv")
			stdinFile := filepath.Join(dir, "stdin")
			script := filepath.Join(dir, "fake-"+tc.provider)
			body := "#!/bin/sh\nprintf '%s\\n' \"$@\" > '" + argvFile + "'\ncat > '" + stdinFile + "'\necho '" + tc.reply + "'\n"
			require.NoError(t, os.WriteFile(script, []byte(body), 0o755))

			cfg := &config.Config{ClaudePath: script, CodexPath: script}
			cfg.AI.Provider = tc.provider
			cfg.AI.ConfiguredProvider = tc.provider
			gen := terminalTitleGeneratorFactory(cfg)
			reply, _, _, err := gen.Generate(digest.WithSource(context.Background(), "terminal.title"), "system", marker, "")
			require.NoError(t, err)
			assert.Equal(t, "A title", reply)

			argv, err := os.ReadFile(argvFile)
			require.NoError(t, err)
			stdin, err := os.ReadFile(stdinFile)
			require.NoError(t, err)
			assert.NotContains(t, string(argv), marker, "owner text must never reach argv")
			assert.Contains(t, string(stdin), marker, "owner text must travel on stdin")
		})
	}
}
