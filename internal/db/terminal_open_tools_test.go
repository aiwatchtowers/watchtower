package db

import (
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	toolConvMain = "11111111-1111-4111-8111-111111111111"
	toolConvSub  = "22222222-2222-4222-8222-222222222222"
)

func toolRow(t *testing.T, d *DB) int64 {
	t.Helper()
	return newAgentStateRow(t, d, newTestWorkbench(t, d), "codex", nil)
}

func storedOpenTools(t *testing.T, d *DB, id int64) sql.NullString {
	t.Helper()
	var raw sql.NullString
	require.NoError(t, d.QueryRow(`SELECT agent_open_tools FROM terminal_sessions WHERE id = ?`, id).Scan(&raw))
	return raw
}

func applyTool(t *testing.T, d *DB, id int64, op ToolOp, conv, step string, at time.Time) {
	t.Helper()
	require.NoError(t, d.ApplyToolChange(id, ToolChange{Op: op, Conversation: conv, Step: step}, at))
}

func toolsOpen(t *testing.T, d *DB, id int64, since time.Time) bool {
	t.Helper()
	open, err := d.OpenTools(id, since)
	require.NoError(t, err)
	return open
}

func TestOpenTools_OpenAndClose(t *testing.T) {
	d := openTestDB(t)
	id := toolRow(t, d)
	run := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	assert.False(t, toolsOpen(t, d, id, run), "NULL is nothing open")

	applyTool(t, d, id, ToolOpen, toolConvMain, "3", run.Add(time.Second))
	assert.JSONEq(t, `{"`+toolConvMain+`":{"3":"2026-12-14T10:00:01.000Z"}}`, storedOpenTools(t, d, id).String)
	assert.True(t, toolsOpen(t, d, id, run))
	assert.False(t, toolsOpen(t, d, id, run.Add(time.Minute)), "a call of an earlier run is not open")

	applyTool(t, d, id, ToolClose, toolConvMain, "4", run.Add(2*time.Second))
	applyTool(t, d, id, ToolClose, toolConvSub, "3", run.Add(2*time.Second))
	assert.True(t, toolsOpen(t, d, id, run), "another call's close")
	applyTool(t, d, id, ToolClose, toolConvMain, "3", run.Add(2*time.Second))
	assert.False(t, toolsOpen(t, d, id, run))
	assert.False(t, storedOpenTools(t, d, id).Valid, "nothing open is NULL")

	require.NoError(t, d.ApplyToolChange(999, ToolChange{Op: ToolOpen, Conversation: toolConvMain, Step: "1"}, run))
	assert.False(t, toolsOpen(t, d, 999, run), "no such row")
	require.Error(t, d.ApplyToolChange(id, ToolChange{Op: "other"}, run))
}

func TestOpenTools_ConversationAndAll(t *testing.T) {
	d := openTestDB(t)
	id := toolRow(t, d)
	run := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	applyTool(t, d, id, ToolOpen, toolConvMain, "3", run.Add(time.Second))
	applyTool(t, d, id, ToolOpen, toolConvMain, "4", run.Add(time.Second))
	applyTool(t, d, id, ToolOpen, toolConvSub, "3", run.Add(time.Second))

	applyTool(t, d, id, ToolCloseConversation, toolConvMain, "", run.Add(2*time.Second))
	assert.JSONEq(t, `{"`+toolConvSub+`":{"3":"2026-12-14T10:00:01.000Z"}}`, storedOpenTools(t, d, id).String)
	applyTool(t, d, id, ToolCloseAll, "", "", run.Add(3*time.Second))
	assert.False(t, storedOpenTools(t, d, id).Valid)
}

func TestOpenTools_OlderCloseKeepsNewerCall(t *testing.T) {
	run := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	for _, c := range []ToolChange{
		{Op: ToolClose, Conversation: toolConvMain, Step: "3"},
		{Op: ToolCloseConversation, Conversation: toolConvMain},
		{Op: ToolCloseAll},
	} {
		t.Run(string(c.Op), func(t *testing.T) {
			d := openTestDB(t)
			id := toolRow(t, d)
			applyTool(t, d, id, ToolOpen, toolConvMain, "3", run.Add(2*time.Second))
			require.NoError(t, d.ApplyToolChange(id, c, run.Add(time.Second)))
			assert.True(t, toolsOpen(t, d, id, run), "the close came from before the call")
			require.NoError(t, d.ApplyToolChange(id, c, run.Add(3*time.Second)))
			assert.False(t, toolsOpen(t, d, id, run))
		})
	}
}

