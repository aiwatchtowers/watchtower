package agentlogdb

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/pressly/goose/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const pulledAgent = "opencode"

func openPulled(t *testing.T) *DB {
	t.Helper()
	d, err := Open(filepath.Join(t.TempDir(), "agentlog.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = d.Close() })
	return d
}

func pulledBatch(key string, cost float64) AgentLogBatch {
	wb := int64(1)
	return AgentLogBatch{
		Sessions: []AgentLogSession{{SessionUUID: "ses_1", Agent: pulledAgent, FolderPath: "/work", HomeCWD: "/work",
			SourcePath: "opencode:ses_1", StartedAt: "2026-12-01T10:00:00.000Z", EndedAt: "2026-12-01T10:01:00.000Z", ProjectID: &wb}},
		Events: []AgentLogEvent{{SessionUUID: "ses_1", Key: key, Kind: "api_call", TS: "2026-12-01T10:00:00.000Z", Name: "p/m",
			InputTokens: 10, OutputTokens: 5, CostUSD: cost, PriceVersion: PriceReported}},
	}
}

func cursorAt(msg string, idle time.Time) AgentLogCursor {
	return AgentLogCursor{Agent: pulledAgent, SessionID: "ses_1", Folder: "/work", LastMessageID: msg, ImportedAt: CursorStamp(idle.Add(time.Second)), IdleAt: CursorStamp(idle), Revision: 1}
}

func eventCount(t *testing.T, d *DB) (n int) {
	t.Helper()
	require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM agent_log_events`).Scan(&n))
	return n
}

// Two writers (the daemon and a manual `agents scan`) that read the same
// cursor: the first to commit wins, the second writes no row at all.
func TestApplyPulledBatch_LoserWritesNothing(t *testing.T) {
	d := openPulled(t)
	idle := time.Date(2026, 12, 1, 10, 1, 0, 0, time.UTC)
	won, err := d.ApplyPulledBatch(pulledBatch("a", 0), AgentLogCursor{}, cursorAt("m1", idle))
	require.NoError(t, err)
	assert.True(t, won)
	lost, err := d.ApplyPulledBatch(pulledBatch("b", 0), AgentLogCursor{}, cursorAt("m0", idle.Add(-time.Minute)))
	require.NoError(t, err)
	assert.False(t, lost)
	assert.Equal(t, 1, eventCount(t, d))
	cs, err := d.AgentLogCursors(pulledAgent, "/work")
	require.NoError(t, err)
	assert.Equal(t, map[string]AgentLogCursor{"ses_1": cursorAt("m1", idle)}, cs)

	won, err = d.ApplyPulledBatch(pulledBatch("b", 0), cs["ses_1"], cursorAt("m2", idle.Add(time.Minute)))
	require.NoError(t, err)
	assert.True(t, won)
	assert.Equal(t, 2, eventCount(t, d))
}

// Rows and cursor are one transaction: a row that cannot be written leaves
// the cursor where it was.
func TestApplyPulledBatch_FailedRowKeepsCursor(t *testing.T) {
	d := openPulled(t)
	b := pulledBatch("a", 0)
	b.Events[0].SessionUUID = "ses_unknown" // refused by the foreign key
	_, err := d.ApplyPulledBatch(b, AgentLogCursor{}, cursorAt("m1", time.Unix(1, 0)))
	require.Error(t, err)
	cs, err := d.AgentLogCursors(pulledAgent, "/work")
	require.NoError(t, err)
	assert.Empty(t, cs)
}

func TestTouchAgentLogCursor_MovesOnlyTheAttempt(t *testing.T) {
	d := openPulled(t)
	idle := time.Date(2026, 12, 1, 10, 1, 0, 0, time.UTC)
	require.NoError(t, d.TouchAgentLogCursor(pulledAgent, "ses_1", "/work", "2026-12-01T09:00:00.000Z"))
	cs, err := d.AgentLogCursors(pulledAgent, "/work")
	require.NoError(t, err)
	require.Equal(t, int64(1), cs["ses_1"].Revision)
	next := cursorAt("m1", idle)
	next.WaitingAt = "2026-12-01T10:00:00.000Z"
	won, err := d.ApplyPulledBatch(pulledBatch("a", 0), cs["ses_1"], next)
	require.NoError(t, err)
	assert.True(t, won, "a touched conversation is still at its start")
	require.NoError(t, d.TouchAgentLogCursor(pulledAgent, "ses_1", "/work", "2026-12-02T09:00:00.000Z"))
	cs, err = d.AgentLogCursors(pulledAgent, "/work")
	require.NoError(t, err)
	want := cursorAt("m1", idle)
	want.ImportedAt, want.Revision = "2026-12-02T09:00:00.000Z", 3
	assert.Equal(t, want, cs["ses_1"])
}

// A write that leaves every other column as it was still counts: whoever read
// the cursor before it writes nothing.
func TestApplyPulledBatch_RevisionIsWhatIsCompared(t *testing.T) {
	d := openPulled(t)
	at := cursorAt("m1", time.Unix(1, 0))
	for i, write := range []func() error{
		func() error { _, err := d.ApplyPulledBatch(pulledBatch("a", 0), at, at); return err },
		func() error { return d.TouchAgentLogCursor(pulledAgent, "ses_1", "/work", at.ImportedAt) },
	} {
		_, err := d.Exec(`DELETE FROM agent_log_cursors`)
		require.NoError(t, err)
		_, err = d.ApplyPulledBatch(pulledBatch("a", 0), AgentLogCursor{}, at)
		require.NoError(t, err)
		require.NoError(t, write())
		won, err := d.ApplyPulledBatch(pulledBatch("b", 0), at, at)
		require.NoError(t, err)
		assert.False(t, won, "write %d", i)
	}
	assert.Equal(t, 1, eventCount(t, d))
}

// Two workbenches that meet the same conversation each have a cursor of it.
func TestAgentLogCursors_PerFolder(t *testing.T) {
	d := openPulled(t)
	own, other := cursorAt("m1", time.Unix(1, 0)), cursorAt("", time.Unix(9, 0))
	other.Folder = "/other"
	for _, next := range []AgentLogCursor{own, other} {
		won, err := d.ApplyPulledBatch(AgentLogBatch{}, AgentLogCursor{}, next)
		require.NoError(t, err)
		assert.True(t, won)
	}
	require.NoError(t, d.TouchAgentLogCursor(pulledAgent, "ses_1", "/other", "x"))
	cs, err := d.AgentLogCursors(pulledAgent, "/work")
	require.NoError(t, err)
	assert.Equal(t, map[string]AgentLogCursor{"ses_1": own}, cs)
}

func TestAgentLogSessionFolders(t *testing.T) {
	d := openPulled(t)
	_, err := d.ApplyPulledBatch(pulledBatch("a", 0), AgentLogCursor{}, cursorAt("m1", time.Unix(1, 0)))
	require.NoError(t, err)
	many := []string{"ses_1"}
	for i := range 40000 { // more than SQLite takes as variables
		many = append(many, fmt.Sprint("other_", i))
	}
	got, err := d.AgentLogSessionFolders(pulledAgent, many)
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"ses_1": "/work"}, got)
	for agent, ids := range map[string][]string{"claude": {"ses_1"}, pulledAgent: {"ses_2"}} {
		got, err = d.AgentLogSessionFolders(agent, ids)
		require.NoError(t, err)
		assert.Empty(t, got)
	}
}

// The agent's own cost, 0 included, survives every price table version and
// is never marked estimated.
func TestReportedCostSurvivesReprice(t *testing.T) {
	d := openPulled(t)
	b := pulledBatch("paid", 0.25)
	b.Events = append(b.Events, pulledBatch("free", 0).Events...)
	_, err := d.ApplyPulledBatch(b, AgentLogCursor{}, cursorAt("m1", time.Unix(1, 0)))
	require.NoError(t, err)
	n, err := d.RepriceAgentLogEvents(1<<20, func(string, string, string, int64, int64, int64, int64, int64) (float64, bool) { return 99, false })
	require.NoError(t, err)
	assert.Zero(t, n)
	var sum float64
	var estimated int
	require.NoError(t, d.QueryRow(`SELECT SUM(cost_usd), SUM(cost_estimated) FROM agent_log_events`).Scan(&sum, &estimated))
	assert.InDelta(t, 0.25, sum, 1e-9)
	assert.Zero(t, estimated)
}

// A pulled session has no file row; its cursor says its rows carry the v2
// facts, so the report's Trouble block counts it.
func TestReportSessions_PulledSessionHasFacts(t *testing.T) {
	d := openPulled(t)
	_, err := d.ApplyPulledBatch(pulledBatch("a", 0), AgentLogCursor{}, cursorAt("m1", time.Unix(1, 0)))
	require.NoError(t, err)
	ss, err := d.reportSessions(t.Context(), 1, "1 = 1")
	require.NoError(t, err)
	require.Len(t, ss, 1)
	assert.True(t, ss[0].Facts)
	assert.False(t, ss[0].OldFormat)
}

// Migration 00008 on a populated version-7 file (one a build with 00007's
// billed units wrote) adds the empty cursor table and keeps every row and
// value.
func TestMigration00008_UpgradesAVersion7File(t *testing.T) {
	path := filepath.Join(t.TempDir(), "agentlog.db")
	old := openUpTo(t, path, 7)
	units := int64(42)
	_, err := old.ApplyAgentLogBatch(AgentLogBatch{
		File: AgentLogFile{Path: "/t/s1.jsonl", Agent: "copilot", ReadOffset: 10, ParserVersion: 3}, ExpectOffset: -1,
		Sessions: []AgentLogSession{{SessionUUID: "s1", Agent: "copilot", FolderPath: "/w", HomeCWD: "/w",
			SourcePath: "/t/s1.jsonl", StartedAt: "2026-11-01T10:00:00Z", EndedAt: "2026-11-01T10:01:00Z", ReportedNanoAIU: &units}},
		Events: []AgentLogEvent{{SessionUUID: "s1", Key: "k1", Kind: "api_call", TS: "2026-11-01T10:00:30Z", SrcPath: "/t/s1.jsonl"}}})
	require.NoError(t, err)
	require.NoError(t, old.Close())

	d, err := Open(path)
	require.NoError(t, err)
	t.Cleanup(func() { _ = d.Close() })
	var version, sessions, events, cursors, aiu int
	require.NoError(t, d.QueryRow(`SELECT (SELECT MAX(version_id) FROM goose_db_version), (SELECT COUNT(*) FROM agent_log_sessions),
		(SELECT COUNT(*) FROM agent_log_events), (SELECT COUNT(*) FROM agent_log_cursors),
		(SELECT reported_nano_aiu FROM agent_log_sessions WHERE session_uuid = 's1')`).Scan(&version, &sessions, &events, &cursors, &aiu))
	assert.Equal(t, []int{8, 1, 1, 0, 42}, []int{version, sessions, events, cursors, aiu})

	applied, err := d.ApplyPulledBatch(AgentLogBatch{Sessions: []AgentLogSession{{SessionUUID: "ses_1", Agent: "opencode",
		FolderPath: "/w", HomeCWD: "/w", SourcePath: "opencode:ses_1"}}}, AgentLogCursor{},
		AgentLogCursor{Agent: "opencode", SessionID: "ses_1", LastMessageID: "msg_1"})
	require.NoError(t, err)
	assert.True(t, applied, "the upgraded file takes a pulled batch")
}

// Migration 00008 down removes the cursors only: a build before it reads the
// file as it did.
func TestMigration00008_Down(t *testing.T) {
	d := openUpTo(t, filepath.Join(t.TempDir(), "agentlog.db"), 8)
	t.Cleanup(func() { _ = d.Close() })
	next := AgentLogCursor{Agent: "opencode", SessionID: "ses_1", LastMessageID: "msg_1"}
	applied, err := d.ApplyPulledBatch(AgentLogBatch{Sessions: []AgentLogSession{{SessionUUID: "ses_1", Agent: "opencode",
		FolderPath: "/w", HomeCWD: "/w", SourcePath: "opencode:ses_1"}}}, AgentLogCursor{}, next)
	require.NoError(t, err)
	require.True(t, applied)
	p, err := goose.NewProvider(goose.DialectSQLite3, d.DB, migrationsUpTo(t, 8), goose.WithDisableGlobalRegistry(true))
	require.NoError(t, err)
	_, err = p.DownTo(context.Background(), 7)
	require.NoError(t, err)

	var tables, sessions int
	require.NoError(t, d.QueryRow(`SELECT (SELECT COUNT(*) FROM sqlite_master WHERE name = 'agent_log_cursors'),
		(SELECT COUNT(*) FROM agent_log_sessions)`).Scan(&tables, &sessions))
	assert.Equal(t, []int{0, 1}, []int{tables, sessions})
}
