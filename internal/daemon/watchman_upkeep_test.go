package daemon

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/watchmanact"
	"watchtower/internal/watchmangoal"
)

// fakeAwake records keep-awake holds and releases.
type fakeAwake struct {
	holds    []string
	releases int
	err      error
}

func (f *fakeAwake) hold(reason string) (func(), error) {
	f.holds = append(f.holds, reason)
	if f.err != nil {
		return nil, f.err
	}
	return func() { f.releases++ }, nil
}

// upkeepClock drives the upkeep's wall clock and the loop's monotonic one.
type upkeepClock struct {
	wall time.Time
	mono time.Duration
}

func (c *upkeepClock) advance(wall, mono time.Duration) {
	c.wall = c.wall.Add(wall)
	c.mono += mono
}

func newUpkeepDaemon(t *testing.T) (*Daemon, *db.DB, *bytes.Buffer, *upkeepClock) {
	t.Helper()
	d, database, logs := newBackfillDaemon(t)
	clk := &upkeepClock{wall: time.Date(2026, 11, 18, 2, 10, 0, 0, time.Local)}
	d.watchmanUpkeep.now = func() time.Time { return clk.wall }
	d.loopMono = func() time.Duration { return clk.mono }
	return d, database, logs, clk
}

// upkeepSession inserts workbench wb's live claude session in folder.
func upkeepSession(t *testing.T, database *db.DB, wb int64, folder string) int64 {
	t.Helper()
	res, err := database.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path, agent_session_id)
		VALUES (?, 'claude', 'acme', ?, ?)`, wb, folder, "sid-"+filepath.Base(folder))
	require.NoError(t, err)
	id, err := res.LastInsertId()
	require.NoError(t, err)
	return id
}

func armUpkeepSession(t *testing.T, database *db.DB, id int64) {
	t.Helper()
	require.NoError(t, database.UpsertWatchmanArming(db.WatchmanArming{Scope: "session", RefID: id, ArmedAt: time.Now(), ArmedBy: "cli"}))
}

func gapRows(t *testing.T, database *db.DB) [][2]string {
	t.Helper()
	rows, err := database.Query(`SELECT started_at, ended_at FROM watchman_gaps ORDER BY id`)
	require.NoError(t, err)
	defer rows.Close()
	var out [][2]string
	for rows.Next() {
		var g [2]string
		require.NoError(t, rows.Scan(&g[0], &g[1]))
		out = append(out, g)
	}
	require.NoError(t, rows.Err())
	return out
}

func TestWatchmanUpkeep_HoldsAwakeWhileArmed(t *testing.T) {
	d, database, _, clk := newUpkeepDaemon(t)
	awake := &fakeAwake{}
	d.SetWatchmanAwake(awake.hold)
	ctx := context.Background()

	d.phaseWatchmanUpkeep(ctx)
	assert.Empty(t, awake.holds, "nothing armed: no hold")

	wb, err := database.CreateWorkbench("acme", t.TempDir())
	require.NoError(t, err)
	folder := t.TempDir()
	s := upkeepSession(t, database, wb, folder)
	armUpkeepSession(t, database, s)
	d.phaseWatchmanUpkeep(ctx)
	clk.advance(15*time.Minute, 15*time.Minute)
	d.phaseWatchmanUpkeep(ctx)
	assert.Equal(t, []string{WatchmanAwakeReason}, awake.holds, "one hold across two cycles")
	assert.Zero(t, awake.releases)
	// The upkeep rewrites the sidecar from the database each cycle.
	sc, err := watchmanact.ReadSidecar(watchmanact.SidecarPath(d.config.WorkspaceDir()))
	require.NoError(t, err)
	assert.Equal(t, watchmanact.Sidecar{Sessions: []int64{s}, Worktrees: []string{folder}}, sc)

	_, err = database.DeleteWatchmanArming("session", s)
	require.NoError(t, err)
	clk.advance(15*time.Minute, 15*time.Minute)
	d.phaseWatchmanUpkeep(ctx)
	assert.Equal(t, 1, awake.releases, "released when the last row goes")
	sc, err = watchmanact.ReadSidecar(watchmanact.SidecarPath(d.config.WorkspaceDir()))
	require.NoError(t, err)
	assert.Equal(t, watchmanact.Sidecar{}, sc)

	// Armed again: a fresh hold.
	armUpkeepSession(t, database, s)
	d.phaseWatchmanUpkeep(ctx)
	assert.Len(t, awake.holds, 2)
}

func TestWatchmanUpkeep_RecordsGapAfterSleep(t *testing.T) {
	d, database, _, clk := newUpkeepDaemon(t)
	d.SetWatchmanAwake((&fakeAwake{}).hold)
	ctx := context.Background()
	wb, err := database.CreateWorkbench("acme", t.TempDir())
	require.NoError(t, err)
	armUpkeepSession(t, database, upkeepSession(t, database, wb, t.TempDir()))

	d.phaseWatchmanUpkeep(ctx) // 02:10
	// The Mac slept: the wall clock jumped to 07:30, the monotonic one stood still.
	start := clk.wall
	clk.advance(5*time.Hour+20*time.Minute, 0)
	d.phaseWatchmanUpkeep(ctx)
	gaps := gapRows(t, database)
	require.Len(t, gaps, 1)
	assert.Equal(t, [2]string{start.UTC().Format(time.RFC3339), clk.wall.UTC().Format(time.RFC3339)}, gaps[0])
	assert.Equal(t, "02:10", start.Format("15:04"))
	assert.Equal(t, "07:30", clk.wall.Format("15:04"))

	// A normal interval: the monotonic clock ran along with the wall clock.
	clk.advance(15*time.Minute, 15*time.Minute)
	d.phaseWatchmanUpkeep(ctx)
	assert.Len(t, gapRows(t, database), 1)

	// Nothing armed while the Mac slept: no gap.
	_, err = database.Exec(`DELETE FROM watchman_arming`)
	require.NoError(t, err)
	d.phaseWatchmanUpkeep(ctx)
	clk.advance(6*time.Hour, 0)
	d.phaseWatchmanUpkeep(ctx)
	assert.Len(t, gapRows(t, database), 1)
}

func TestWatchmanUpkeep_HoldFailureLogsAndContinues(t *testing.T) {
	d, database, logs, clk := newUpkeepDaemon(t)
	awake := &fakeAwake{err: errors.New("IOReturn -536870199")}
	d.SetWatchmanAwake(awake.hold)
	ctx := context.Background()
	wb, err := database.CreateWorkbench("acme", t.TempDir())
	require.NoError(t, err)
	s := upkeepSession(t, database, wb, t.TempDir())
	armUpkeepSession(t, database, s)

	d.phaseWatchmanUpkeep(ctx)
	assert.Contains(t, logs.String(), WatchmanAwakeReason)
	// The cycle went on: the sidecar was still written.
	sc, err := watchmanact.ReadSidecar(watchmanact.SidecarPath(d.config.WorkspaceDir()))
	require.NoError(t, err)
	assert.Equal(t, []int64{s}, sc.Sessions)

	// Retried next cycle.
	awake.err = nil
	clk.advance(15*time.Minute, 15*time.Minute)
	d.phaseWatchmanUpkeep(ctx)
	assert.Len(t, awake.holds, 2)
	clk.advance(15*time.Minute, 15*time.Minute)
	d.phaseWatchmanUpkeep(ctx)
	assert.Len(t, awake.holds, 2, "held: not taken again")
}

func TestWatchmanUpkeep_EnsuresHooksPerArmedWorktree(t *testing.T) {
	d, database, logs, _ := newUpkeepDaemon(t)
	wb, err := database.CreateWorkbench("acme", t.TempDir())
	require.NoError(t, err)
	folder := t.TempDir()
	s := upkeepSession(t, database, wb, folder)
	armUpkeepSession(t, database, s)
	var got []string
	d.SetWatchmanHooks(func(_ context.Context, worktree string) error {
		got = append(got, worktree)
		return errors.New("git config failed")
	})
	d.phaseWatchmanUpkeep(context.Background())
	assert.Equal(t, []string{folder}, got)
	assert.Contains(t, logs.String(), "session")
}

// Rows nothing can be decided for are pruned before the hold: an ended
// session's row goes and holds nothing awake; an armed target with no live
// session stays and holds.
func TestWatchmanUpkeep_PrunesStaleArmingBeforeHold(t *testing.T) {
	d, database, _, _ := newUpkeepDaemon(t)
	awake := &fakeAwake{}
	d.SetWatchmanAwake(awake.hold)
	ctx := context.Background()
	wb, err := database.CreateWorkbench("acme", t.TempDir())
	require.NoError(t, err)
	s := upkeepSession(t, database, wb, t.TempDir())
	armUpkeepSession(t, database, s)
	require.NoError(t, database.UpsertWatchmanArming(db.WatchmanArming{Scope: "session", RefID: 999, ArmedAt: time.Now(), ArmedBy: "cli"}))
	_, err = database.Exec(`UPDATE terminal_sessions SET finished_at = '2026-11-18T01:00:00.000Z' WHERE id = ?`, s)
	require.NoError(t, err)

	d.phaseWatchmanUpkeep(ctx)
	rows, err := database.ListWatchmanArming()
	require.NoError(t, err)
	assert.Empty(t, rows)
	assert.Empty(t, awake.holds, "nothing left to decide for: no hold")

	res, err := database.Exec(`INSERT INTO targets (text, period_start, period_end, project_id) VALUES ('acme', '2026-11-01', '2026-11-30', ?)`, wb)
	require.NoError(t, err)
	target, err := res.LastInsertId()
	require.NoError(t, err)
	require.NoError(t, database.UpsertWatchmanArming(db.WatchmanArming{Scope: "target", RefID: target, ArmedAt: time.Now(), ArmedBy: "cli"}))
	d.phaseWatchmanUpkeep(ctx)
	rows, err = database.ListWatchmanArming()
	require.NoError(t, err)
	assert.Len(t, rows, 1)
	assert.Equal(t, []string{WatchmanAwakeReason}, awake.holds)
}

// The row of a deleted session that an approved branch still names holds
// nothing awake.
func TestWatchmanUpkeep_DeletedCoverHoldsNothing(t *testing.T) {
	d, database, _, _ := newUpkeepDaemon(t)
	awake := &fakeAwake{}
	d.SetWatchmanAwake(awake.hold)
	wb, err := database.CreateWorkbench("acme", t.TempDir())
	require.NoError(t, err)
	cover := upkeepSession(t, database, wb, t.TempDir())
	armUpkeepSession(t, database, cover)
	sub := upkeepSession(t, database, wb, t.TempDir())
	_, err = database.Exec(`INSERT INTO watchman_items (session_id, workbench_id, kind, ref_kind, ref_id, state, outcome, error, created_at)
		VALUES (?, ?, 'review_code', 'session', ?, 'done', 'approved', ?, '2026-11-18T01:00:00Z')`, sub, wb, sub,
		db.HelperMergeMark{Parent: cover, Via: cover, Branch: "task/export"}.String())
	require.NoError(t, err)
	_, err = database.Exec(`DELETE FROM terminal_sessions WHERE id = ?`, cover)
	require.NoError(t, err)

	d.phaseWatchmanUpkeep(context.Background())
	assert.Empty(t, awake.holds)
	var n int
	require.NoError(t, database.QueryRow(`SELECT COUNT(*) FROM watchman_arming`).Scan(&n))
	assert.Equal(t, 1, n, "the row waits for the owner's card")
}

// A review whose Watchman died keeps the finished parent's row, and the Mac
// awake, no longer than its lease by the daemon's clock.
func TestWatchmanUpkeep_DeadReviewHoldsNothing(t *testing.T) {
	d, database, _, clk := newUpkeepDaemon(t)
	awake := &fakeAwake{}
	d.SetWatchmanAwake(awake.hold)
	wb, err := database.CreateWorkbench("acme", t.TempDir())
	require.NoError(t, err)
	cover := upkeepSession(t, database, wb, t.TempDir())
	armUpkeepSession(t, database, cover)
	sub := upkeepSession(t, database, wb, t.TempDir())
	_, err = database.Exec(`UPDATE terminal_sessions SET finished_at = '2026-11-18T01:00:00.000Z' WHERE id IN (?, ?)`, cover, sub)
	require.NoError(t, err)
	_, err = database.Exec(`INSERT INTO watchman_items (session_id, workbench_id, kind, ref_kind, ref_id, state, lease_until, error, created_at)
		VALUES (?, ?, 'review_code', 'session', ?, 'deciding', ?, ?, '2026-11-18T01:00:00Z')`, sub, wb, sub,
		clk.wall.UTC().Format(time.RFC3339), db.HelperMergeMark{Parent: cover, Via: cover}.String())
	require.NoError(t, err)
	left := func() (n int) {
		require.NoError(t, database.QueryRow(`SELECT COUNT(*) FROM watchman_arming`).Scan(&n))
		return n
	}

	d.phaseWatchmanUpkeep(context.Background())
	assert.Equal(t, 1, left(), "the lease runs")
	assert.Equal(t, []string{WatchmanAwakeReason}, awake.holds)
	clk.advance(time.Second, time.Second)
	d.phaseWatchmanUpkeep(context.Background())
	assert.Zero(t, left())
	assert.Equal(t, 1, awake.releases, "the Mac may sleep")
}

// upkeepGoalSession is an armed live session on a target with a goal.
func upkeepGoalSession(t *testing.T, database *db.DB) (goal, session int64) {
	t.Helper()
	wb, err := database.CreateWorkbench("acme", t.TempDir())
	require.NoError(t, err)
	goal = db.SeedTestWorkbenchTarget(t, database, wb, sql.NullInt64{}, "task")
	_, err = watchmangoal.Set(context.Background(), database, watchmangoal.SetRequest{TargetID: goal, Goal: "ship it", Criteria: []string{"tests pass"}, By: "owner_ui"})
	require.NoError(t, err)
	session = upkeepSession(t, database, wb, t.TempDir())
	_, err = database.Exec(`UPDATE terminal_sessions SET target_id = ? WHERE id = ?`, goal, session)
	require.NoError(t, err)
	armUpkeepSession(t, database, session)
	return goal, session
}

func finishUpkeepSession(t *testing.T, database *db.DB, session int64) {
	t.Helper()
	_, err := database.Exec(`UPDATE terminal_sessions SET finished_at = ?, finish_summary = 'Ready.' WHERE id = ?`,
		time.Now().Add(time.Second).UTC().Format("2006-01-02T15:04:05Z"), session)
	require.NoError(t, err)
}

// upkeepFeed wires feed as the goal chats' lines.
func upkeepFeed(d *Daemon, feed func(context.Context, time.Time) (int, error)) {
	d.SetWatchmanCheckin(CheckinDeps{
		Run:  func(context.Context, db.WatchmanCheckinClaim) (CheckinResult, error) { return CheckinResult{}, nil },
		Feed: feed,
	})
}

// The finish that lets upkeep drop the goal's last arming row is in the
// goal's chat first, whichever of the two goroutines comes first.
func TestWatchmanUpkeep_WritesTheFinishBeforeThePrune(t *testing.T) {
	d, database, _, _ := newUpkeepDaemon(t)
	upkeepFeed(d, func(ctx context.Context, now time.Time) (int, error) {
		return watchmangoal.WriteFeed(ctx, database, now)
	})
	_, s := upkeepGoalSession(t, database)
	finishUpkeepSession(t, database, s)

	d.phaseWatchmanUpkeep(context.Background())
	rows, err := database.ListWatchmanArming()
	require.NoError(t, err)
	assert.Empty(t, rows)
	var text string
	require.NoError(t, database.QueryRow(`SELECT text FROM chat_messages WHERE client_key LIKE 'watchman:session:%'`).Scan(&text))
	assert.Equal(t, "**Session finished** · acme · Ready.", text)
}

// The arming row waits for its goal's lines: a pass that failed, or one with
// more lines to write than a cycle takes, leaves it to the next cycle.
func TestWatchmanUpkeep_PruneWaitsForTheLines(t *testing.T) {
	d, database, logs, _ := newUpkeepDaemon(t)
	_, s := upkeepGoalSession(t, database)
	finishUpkeepSession(t, database, s)
	left := func() int {
		rows, err := database.ListWatchmanArming()
		require.NoError(t, err)
		return len(rows)
	}
	var err error
	written := 0
	upkeepFeed(d, func(context.Context, time.Time) (int, error) { return written, err })

	err = errors.New("the feed failed")
	d.phaseWatchmanUpkeep(context.Background())
	assert.Equal(t, 1, left(), "a failed pass")
	assert.Contains(t, logs.String(), "the feed failed")

	err, written = nil, 20
	d.phaseWatchmanUpkeep(context.Background())
	assert.Equal(t, 1, left(), "lines still come")

	passes := []int{20, 5, 0}
	upkeepFeed(d, func(context.Context, time.Time) (int, error) {
		n := passes[0]
		passes = passes[1:]
		return n, nil
	})
	d.phaseWatchmanUpkeep(context.Background())
	assert.Zero(t, left(), "every line written")
	assert.Empty(t, passes)
}

// A sidecar refresh that fails before reading (its lock cannot be taken)
// still leaves the hold and the gap recording to run from the database.
func TestWatchmanUpkeep_SidecarFailureStillHolds(t *testing.T) {
	d, database, logs, clk := newUpkeepDaemon(t)
	awake := &fakeAwake{}
	d.SetWatchmanAwake(awake.hold)
	ctx := context.Background()
	wb, err := database.CreateWorkbench("acme", t.TempDir())
	require.NoError(t, err)
	armUpkeepSession(t, database, upkeepSession(t, database, wb, t.TempDir()))
	require.NoError(t, os.MkdirAll(watchmanact.SidecarPath(d.config.WorkspaceDir())+".lock", 0o755))

	d.phaseWatchmanUpkeep(ctx)
	assert.Contains(t, logs.String(), "watchman sidecar")
	assert.Equal(t, []string{WatchmanAwakeReason}, awake.holds)
	clk.advance(5*time.Hour, 0)
	d.phaseWatchmanUpkeep(ctx)
	assert.Len(t, gapRows(t, database), 1)
}

// The upkeep drops the instructions of a deleted session and a removed
// target; a live session's text stays, armed or not (D7).
func TestWatchmanUpkeep_PrunesInstructionRows(t *testing.T) {
	d, database, logs, _ := newUpkeepDaemon(t)
	d.SetWatchmanAwake((&fakeAwake{}).hold)
	wb, err := database.CreateWorkbench("acme", t.TempDir())
	require.NoError(t, err)
	live := upkeepSession(t, database, wb, t.TempDir())
	require.NoError(t, database.SetWatchmanInstruction("session", live, "keep"))
	require.NoError(t, database.SetWatchmanInstruction("session", 999, "gone"))
	require.NoError(t, database.SetWatchmanInstruction("target", 998, "gone"))

	d.phaseWatchmanUpkeep(context.Background())
	var n int
	require.NoError(t, database.QueryRow(`SELECT COUNT(*) FROM watchman_instructions`).Scan(&n))
	assert.Equal(t, 1, n)
	text, err := database.WatchmanInstruction("session", live)
	require.NoError(t, err)
	assert.Equal(t, "keep", text)
	assert.Contains(t, logs.String(), "2 instruction(s)")
}

// The upkeep drops the stall counts of sessions no longer handed over; an
// armed live session keeps its count (spec 2026-11-21-watchman-tuning §4b).
func TestWatchmanUpkeep_PrunesStallRows(t *testing.T) {
	d, database, logs, _ := newUpkeepDaemon(t)
	d.SetWatchmanAwake((&fakeAwake{}).hold)
	wb, err := database.CreateWorkbench("acme", t.TempDir())
	require.NoError(t, err)
	armed := upkeepSession(t, database, wb, t.TempDir())
	taken := upkeepSession(t, database, wb, t.TempDir())
	require.NoError(t, database.UpsertWatchmanArming(db.WatchmanArming{Scope: "session", RefID: armed, ArmedAt: time.Now(), ArmedBy: "cli"}))
	for _, s := range []int64{armed, taken} {
		require.NoError(t, database.UpsertWatchmanStall(db.WatchmanStallRow{SessionID: s, StoppedAt: time.Now(), Pings: 2}))
	}

	d.phaseWatchmanUpkeep(context.Background())
	st, err := database.WatchmanStall(armed)
	require.NoError(t, err)
	require.NotNil(t, st)
	assert.Equal(t, 2, st.Pings)
	st, err = database.WatchmanStall(taken)
	require.NoError(t, err)
	assert.Nil(t, st, "a session not handed over loses its count")
	assert.Contains(t, logs.String(), "1 stall count(s)")
}

// TestSubSession_TakesLinesAndKeepsAwake: a finished parent holds the Mac
// awake, and its sub-session in the sidecar with its hooks, while that one
// works. The lines' half is in internal/watchmanact, under the same name.
func TestSubSession_TakesLinesAndKeepsAwake(t *testing.T) {
	d, database, _, clk := newUpkeepDaemon(t)
	awake := &fakeAwake{}
	d.SetWatchmanAwake(awake.hold)
	var hooks []string
	d.SetWatchmanHooks(func(_ context.Context, worktree string) error {
		hooks = append(hooks, worktree)
		return nil
	})
	wb, err := database.CreateWorkbench("acme", t.TempDir())
	require.NoError(t, err)
	folder := t.TempDir()
	parent, child := upkeepSession(t, database, wb, t.TempDir()), upkeepSession(t, database, wb, folder)
	_, err = database.Exec(`UPDATE terminal_sessions SET parent_session_id = ? WHERE id = ?`, parent, child)
	require.NoError(t, err)
	armUpkeepSession(t, database, parent)
	finish := func(id int64) {
		t.Helper()
		_, err := database.Exec(`UPDATE terminal_sessions SET finished_at = '2026-11-18T01:00:00.000Z' WHERE id = ?`, id)
		require.NoError(t, err)
	}

	finish(parent)
	d.phaseWatchmanUpkeep(context.Background())
	assert.Equal(t, []string{WatchmanAwakeReason}, awake.holds)
	assert.Zero(t, awake.releases)
	assert.Equal(t, []string{folder}, hooks)
	sc, err := watchmanact.ReadSidecar(watchmanact.SidecarPath(d.config.WorkspaceDir()))
	require.NoError(t, err)
	assert.Equal(t, watchmanact.Sidecar{Sessions: []int64{child}, Worktrees: []string{folder}}, sc)

	finish(child)
	clk.advance(15*time.Minute, 15*time.Minute)
	d.phaseWatchmanUpkeep(context.Background())
	assert.Equal(t, 1, awake.releases, "nothing works any more")
	armed, err := database.ListWatchmanArming()
	require.NoError(t, err)
	assert.Empty(t, armed)
}

// An open check of a finished session ends with it; one of a session only
// taken back waits for it to be handed over again (WATCHMAN-04).
func TestWatchmanUpkeep_ClosesChecksOfEndedSessions(t *testing.T) {
	d, database, logs, _ := newUpkeepDaemon(t)
	d.SetWatchmanAwake((&fakeAwake{}).hold)
	wb, err := database.CreateWorkbench("acme", t.TempDir())
	require.NoError(t, err)
	ended := upkeepSession(t, database, wb, t.TempDir())
	taken := upkeepSession(t, database, wb, t.TempDir())
	ids := map[int64]int64{}
	for _, s := range []int64{ended, taken} {
		ids[s], _, err = database.QueueGuardCheck(db.GuardCall{WorkbenchID: wb, SessionID: s, Key: "k", Text: "make deploy", Question: "q", Limit: "unreadable"}, time.Now())
		require.NoError(t, err)
	}
	_, err = database.Exec(`UPDATE terminal_sessions SET finished_at = '2026-11-18T01:00:00.000Z' WHERE id = ?`, ended)
	require.NoError(t, err)

	d.phaseWatchmanUpkeep(context.Background())
	it, err := database.WatchmanItemByID(context.Background(), ids[ended])
	require.NoError(t, err)
	assert.Equal(t, []string{"done", "superseded", ""}, []string{it.State, it.Outcome, it.GuardText})
	it, err = database.WatchmanItemByID(context.Background(), ids[taken])
	require.NoError(t, err)
	assert.Equal(t, []string{"queued", "make deploy"}, []string{it.State, it.GuardText})
	assert.Contains(t, logs.String(), "1 open check(s)")
}

// The upkeep drops the Undo copies past their 38 s and the criterion events
// of goals that are gone; a fresh copy and a live goal's events stay.
func TestUpkeep_PrunesOldTakebacks(t *testing.T) {
	d, database, logs, clk := newUpkeepDaemon(t)
	d.SetWatchmanAwake((&fakeAwake{}).hold)
	wb, err := database.CreateWorkbench("acme", t.TempDir())
	require.NoError(t, err)
	old := upkeepSession(t, database, wb, t.TempDir())
	fresh := upkeepSession(t, database, wb, t.TempDir())
	require.NoError(t, database.WithTx(func(tx *sql.Tx) error {
		for id, age := range map[int64]time.Duration{old: db.WatchmanTakebackKeep + time.Second, fresh: db.WatchmanTakebackKeep - time.Second} {
			if err := db.SaveWatchmanTakebackTx(tx, id, db.WatchmanTakeback{Scope: "session", RefID: id, ArmedBy: "desktop", TakenAt: clk.wall.Add(-age)}); err != nil {
				return err
			}
		}
		return nil
	}))
	res, err := database.Exec(`INSERT INTO targets (text, period_start, period_end, project_id) VALUES ('acme', '2026-11-01', '2026-11-30', ?)`, wb)
	require.NoError(t, err)
	target, err := res.LastInsertId()
	require.NoError(t, err)
	_, err = watchmangoal.Set(context.Background(), database, watchmangoal.SetRequest{TargetID: target, Goal: "ship it", Criteria: []string{"a"}, By: "owner_ui"})
	require.NoError(t, err)
	_, err = database.Exec(`INSERT INTO watchman_criterion_events (target_id, criterion_id, at, verdict, by) VALUES (?, 99, '2026-11-18T00:00:00Z', 'open', 'owner_edit')`, target+50)
	require.NoError(t, err)

	d.phaseWatchmanUpkeep(context.Background())
	var left int64
	require.NoError(t, database.QueryRow(`SELECT session_id FROM watchman_takebacks`).Scan(&left))
	assert.Equal(t, fresh, left)
	var copies, events int
	require.NoError(t, database.QueryRow(`SELECT (SELECT COUNT(*) FROM watchman_takebacks), (SELECT COUNT(*) FROM watchman_criterion_events)`).Scan(&copies, &events))
	assert.Equal(t, 1, copies)
	assert.Equal(t, 1, events, "only the live goal's event stays")
	assert.Contains(t, logs.String(), "1 criterion event(s)")
}

// The saved owner's lines go after the arming rows of the same pass and wait
// while a Take back can be undone: at the first pass after the 38 s they go,
// though that pass also removes the Undo copy.
func TestUpkeep_PrunesOwnerLines(t *testing.T) {
	d, database, logs, clk := newUpkeepDaemon(t)
	d.SetWatchmanAwake((&fakeAwake{}).hold)
	wb, err := database.CreateWorkbench("acme", t.TempDir())
	require.NoError(t, err)
	s := upkeepSession(t, database, wb, t.TempDir())
	armUpkeepSession(t, database, s)
	saved, err := database.SaveOwnerLines(db.OwnerSession{SessionID: s, WorkbenchID: wb, Title: "acme", FirstSavedAt: clk.wall}, nil,
		[]db.OwnerLine{{Conv: "c1", EntryID: "e1", At: clk.wall, Text: "do not merge yet"}})
	require.NoError(t, err)
	require.True(t, saved)
	left := func() (n int) {
		t.Helper()
		d.phaseWatchmanUpkeep(context.Background())
		require.NoError(t, database.QueryRow(`SELECT COUNT(*) FROM watchman_owner_lines`).Scan(&n))
		return n
	}
	assert.Equal(t, 1, left(), "the session is handed over")

	_, err = database.Exec(`UPDATE terminal_sessions SET finished_at = '2026-11-18T01:00:00.000Z' WHERE id = ?`, s)
	require.NoError(t, err)
	require.NoError(t, database.WithTx(func(tx *sql.Tx) error {
		return db.SaveWatchmanTakebackTx(tx, s, db.WatchmanTakeback{Scope: "session", RefID: s, ArmedBy: "desktop", TakenAt: clk.wall})
	}))
	clk.advance(db.WatchmanTakebackKeep, db.WatchmanTakebackKeep)
	assert.Equal(t, 1, left(), "it can still be undone")
	clk.advance(time.Second, time.Second)
	assert.Zero(t, left())
	assert.Contains(t, logs.String(), "owner's lines of 1 session(s)")
	assert.NotContains(t, logs.String(), "do not merge")
}