func TestOpenTools_UnreadableHolds(t *testing.T) {
	d := openTestDB(t)
	id := toolRow(t, d)
	run := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	for _, raw := range []string{`{"`, `[]`, `"x"`, ``, `{"c":{"1":"soon"}}`, `null`, `{"c":null}`} {
		t.Run(raw, func(t *testing.T) {
			_, err := d.Exec(`UPDATE terminal_sessions SET agent_open_tools = ? WHERE id = ?`, raw, id)
			require.NoError(t, err)
			assert.True(t, toolsOpen(t, d, id, run), "an unreadable map holds the Return")
			applyTool(t, d, id, ToolOpen, toolConvMain, "3", run.Add(time.Second))
			applyTool(t, d, id, ToolClose, toolConvMain, "3", run.Add(2*time.Second))
			applyTool(t, d, id, ToolCloseConversation, toolConvMain, "", run.Add(2*time.Second))
			assert.True(t, toolsOpen(t, d, id, run), "only a close of all replaces it")
			applyTool(t, d, id, ToolCloseAll, "", "", run.Add(3*time.Second))
			assert.False(t, storedOpenTools(t, d, id).Valid)
		})
	}
}

// Two handles on one file, as two hooks of two processes: no change is lost.
func TestOpenTools_ConcurrentWriters(t *testing.T) {
	path := filepath.Join(t.TempDir(), "w.db")
	d, err := Open(path)
	require.NoError(t, err)
	t.Cleanup(func() { _ = d.Close() })
	other, err := Open(path)
	require.NoError(t, err)
	t.Cleanup(func() { _ = other.Close() })
	id := toolRow(t, d)
	run := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	const calls = 20
	var wg sync.WaitGroup
	errs := make(chan error, 2*calls)
	for i, h := range []*DB{d, other} {
		conv := []string{toolConvMain, toolConvSub}[i]
		wg.Go(func() {
			for n := range calls {
				errs <- h.ApplyToolChange(id, ToolChange{Op: ToolOpen, Conversation: conv, Step: strconv.Itoa(n)}, run)
			}
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		require.NoError(t, err)
	}
	raw := storedOpenTools(t, d, id)
	doc, ok := decodeOpenTools(raw)
	require.True(t, ok)
	assert.Len(t, doc[toolConvMain], calls)
	assert.Len(t, doc[toolConvSub], calls)
}

func TestMigrationOpenTools_UpDown(t *testing.T) {
	raw := openRawDBAtVersion(t, 274)
	tcExec(t, raw, `INSERT INTO terminal_sessions (kind, title, folder_path) VALUES ('codex', 'one', '/f')`)
	applyNextMigration(t, raw)
	var v sql.NullString
	require.NoError(t, raw.QueryRow(`SELECT agent_open_tools FROM terminal_sessions`).Scan(&v))
	assert.False(t, v.Valid, "an existing row has nothing open")
	tcExec(t, raw, `UPDATE terminal_sessions SET agent_open_tools = '{}'`)
	require.NoError(t, gooseDownTo(raw, "migrations", 274))
	require.Error(t, raw.QueryRow(`SELECT agent_open_tools FROM terminal_sessions`).Scan(&v))
	var title string
	require.NoError(t, raw.QueryRow(`SELECT title FROM terminal_sessions`).Scan(&title))
	assert.Equal(t, "one", title)
	applyNextMigration(t, raw)
}

// Go and Swift read the column alike (Swift `OpenToolsFixtureTests`).
func TestOpenTools_SharedCases(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("testdata", "open_tools_cases.json"))
	require.NoError(t, err)
	var fixture struct {
		Since string
		Cases []struct {
			Name, Stored string
			Open         bool
		}
	}
	require.NoError(t, json.Unmarshal(raw, &fixture))
	require.NotEmpty(t, fixture.Cases)
	for _, c := range fixture.Cases {
		assert.Equal(t, c.Open, ToolCallOpen(c.Stored, fixture.Since), c.Name)
	}
}
