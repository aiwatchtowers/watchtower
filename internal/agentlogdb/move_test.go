package agentlogdb

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
)

type moveFixture struct {
	dir  string
	main *db.DB
	al   *DB
}

func newMoveFixture(t *testing.T) *moveFixture {
	t.Helper()
	dir := t.TempDir()
	main, err := db.Open(filepath.Join(dir, "watchtower.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = main.Close() })
	al, err := Open(filepath.Join(dir, "agentlog.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = al.Close() })
	return &moveFixture{dir: dir, main: main, al: al}
}

func (f *moveFixture) lockPath() string { return MoveLockPath(filepath.Join(f.dir, "agentlog.db")) }

func (f *moveFixture) move(t *testing.T) error {
	t.Helper()
	_, err := MoveFromMain(context.Background(), f.main, f.al, f.lockPath())
	return err
}

// seed writes files and sessions (one transcript each, none on disk) into
// watchtower.db's agent_log_* tables, with perSession events per session.
// Each session's events go in as one INSERT … SELECT over a counter, so the
// 12,000-event fixture costs one statement instead of 12,000 under -race.
func (f *moveFixture) seed(t *testing.T, sessions, perSession int) {
	t.Helper()
	tx, err := f.main.Begin()
	require.NoError(t, err)
	defer func() { _ = tx.Rollback() }()
	for s := range sessions {
		path := fmt.Sprintf("/gone/s%d.jsonl", s)
		session := fmt.Sprintf("s%d", s)
		_, err := tx.Exec(`INSERT INTO agent_log_files (path, agent, size, mtime, read_offset, parser_version, missing_at, scanned_at)
			VALUES (?, 'claude', 100, '2026-10-01T10:00:00Z', 100, 3, '2026-10-02T10:00:00Z', '2026-10-01T10:00:00Z')`, path)
		require.NoError(t, err)
		_, err = tx.Exec(`INSERT INTO agent_log_sessions (session_uuid, agent, folder_path, home_cwd, source_path, model, started_at, ended_at, reported_cost_usd)
			VALUES (?, 'claude', '/x/proj', '/x/proj', ?, 'claude-opus-5-5', '2026-10-01T10:00:00Z', '2026-10-01T11:00:00Z', 1.5)`,
			session, path)
		require.NoError(t, err)
		// Event e: every third one (e%3 == 1) a failed Bash tool, the rest
		// api calls; input_tokens e, src_offset e*10, background e%2.
		_, err = tx.Exec(`WITH RECURSIVE n(e) AS (SELECT 0 WHERE ?2 > 0 UNION ALL SELECT e + 1 FROM n WHERE e + 1 < ?2)
			INSERT INTO agent_log_events (session_uuid, key, kind, ts, name, outcome, input_tokens, output_tokens, cost_usd, src_path, src_offset, spawned_agent_id, background)
			SELECT ?1, ?1 || ':' || e, CASE e % 3 WHEN 1 THEN 'tool' ELSE 'api_call' END, '2026-10-01T10:30:00Z', 'Bash',
				CASE e % 3 WHEN 1 THEN 'error' ELSE '' END, e, 5, 0.01, ?3, e * 10, 'a1', e % 2
			FROM n ORDER BY e`, session, perSession, path)
		require.NoError(t, err)
	}
	require.NoError(t, tx.Commit())
}

type querier interface {
	QueryRow(query string, args ...any) *sql.Row
	Query(query string, args ...any) (*sql.Rows, error)
}

func count(t *testing.T, q querier, table string) int {
	t.Helper()
	var n int
	require.NoError(t, q.QueryRow(`SELECT COUNT(*) FROM `+table).Scan(&n))
	return n
}

// dump is every row of query, as strings, for comparing two databases.
func dump(t *testing.T, q querier, query string) []string {
	t.Helper()
	rows, err := q.Query(query)
	require.NoError(t, err)
	defer rows.Close()
	cols, err := rows.Columns()
	require.NoError(t, err)
	var out []string
	for rows.Next() {
		vals := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		require.NoError(t, rows.Scan(ptrs...))
		out = append(out, fmt.Sprint(vals...))
	}
	require.NoError(t, rows.Err())
	return out
}

var moved = []string{"agent_log_files", "agent_log_sessions", "agent_log_events"}

func (f *moveFixture) counts(t *testing.T, q querier) []int {
	t.Helper()
	out := make([]int, len(moved))
	for i, table := range moved {
		out[i] = count(t, q, table)
	}
	return out
}

func (f *moveFixture) assertMainEmpty(t *testing.T) {
	t.Helper()
	for _, table := range moved {
		has, err := f.main.HasTable(table)
		require.NoError(t, err)
		assert.True(t, has, "%s stays in watchtower.db this release", table)
		assert.Zero(t, count(t, f.main, table), table)
	}
}

func (f *moveFixture) assertMoved(t *testing.T) {
	t.Helper()
	ok, err := f.al.Moved()
	require.NoError(t, err)
	assert.True(t, ok)
}

// setMoveSeams overrides the chunk size and the hook for one test.
func setMoveSeams(t *testing.T, chunk int, h func(step string) error) {
	t.Helper()
	prevChunk, prevHook := moveChunk, moveHook
	moveChunk, moveHook = chunk, h
	t.Cleanup(func() { moveChunk, moveHook = prevChunk, prevHook })
}

func TestMoveFromMain_CopiesAllRows(t *testing.T) {
	f := newMoveFixture(t)
	f.seed(t, 3, 4)
	want := f.counts(t, f.main)
	// The 00001 columns only: watchtower.db's tables and view predate the v2 facts.
	const totals = `SELECT session_uuid, api_calls, input_tokens, output_tokens, cache_read_tokens, cache_write_5m_tokens,
		cache_write_1h_tokens, cost_usd, cost_estimated_calls, owner_turns, tool_calls, tool_errors, tool_denials,
		tool_interrupts, skill_activations, compactions, lines_added, lines_removed
		FROM agent_log_session_totals ORDER BY session_uuid`
	const events = `SELECT id, session_uuid, key, kind, ts, uuid, parent_uuid, prompt_id, agent_id, is_sidechain, name, target,
		trigger, outcome, error_class, duration_ms, skill, input_tokens, output_tokens, cache_read_tokens,
		cache_write_5m_tokens, cache_write_1h_tokens, speed, service_tier, cost_usd, price_version, cost_estimated,
		lines_added, lines_removed, src_path, src_offset, spawned_agent_id, background FROM agent_log_events ORDER BY id`
	const sessions = `SELECT session_uuid, agent, project_id, folder_path, home_cwd, terminal_session_id, source_path,
		git_branch, model, started_at, ended_at, reported_cost_usd FROM agent_log_sessions ORDER BY session_uuid`
	wantTotals := dump(t, f.main, totals)
	wantSessions := dump(t, f.main, sessions)
	wantEvents := dump(t, f.main, events)
	wantFiles := dump(t, f.main, `SELECT * FROM agent_log_files ORDER BY path`)

	require.NoError(t, f.move(t))

	assert.Equal(t, []int{3, 3, 12}, want)
	assert.Equal(t, want, f.counts(t, f.al))
	assert.Equal(t, wantTotals, dump(t, f.al, totals))
	assert.Equal(t, wantSessions, dump(t, f.al, sessions),
		"sessions whose transcript is gone are moved as they are")
	assert.Equal(t, wantEvents, dump(t, f.al, events))
	assert.Equal(t, wantFiles, dump(t, f.al, `SELECT * FROM agent_log_files ORDER BY path`),
		"read offsets, sizes and parser versions come along, so the next scan resumes")
	f.assertMainEmpty(t)
	f.assertMoved(t)
}

// The events copy pages by id: both its first page and an id > ? page walk
// the rowid, never session_uuid's index with a temp B-tree sort per page
// (quadratic in the history size, on a path that runs before the daemon).
func TestMoveFromMain_EventsCopySeeksRowid(t *testing.T) {
	f := newMoveFixture(t)
	events := moveTables[len(moveTables)-1]
	require.Equal(t, "agent_log_events", events.name)

	first := explainDetails(t, f.main, chunkQuery(events, false), moveChunk)
	assert.Contains(t, first, "SCAN agent_log_events")
	assert.NotContains(t, first, "idx_agent_log_events_session")
	assert.NotContains(t, first, "TEMP B-TREE")

	page := explainDetails(t, f.main, chunkQuery(events, true), 5000, moveChunk)
	assert.Contains(t, page, "USING INTEGER PRIMARY KEY (rowid>?)")
	assert.NotContains(t, page, "TEMP B-TREE")
}

// Only a row whose key is already in agentlog.db is skipped: a row agentlog.db
// rejects for another reason (here a CHECK) aborts the move before the marker,
// and nothing leaves watchtower.db.
func TestMoveFromMain_ConstraintViolationAborts(t *testing.T) {
	f := newMoveFixture(t)
	f.seed(t, 2, 3)
	_, err := f.main.Exec(`PRAGMA ignore_check_constraints = ON`)
	require.NoError(t, err)
	_, err = f.main.Exec(`INSERT INTO agent_log_events (session_uuid, key, kind, ts, src_path, src_offset)
		VALUES ('s0', 'bad', 'not_a_kind', '2026-10-01T10:30:00Z', '/gone/s0.jsonl', 999)`)
	require.NoError(t, err)
	_, err = f.main.Exec(`PRAGMA ignore_check_constraints = OFF`)
	require.NoError(t, err)
	want := f.counts(t, f.main)

	err = f.move(t)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "CHECK constraint failed")
	ok, err := f.al.Moved()
	require.NoError(t, err)
	assert.False(t, ok, "no marker after an aborted copy")
	assert.Equal(t, want, f.counts(t, f.main), "nothing deleted from watchtower.db")
}

func TestMoveFromMain_InterruptedMidCopyResumes(t *testing.T) {
	f := newMoveFixture(t)
	f.seed(t, 3, 3)
	want := f.counts(t, f.main)
	boom := errors.New("boom")
	setMoveSeams(t, 2, func(step string) error {
		if step == "copy agent_log_events" {
			return boom
		}
		return nil
	})
	require.ErrorIs(t, f.move(t), boom)
	ok, err := f.al.Moved()
	require.NoError(t, err)
	assert.False(t, ok, "no marker before the last chunk")
	assert.Equal(t, 2, count(t, f.al, "agent_log_events"), "the first chunk committed")
	assert.Equal(t, want, f.counts(t, f.main), "nothing deleted before the copy completed")

	moveHook = nil
	require.NoError(t, f.move(t))
	assert.Equal(t, want, f.counts(t, f.al))
	var dup int
	require.NoError(t, f.al.QueryRow(`SELECT COUNT(*) - COUNT(DISTINCT key) FROM agent_log_events`).Scan(&dup))
	assert.Zero(t, dup)
	f.assertMainEmpty(t)
	f.assertMoved(t)
}

func TestMoveFromMain_InterruptedBeforeDeleteResumes(t *testing.T) {
	f := newMoveFixture(t)
	f.seed(t, 2, 3)
	want := f.counts(t, f.main)
	boom := errors.New("boom")
	setMoveSeams(t, 2, func(step string) error {
		if strings.HasPrefix(step, "delete ") {
			return boom
		}
		return nil
	})
	require.ErrorIs(t, f.move(t), boom)
	f.assertMoved(t)
	assert.Equal(t, want, f.counts(t, f.main), "rows still in watchtower.db")

	var copies int
	moveHook = func(step string) error {
		if strings.HasPrefix(step, "copy ") {
			copies++
		}
		return nil
	}
	require.NoError(t, f.move(t))
	assert.Zero(t, copies, "a marked move copies nothing")
	assert.Equal(t, want, f.counts(t, f.al))
	f.assertMainEmpty(t)
}

func TestMoveFromMain_FreshInstall(t *testing.T) {
	f := newMoveFixture(t)
	res, err := MoveFromMain(context.Background(), f.main, f.al, f.lockPath())
	require.NoError(t, err)
	assert.Nil(t, res, "a move with every count zero has nothing to log")
	f.assertMoved(t)
	assert.Equal(t, []int{0, 0, 0}, f.counts(t, f.al))
	f.assertMainEmpty(t)
}

// copySteps counts the committed copy chunks of one MoveFromMain run on a
// fresh fixture seeded like the two-mover test.
func copySteps(t *testing.T) int {
	t.Helper()
	f := newMoveFixture(t)
	f.seed(t, 3, 50)
	var n int
	moveHook = func(step string) error {
		if strings.HasPrefix(step, "copy ") {
			n++
		}
		return nil
	}
	require.NoError(t, f.move(t))
	return n
}

// Two movers on one data directory, each on its own handles: the flock lets
// one copy; the other waits, finds the marker and copies nothing. The first
// mover holds its first chunk until the second reaches a copy chunk or
// 500 ms pass, so without the lock both would copy (ON CONFLICT DO NOTHING would
// hide that in the counts; the copy steps do not). The clock is a synctest
// bubble's: it moves only while the second mover sits in the lock wait, so
// one that is not stopped by the lock always reaches its copy first.
func TestMoveFromMain_TwoMoversOneCopy(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		setMoveSeams(t, 10, nil)
		oneMover := copySteps(t)
		require.Positive(t, oneMover)

		f := newMoveFixture(t)
		f.seed(t, 3, 50)
		want := f.counts(t, f.main)
		var steps atomic.Int64
		var first atomic.Bool
		second := make(chan struct{}, 1)
		moveHook = func(step string) error {
			if !strings.HasPrefix(step, "copy ") {
				return nil
			}
			steps.Add(1)
			if first.CompareAndSwap(false, true) {
				select {
				case <-second:
				case <-time.After(500 * time.Millisecond):
				}
				return nil
			}
			select {
			case second <- struct{}{}:
			default:
			}
			return nil
		}

		var wg sync.WaitGroup
		errs := make([]error, 2)
		for i := range errs {
			wg.Go(func() {
				main, err := db.Open(filepath.Join(f.dir, "watchtower.db"))
				if err != nil {
					errs[i] = err
					return
				}
				defer main.Close()
				al, err := Open(filepath.Join(f.dir, "agentlog.db"))
				if err != nil {
					errs[i] = err
					return
				}
				defer al.Close()
				_, errs[i] = MoveFromMain(context.Background(), main, al, f.lockPath())
			})
		}
		wg.Wait()
		require.NoError(t, errs[0])
		require.NoError(t, errs[1])
		assert.Equal(t, int64(oneMover), steps.Load(), "only one mover copies")
		assert.Equal(t, want, f.counts(t, f.al))
		var dup int
		require.NoError(t, f.al.QueryRow(`SELECT COUNT(*) - COUNT(DISTINCT key) FROM agent_log_events`).Scan(&dup))
		assert.Zero(t, dup)
		f.assertMainEmpty(t)
		f.assertMoved(t)
	})
}

// The result counts what moved, including an orphan event (its session gone,
// written with foreign keys off) that is deleted but never copied; a second
// call has nothing to do and returns nil.
func TestMoveFromMain_ResultCounts(t *testing.T) {
	f := newMoveFixture(t)
	f.seed(t, 2, 3)
	_, err := f.main.Exec(`PRAGMA foreign_keys = OFF`)
	require.NoError(t, err)
	_, err = f.main.Exec(`INSERT INTO agent_log_events (session_uuid, key, kind, ts, src_path, src_offset)
		VALUES ('gone', 'gone:0', 'api_call', '2026-10-01T10:30:00Z', '/gone/x.jsonl', 0)`)
	require.NoError(t, err)
	_, err = f.main.Exec(`PRAGMA foreign_keys = ON`)
	require.NoError(t, err)

	res, err := MoveFromMain(context.Background(), f.main, f.al, f.lockPath())
	require.NoError(t, err)
	require.NotNil(t, res)
	assert.Equal(t, MoveCounts{Files: 2, Sessions: 2, Events: 6}, res.Copied)
	assert.Equal(t, MoveCounts{Files: 2, Sessions: 2, Events: 7}, res.Deleted)
	assert.Equal(t, int64(1), res.OrphanEvents)
	assert.Positive(t, res.Elapsed)
	assert.Contains(t, res.String(), "copied 2 files, 2 sessions, 6 events")
	assert.Contains(t, res.String(), "1 orphan events dropped")
	f.assertMainEmpty(t)

	again, err := MoveFromMain(context.Background(), f.main, f.al, f.lockPath())
	require.NoError(t, err)
	assert.Nil(t, again)
	assert.Empty(t, again.String())
}

func TestMoveFromMain_DeleteSlicesShortTx(t *testing.T) {
	f := newMoveFixture(t)
	f.seed(t, 1, 12000)
	deletes := map[string]int{}
	setMoveSeams(t, moveChunk, func(step string) error {
		if table, ok := strings.CutPrefix(step, "delete "); ok {
			deletes[table]++
		}
		return nil
	})
	require.NoError(t, f.move(t))
	assert.Equal(t, 5000, moveChunk)
	assert.GreaterOrEqual(t, deletes["agent_log_events"], 3, "12,000 events leave in slices of 5,000")
	assert.Equal(t, 1, deletes["agent_log_sessions"])
	assert.Equal(t, 1, deletes["agent_log_files"])
	assert.Equal(t, 12000, count(t, f.al, "agent_log_events"))
	f.assertMainEmpty(t)
}
