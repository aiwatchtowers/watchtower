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
	"watchtower/internal/db"
	"watchtower/internal/sessionfeed"
)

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
	projects := t.TempDir()
	res, err := d.Exec(`INSERT INTO terminal_sessions (kind, title, folder_path, claude_session_id)
		VALUES ('claude', 'New session', ?, 'old-id')`, folder)
	require.NoError(t, err)
	id, err := res.LastInsertId()
	require.NoError(t, err)
	_, err = d.Exec(`UPDATE terminal_sessions SET claude_session_id = 'new-id' WHERE id = ?`, id)
	require.NoError(t, err)
	dir := filepath.Join(projects, agentfiles.Slug(folder))
	require.NoError(t, os.MkdirAll(dir, 0o700))
	writeLiveTranscript(t, dir, "old-id.jsonl", toolUseLine("a1", "Read", "old"))
	newest := writeLiveTranscript(t, dir, "new-id.jsonl", toolUseLine("a2", "Bash", "go test"))

	now := time.Date(2026, 10, 1, 10, 0, 5, 0, time.UTC)
	dirs := sessionfeed.Dirs{ClaudeProjects: projects}
	live, err := ReadSessionLive(context.Background(), d, id, dirs, now)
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
	none, err := ReadSessionLive(context.Background(), d, shellID, dirs, now)
	require.NoError(t, err)
	assert.Nil(t, none)
}
