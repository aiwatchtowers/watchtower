package sessionstate

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/agentkind"
	"watchtower/internal/db"
)

func toolRowDB(t *testing.T, path string) (d *db.DB, row int64) {
	t.Helper()
	d, err := db.Open(path)
	require.NoError(t, err)
	t.Cleanup(func() { _ = d.Close() })
	wb, err := d.CreateWorkbench("acme", t.TempDir())
	require.NoError(t, err)
	res, err := d.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path) VALUES (?, 'agy', 's', '/tmp/acme')`, wb)
	require.NoError(t, err)
	row, err = res.LastInsertId()
	require.NoError(t, err)
	return d, row
}

// beforeRow runs do right before the session's row is read.
type beforeRow struct {
	Querier
	do func()
}

func (q beforeRow) QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row {
	if strings.Contains(query, "agent_open_tools") {
		q.do()
	}
	return q.Querier.QueryRowContext(ctx, query, args...)
}

// A change kept, or applied and removed, while Load is between its reads is
// seen by one of them.
func TestLoad_KeptToolChangeDuringTheRead(t *testing.T) {
	path := filepath.Join(t.TempDir(), "w.db")
	d, row := toolRowDB(t, path)
	run := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	open := func(q Querier) bool {
		t.Helper()
		r, err := Load(t.Context(), q, row)
		require.NoError(t, err)
		r.RunStartedAt = db.AgentStateStamp(run)
		return ToolOpen(r)
	}
	require.False(t, open(d))
	assert.True(t, open(beforeRow{d, func() {
		require.NoError(t, db.KeepToolChange(path, row, "agy", db.ToolChange{Op: db.ToolOpen, Conversation: "a", Step: "1"}, run.Add(time.Second)))
	}}), "kept after the first look at the folder")
	assert.True(t, open(beforeRow{d, func() { require.NoError(t, d.ApplyKeptToolChanges(row)) }}), "applied before the row's read")
	assert.Empty(t, db.ToolsUnrecorded(path, row))
}

// PROJ-12: the folder a refused change would lie in cannot be read, so the
// calls of an agent that reports them are not known.
func TestLoad_UnreadableSessionFolderHoldsTheReturn(t *testing.T) {
	prev := agentkind.Registry()
	t.Cleanup(agentkind.KeepView())
	reports := true
	agentkind.SetView(func() []agentkind.Descriptor {
		return append(slices.Clone(prev), agentkind.Descriptor{Kind: "agy", ReportsToolCalls: reports})
	})
	path := filepath.Join(t.TempDir(), "w.db")
	d, row := toolRowDB(t, path)
	open := func() bool {
		t.Helper()
		r, err := Load(t.Context(), d, row)
		require.NoError(t, err)
		r.RunStartedAt = db.AgentStateStamp(time.Now())
		return ToolOpen(r)
	}
	require.False(t, open(), "no folder")
	require.NoError(t, os.MkdirAll(filepath.Dir(db.SessionDir(path, row)), 0o700))
	require.NoError(t, os.WriteFile(db.SessionDir(path, row), nil, 0o600))
	assert.True(t, open())
	reports = false
	assert.False(t, open(), "an agent that reports no tool calls")
}

// The hook keeps a change by the configured path; SQLite names the file a
// symlink leads to.
func TestLoad_KeptToolChangeOfASymlinkedDatabase(t *testing.T) {
	file := filepath.Join(t.TempDir(), "w.db")
	_, row := toolRowDB(t, file)
	link := filepath.Join(t.TempDir(), "link.db")
	require.NoError(t, os.Symlink(file, link))
	d, err := db.Open(link)
	require.NoError(t, err)
	t.Cleanup(func() { _ = d.Close() })
	run := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	require.NoError(t, db.KeepToolChange(link, row, "agy", db.ToolChange{Op: db.ToolOpen, Conversation: "a", Step: "1"}, run))
	r, err := Load(t.Context(), d, row)
	require.NoError(t, err)
	assert.Equal(t, db.AgentStateStamp(run), r.ToolsUnrecordedAt)
}
