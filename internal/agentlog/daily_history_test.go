package agentlog_test

import (
	"context"
	"database/sql"
	"maps"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/agentlog"
	"watchtower/internal/agentlogdb"
	"watchtower/internal/agentreport"
	"watchtower/internal/db"
)

type historyFixture struct {
	d      *db.DB
	al     *agentlogdb.DB
	folder string
	claude string
	wb     int64
}

// newHistoryFixture is a watchtower.db and a moved agentlog.db with one
// workbench (analytics on) and a Claude transcript s1.jsonl of content.
func newHistoryFixture(t *testing.T, content func(folder string) string) *historyFixture {
	t.Helper()
	dir := t.TempDir()
	d, err := db.Open(filepath.Join(dir, "w.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = d.Close() })
	al, err := agentlogdb.Open(filepath.Join(dir, "agentlog.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = al.Close() })
	_, err = agentlogdb.MoveFromMain(context.Background(), d, al, filepath.Join(dir, "agentlog.db.move.lock"))
	require.NoError(t, err)
	folder, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	wb, err := d.CreateWorkbench("app", folder)
	require.NoError(t, err)
	require.NoError(t, d.SetWorkbenchAgentAnalytics(wb, true))
	claude := t.TempDir()
	tdir := filepath.Join(claude, "projects", agentlog.Slug(folder))
	require.NoError(t, os.MkdirAll(tdir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(tdir, "s1.jsonl"), []byte(content(folder)), 0o600))
	return &historyFixture{d: d, al: al, folder: folder, claude: claude, wb: wb}
}

// pass is one daemon pass for workbench wb: scan, then roll up at now.
func (f *historyFixture) pass(t *testing.T, wb int64, now time.Time) agentreport.RollupResult {
	t.Helper()
	_, err := agentlog.Scan(context.Background(), f.d, f.al, wb, agentlog.Options{ClaudeDir: f.claude, CodexHome: t.TempDir()})
	require.NoError(t, err)
	res, err := agentreport.RollupDaily(context.Background(), f.al, wb, f.folder, now, time.UTC, 0)
	require.NoError(t, err)
	return res
}

func tableRows(t *testing.T, al *agentlogdb.DB, table string) []map[string]string {
	t.Helper()
	rows, err := al.Query(`SELECT * FROM ` + table)
	require.NoError(t, err)
	defer rows.Close()
	cols, err := rows.Columns()
	require.NoError(t, err)
	var out []map[string]string
	for rows.Next() {
		vals := make([]sql.NullString, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		require.NoError(t, rows.Scan(ptrs...))
		row := map[string]string{}
		for i, v := range vals {
			row[cols[i]] = v.String
		}
		out = append(out, row)
	}
	require.NoError(t, rows.Err())
	return out
}

// AGENTLOG-01: the sentinel transcript of TestParseClaude_StoresNoText,
// scanned and rolled up, leaves no sentinel in any column of the daily
// history tables (counts, sizes and costs only).
func TestAgentlog01_DailyRowsHoldNoText(t *testing.T) {
	f := newHistoryFixture(t, func(folder string) string {
		return strings.ReplaceAll(agentlog.StoresNoTextFixture(t), `"cwd":"/w`, `"cwd":"`+folder)
	})
	require.NoError(t, os.WriteFile(filepath.Join(f.folder, "CLAUDE.md"), []byte("SENTINEL-CLAUDE-MD\n"), 0o600))

	res := f.pass(t, f.wb, time.Date(2026, 10, 3, 12, 0, 0, 0, time.UTC))
	require.Equal(t, 1, res.DaysWritten, "the fixture's api call was rolled up")

	for _, table := range []string{"agent_log_daily", "agent_log_disk_snapshots"} {
		rows := tableRows(t, f.al, table)
		require.Len(t, rows, 1, table)
		for col, v := range rows[0] {
			assert.NotContains(t, v, "SENTINEL", "%s.%s", table, col)
		}
	}
}

// AGENTLOG-08: turning analytics off and deleting the workbench leaves its
// daily history; later passes (another workbench on the same folder adopts
// the sessions) never delete or move it.
func TestAgentlog08_DailyRowsSurvive(t *testing.T) {
	f := newHistoryFixture(t, func(folder string) string {
		return `{"type":"assistant","sessionId":"s1","uuid":"u1","timestamp":"2026-10-01T10:00:00Z","cwd":"` + folder +
			`","message":{"id":"m1","model":"claude-opus-5-5","role":"assistant","content":[],` +
			`"usage":{"input_tokens":10,"output_tokens":5}},"requestId":"r1"}` + "\n"
	})
	require.NoError(t, os.WriteFile(filepath.Join(f.folder, "CLAUDE.md"), []byte("x\n"), 0o600))
	res := f.pass(t, f.wb, time.Date(2026, 10, 3, 12, 0, 0, 0, time.UTC))
	require.Equal(t, 1, res.DaysWritten)
	daily := tableRows(t, f.al, "agent_log_daily")
	snaps := tableRows(t, f.al, "agent_log_disk_snapshots")
	require.Len(t, daily, 1)
	require.Len(t, snaps, 1)

	require.NoError(t, f.d.SetWorkbenchAgentAnalytics(f.wb, false))
	require.NoError(t, f.d.DeleteWorkbench(f.wb))

	// Another workbench's pass (another folder, nothing to adopt) keeps the
	// deleted workbench's rows as written.
	otherFolder := t.TempDir()
	other, err := f.d.CreateWorkbench("other", otherFolder)
	require.NoError(t, err)
	require.NoError(t, f.d.SetWorkbenchAgentAnalytics(other, true))
	_, err = agentlog.Scan(context.Background(), f.d, f.al, other, agentlog.Options{ClaudeDir: f.claude, CodexHome: t.TempDir()})
	require.NoError(t, err)
	_, err = agentreport.RollupDaily(context.Background(), f.al, other, otherFolder, time.Date(2026, 10, 4, 12, 0, 0, 0, time.UTC), time.UTC, 0)
	require.NoError(t, err)
	assert.Contains(t, tableRows(t, f.al, "agent_log_daily"), daily[0], "the deleted workbench's day is kept as written")
	ids, err := f.al.DailyProjects()
	require.NoError(t, err)
	assert.Contains(t, ids, f.wb)

	// A new workbench on the same folder adopts the sessions; their day moves
	// with them, so the call is counted once across workbenches (codex review #1).
	next, err := f.d.CreateWorkbench("app again", f.folder)
	require.NoError(t, err)
	require.NoError(t, f.d.SetWorkbenchAgentAnalytics(next, true))
	f.pass(t, next, time.Date(2026, 10, 5, 12, 0, 0, 0, time.UTC))

	moved := maps.Clone(daily[0])
	moved["project_id"] = strconv.FormatInt(next, 10)
	got := tableRows(t, f.al, "agent_log_daily")
	assert.Contains(t, got, moved, "the adopted day keeps its numbers under the new workbench")
	calls := 0
	for _, r := range got {
		n, err := strconv.Atoi(r["calls"])
		require.NoError(t, err)
		calls += n
	}
	assert.Equal(t, 1, calls, "the one call is counted once in All")
	assert.Contains(t, tableRows(t, f.al, "agent_log_disk_snapshots"), snaps[0], "the deleted workbench's snapshot is kept")
}
