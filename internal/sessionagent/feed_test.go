package sessionagent

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/agentfiles"
	"watchtower/internal/agentkind"
	"watchtower/internal/db"
	"watchtower/internal/harness"
	"watchtower/internal/sessionfeed"
)

// homeEnv points the Claude module at home.
func homeEnv(home string) harness.Env {
	return harness.Env{Overrides: map[harness.ID]harness.Override{
		harness.ID(agentkind.Claude): {Home: func() string { return home }},
	}}
}

func writeLiveTranscript(t *testing.T, dir, name, line string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	require.NoError(t, os.WriteFile(path, []byte(line+"\n"), 0o600))
	return path
}

func toolUseLine(uuid, tool, command string) string {
	return `{"type":"assistant","uuid":"` + uuid + `","timestamp":"2026-10-01T10:00:01Z","message":{"id":"m-` + uuid +
		`","role":"assistant","content":[{"type":"tool_use","id":"t-` + uuid + `","name":"` + tool +
		`","input":{"command":"` + command + `"}}]}}`
}

// ReadSessionLive is LiveOf over the session's newest main conversation, and
// nothing for a session no agent runs in.
func TestReadSessionLiveMainConversation(t *testing.T) {
	d := db.OpenTestDB(t)
	folder := t.TempDir()
	home := t.TempDir()
	res, err := d.Exec(`INSERT INTO terminal_sessions (kind, title, folder_path, agent_session_id)
		VALUES ('claude', 'New session', ?, 'old-id')`, folder)
	require.NoError(t, err)
	id, err := res.LastInsertId()
	require.NoError(t, err)
	_, err = d.Exec(`UPDATE terminal_sessions SET agent_session_id = 'new-id' WHERE id = ?`, id)
	require.NoError(t, err)
	dir := filepath.Join(home, "projects", agentfiles.Slug(folder))
	require.NoError(t, os.MkdirAll(dir, 0o700))
	writeLiveTranscript(t, dir, "old-id.jsonl", toolUseLine("a1", "Read", "old"))
	newest := writeLiveTranscript(t, dir, "new-id.jsonl", toolUseLine("a2", "Bash", "go test"))

	now := time.Date(2026, 10, 1, 10, 0, 5, 0, time.UTC)
	e := homeEnv(home)
	live, err := ReadSessionLive(context.Background(), d, id, e, now)
	require.NoError(t, err)
	require.NotNil(t, live)
	require.NotNil(t, live.Current)
	assert.Equal(t, "Bash", live.Current.Tool)
	want, err := sessionfeed.LiveOf(sessionfeed.Conversation{AgentSessionID: "new-id", Path: newest}, false, now)
	require.NoError(t, err)
	assert.Equal(t, want.Current, live.Current)
	assert.Equal(t, want.TurnActive, live.TurnActive)
	assert.Equal(t, "new-id", live.Conversation)

	shell, err := d.Exec(`INSERT INTO terminal_sessions (kind, title, folder_path) VALUES ('shell', 'Terminal', ?)`, folder)
	require.NoError(t, err)
	shellID, err := shell.LastInsertId()
	require.NoError(t, err)
	none, err := ReadSessionLive(context.Background(), d, shellID, e, now)
	require.NoError(t, err)
	assert.Nil(t, none)
}

// liveRow makes a claude row whose ledger holds old-id then new-id and whose
// id is set back to current, with a transcript for each name in files.
func liveRow(t *testing.T, current string, files map[string]string) (*db.DB, int64, harness.Env) {
	t.Helper()
	d := db.OpenTestDB(t)
	folder := t.TempDir()
	home := t.TempDir()
	res, err := d.Exec(`INSERT INTO terminal_sessions (kind, title, folder_path, agent_session_id)
		VALUES ('claude', 'New session', ?, 'old-id')`, folder)
	require.NoError(t, err)
	id, err := res.LastInsertId()
	require.NoError(t, err)
	for _, sid := range []string{"new-id", current} {
		_, err = d.Exec(`UPDATE terminal_sessions SET agent_session_id = ? WHERE id = ?`, sid, id)
		require.NoError(t, err)
	}
	dir := filepath.Join(home, "projects", agentfiles.Slug(folder))
	require.NoError(t, os.MkdirAll(dir, 0o700))
	for name, line := range files {
		writeLiveTranscript(t, dir, name+".jsonl", line)
	}
	return d, id, homeEnv(home)
}

// After a resume of an older conversation the row's id names it, though the
// ledger's last entry is another one.
func TestReadSessionLiveResumedOlderConversation(t *testing.T) {
	d, id, e := liveRow(t, "old-id", map[string]string{
		"old-id": toolUseLine("a1", "Read", "old"),
		"new-id": toolUseLine("a2", "Bash", "go test"),
	})
	live, err := ReadSessionLive(context.Background(), d, id, e, time.Date(2026, 10, 1, 10, 0, 5, 0, time.UTC))
	require.NoError(t, err)
	require.NotNil(t, live)
	assert.Equal(t, "old-id", live.Conversation)
	require.NotNil(t, live.Current)
	assert.Equal(t, "Read", live.Current.Tool)
}

// The row's conversation has no transcript yet: nothing, never an older one.
func TestReadSessionLiveCurrentTranscriptMissing(t *testing.T) {
	d, id, e := liveRow(t, "third-id", map[string]string{
		"old-id": toolUseLine("a1", "Read", "old"),
		"new-id": toolUseLine("a2", "Bash", "go test"),
	})
	live, err := ReadSessionLive(context.Background(), d, id, e, time.Date(2026, 10, 1, 10, 0, 5, 0, time.UTC))
	require.NoError(t, err)
	assert.Nil(t, live)
}

// A turn that ended keeps its last completed action for the reader.
func TestReadSessionLiveEndedTurnKeepsLastCompleted(t *testing.T) {
	result := `{"type":"user","uuid":"u1","timestamp":"2026-10-01T10:00:02Z","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t-a2","content":"ok"}]}}`
	end := `{"type":"assistant","uuid":"a3","timestamp":"2026-10-01T10:00:03Z","message":{"id":"m-a3","role":"assistant","content":[{"type":"text","text":"done"}],"stop_reason":"end_turn"}}`
	d, id, e := liveRow(t, "new-id", map[string]string{
		"new-id": toolUseLine("a2", "Bash", "go test") + "\n" + result + "\n" + end,
	})
	live, err := ReadSessionLive(context.Background(), d, id, e, time.Date(2026, 10, 1, 10, 0, 5, 0, time.UTC))
	require.NoError(t, err)
	require.NotNil(t, live)
	assert.False(t, live.TurnActive)
	assert.Nil(t, live.Latest)
	require.NotNil(t, live.LastCompleted())
	assert.Equal(t, "Bash", live.LastCompleted().Tool)
	assert.Equal(t, time.Date(2026, 10, 1, 10, 0, 2, 0, time.UTC), live.LastCompleted().CompletedAt)
}
