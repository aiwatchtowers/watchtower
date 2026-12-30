package watchmanact

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"watchtower/internal/askanswer"
	"watchtower/internal/db"
	"watchtower/internal/logredact"
	"watchtower/internal/workbenchfolders"
)

// restartEnv is a stallEnv whose target is armed and whose twin can stop and
// start sessions: the fake stop takes a session off the host, the fake start
// adds a live session on the target in the place it was asked for.
type restartEnv struct {
	*stallEnv
	mu          sync.Mutex
	stops       []int64
	places      []StartPlace
	stopErr     error
	startErr    error
	feedLines   []string
	feedErr     error
	feedCalls   int
	allowed     bool
	relaunch    bool
	afterStop   func()
	onLive      func() // runs inside LiveForTarget: the gap before the stop
	onStart     func() // runs once the new session's row is written, before its agent
	newSessions []int64
}

func newRestartEnv(t *testing.T) *restartEnv {
	t.Helper()
	e := &restartEnv{stallEnv: newStallEnv(t), allowed: true}
	e.must(e.db.UpsertWatchmanArming(db.WatchmanArming{Scope: "target", RefID: e.target, ArmedAt: stallT0.Add(-2 * time.Hour), ArmedBy: "cli"}))
	e.wire()
	return e
}

func (e *restartEnv) setLive(id int64, live bool) {
	e.port.mu.Lock()
	defer e.port.mu.Unlock()
	e.port.live[id] = live
}

// wire gives e's current twin the stop and start fakes (a rebuilt twin needs it again).
func (e *restartEnv) wire() {
	d := &e.twin.d
	d.Run = func(_ context.Context, _, name string, args ...string) ([]byte, error) {
		if name == "git" && len(args) > 0 && args[0] == "branch" {
			return []byte("wt/export\n"), nil
		}
		return nil, errors.New("unexpected command " + name)
	}
	d.AIAllowed = func() bool { e.mu.Lock(); defer e.mu.Unlock(); return e.allowed }
	d.Feed = func(context.Context, int64, int) ([]string, error) {
		e.mu.Lock()
		defer e.mu.Unlock()
		e.feedCalls++
		return e.feedLines, e.feedErr
	}
	d.StopSession = func(_ context.Context, id int64, launch uint64) error {
		e.mu.Lock()
		relaunch := e.relaunch
		e.mu.Unlock()
		if relaunch { // the owner relaunches in the gap before the stop
			e.port.mu.Lock()
			e.port.run = 2
			e.port.mu.Unlock()
		}
		e.port.mu.Lock()
		current := max(e.port.run, 1)
		e.port.mu.Unlock()
		if launch != current {
			return ErrRunChanged
		}
		e.mu.Lock()
		e.stops = append(e.stops, id)
		err, hook := e.stopErr, e.afterStop
		e.mu.Unlock()
		if err != nil {
			return err
		}
		e.setLive(id, false)
		if hook != nil {
			hook()
		}
		return nil
	}
	d.StartSessionIn = func(ctx context.Context, p StartPlace) (int64, error) {
		e.mu.Lock()
		e.places = append(e.places, p)
		startErr, onStart := e.startErr, e.onStart
		e.mu.Unlock()
		var folder any
		if p.FolderID != 0 {
			folder = p.FolderID
		}
		res, err := e.db.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path, agent_session_id, target_id, workbench_folder_id, parent_session_id)
			VALUES (?, ?, 'New session', ?, 'uuid2', ?, ?, NULLIF(?, 0))`, p.WorkbenchID, p.Agent, p.Dir, p.TargetID, folder, p.ParentSessionID)
		e.must(err)
		id, _ := res.LastInsertId()
		if startErr == nil {
			e.must(e.db.WithTx(func(tx *sql.Tx) error { return db.LinkWatchmanStartTx(ctx, tx, id) }))
		}
		if onStart != nil {
			onStart()
		}
		if p.BeforeLaunch != nil && startErr == nil {
			startErr = p.BeforeLaunch(ctx, id)
		}
		if startErr != nil {
			_, err := e.db.Exec(`UPDATE terminal_sessions SET agent_error = 'launch refused', agent_failed_at = ? WHERE id = ?`, db.AgentStateStamp(stallT0), id)
			e.must(err)
			return id, startErr // a row that failed to launch
		}
		e.setLive(id, true)
		e.mu.Lock()
		e.newSessions = append(e.newSessions, id)
		e.mu.Unlock()
		return id, nil
	}
	d.StartSession = func(context.Context, int64, int64, string) (int64, error) {
		e.t.Error("a restart used the unplaced start")
		return 0, errors.New("unplaced")
	}
	d.LiveForTarget = func(_ context.Context, target, except int64) ([]int64, error) {
		e.mu.Lock()
		hook := e.onLive
		e.mu.Unlock()
		if hook != nil {
			hook()
		}
		rows, err := e.db.Query(`SELECT id FROM terminal_sessions WHERE target_id = ?`, target)
		e.must(err)
		defer rows.Close()
		var ids []int64
		for rows.Next() {
			var id int64
			e.must(rows.Scan(&id))
			ids = append(ids, id)
		}
		e.must(rows.Err())
		e.port.mu.Lock()
		defer e.port.mu.Unlock()
		return slices.DeleteFunc(ids, func(id int64) bool { return !e.port.live[id] || id == except }), nil
	}
}

func (e *restartEnv) stopped() []int64 {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]int64(nil), e.stops...)
}

func (e *restartEnv) placed() []StartPlace {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]StartPlace(nil), e.places...)
}

// stalledAfterThreePings drives the first session through three pings and
// returns the time the decision's stop is stamped at.
func (e *restartEnv) stalledAfterThreePings() time.Time {
	at := stallT0
	for i := 0; i < StallMaxPings; i++ {
		at = e.pingCycle(at.Add(time.Second))
	}
	require.Len(e.t, e.port.delivered(), StallMaxPings)
	return at.Add(time.Second)
}

// decide stops the agent at `at` and runs the check that decides.
func (e *restartEnv) decide(at time.Time) time.Time {
	e.stop(at)
	e.check(at.Add(StallAfter))
	return at.Add(StallAfter)
}

// cycleFor is pingCycle for session id.
func (e *restartEnv) cycleFor(id int64, at time.Time) time.Time {
	e.t.Helper()
	_, err := e.db.Exec(`UPDATE terminal_sessions SET agent_state = 'waiting', agent_state_at = ?, agent_background = NULL,
		agent_background_at = NULL, agent_background_shells = NULL WHERE id = ?`, db.AgentStateStamp(at), id)
	e.must(err)
	e.check(at.Add(StallAfter))
	return at.Add(StallAfter)
}

func (e *restartEnv) rowOf(id int64) *db.WatchmanStallRow {
	e.t.Helper()
	st, err := e.db.WatchmanStall(id)
	e.must(err)
	return st
}

func (e *restartEnv) parkedReason() string {
	e.t.Helper()
	var reason string
	e.must(e.db.QueryRow(`SELECT park_reason FROM watchman_items WHERE kind = 'stall'`).Scan(&reason))
	return reason
}

func (e *restartEnv) stallItemCount() int {
	var n int
	e.must(e.db.QueryRow(`SELECT COUNT(*) FROM watchman_items WHERE kind = 'stall'`).Scan(&n))
	return n
}

func (e *restartEnv) finished(id int64) bool {
	var n int
	e.must(e.db.QueryRow(`SELECT COUNT(*) FROM terminal_sessions WHERE id = ? AND finished_at IS NOT NULL`, id).Scan(&n))
	return n == 1
}

func (e *restartEnv) startRows() (n int) {
	e.must(e.db.QueryRow(`SELECT COUNT(*) FROM watchman_starts WHERE cause = 'restart'`).Scan(&n))
	return n
}

func (e *restartEnv) disarmAll() {
	_, err := e.db.DeleteWatchmanArming("target", e.target)
	e.must(err)
	_, err = e.db.DeleteWatchmanArming("session", e.session)
	e.must(err)
}

func (e *restartEnv) capCards() (n int) {
	e.must(e.db.QueryRow(`SELECT COUNT(*) FROM watchman_items WHERE kind = 'drive' AND outcome = 'parked'`).Scan(&n))
	return n
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

func TestStall_RestartsOnceThenParks(t *testing.T) {
	e := newRestartEnv(t)
	e.feedLines = []string{"agent: running the tests", "owner: go on"}
	at := e.decide(e.stalledAfterThreePings())
	require.Equal(t, []int64{e.session}, e.stopped())
	require.Len(t, e.placed(), 1)
	require.Zero(t, e.stallItemCount(), "a restart made is no card")
	p := e.placed()[0]
	require.Equal(t, e.target, p.TargetID)
	require.Contains(t, p.Brief, "Target #"+itoa(e.target))
	require.Contains(t, p.Brief, "Branch: wt/export")
	require.Contains(t, p.Brief, "Worktree: /tmp/acme")
	require.Contains(t, p.Brief, "agent: running the tests")
	require.True(t, strings.HasSuffix(p.Brief, "The previous session stopped and did not continue after 3 pings; pick up from the branch's state."))
	require.Equal(t, 1, e.feedCalls, "the brief is built once")
	newID := e.newSessions[0]
	require.Equal(t, e.session, e.rowOf(newID).RestartedFrom, "the replacement's row names the session it replaced")
	require.Empty(t, e.rowOf(e.session).LastDelivery, "the owed marker is cleared")
	require.True(t, e.finished(e.session), "the stalled session is ended")
	armed, err := e.db.WatchmanSessionArmed(e.session)
	e.must(err)
	require.False(t, armed, "and left the armed list")

	// The replacement stalls too: three pings, then it parks, nothing more is stopped.
	for i := 0; i < StallMaxPings; i++ {
		at = e.cycleFor(newID, at.Add(time.Second))
	}
	e.cycleFor(newID, at.Add(time.Second))
	require.Equal(t, []int64{e.session}, e.stopped(), "a restart is not restarted")
	require.Len(t, e.placed(), 1)
	require.Equal(t, 1, e.stallItemCount())
	require.Equal(t, StallReason, e.parkedReason())
}

func TestStall_RestartedSessionFoundThroughStartsWhenRowLost(t *testing.T) {
	e := newRestartEnv(t)
	at := e.decide(e.stalledAfterThreePings())
	newID := e.newSessions[0]
	e.must(e.db.DeleteWatchmanStall(newID)) // the seed write was lost
	for i := 0; i < StallMaxPings; i++ {
		at = e.cycleFor(newID, at.Add(time.Second))
	}
	e.cycleFor(newID, at.Add(time.Second))
	require.Len(t, e.stopped(), 1)
	require.Equal(t, StallReason, e.parkedReason())
}

// The replacement starts in the stalled session's own worktree and of its
// kind; the stop tears nothing down.
func TestStall_RestartKeepsWorktree(t *testing.T) {
	e := newRestartEnv(t)
	e.must(func() error {
		_, err := e.db.Exec(`UPDATE terminal_sessions SET kind = 'codex' WHERE id = ?`, e.session)
		return err
	}())
	e.decide(e.stalledAfterThreePings())
	require.Len(t, e.placed(), 1)
	require.Equal(t, "/tmp/acme", e.placed()[0].Dir, "the replacement starts in the old worktree")
	require.Equal(t, "codex", e.placed()[0].Agent, "of the old session's kind")
	require.Equal(t, e.wb, e.placed()[0].WorkbenchID)
	var folder string
	e.must(e.db.QueryRow(`SELECT folder_path FROM terminal_sessions WHERE id = ?`, e.session).Scan(&folder))
	require.Equal(t, "/tmp/acme", folder, "the ended session keeps its worktree")
	require.Equal(t, []int64{e.session}, e.stopped(), "the stop is the only teardown the twin has")
}

func TestStall_RestartCountsAgainstCap(t *testing.T) {
	e := newRestartEnv(t)
	e.decide(e.stalledAfterThreePings())
	n, err := e.db.CountWatchmanStarts(e.target, stallT0.Add(-time.Hour))
	e.must(err)
	require.Equal(t, 1, n)
}

// At the cap the start path's one card stands for the stall: no stall card,
// the row closed, nothing stopped.
func TestStall_AtCapWritesOneCardAndNoStop(t *testing.T) {
	e := newRestartEnv(t)
	for i := 0; i < MaxStartsPerDay; i++ {
		_, ok, err := e.db.ClaimWatchmanStart(context.Background(), db.WatchmanStart{TargetID: e.target, Cause: db.WatchmanStartDrive,
			StartedAt: stallT0}, MaxStartsPerDay, stallT0.Add(-startWindow))
		e.must(err)
		require.True(t, ok)
	}
	e.decide(e.stalledAfterThreePings())
	require.Empty(t, e.stopped())
	require.Empty(t, e.placed())
	require.Zero(t, e.stallItemCount(), "one card per cause")
	require.Equal(t, 1, e.capCards())
	require.NotNil(t, e.row().ParkedAt, "the stall row is closed: no more pings")
	var card string
	e.must(e.db.QueryRow(`SELECT park_reason FROM watchman_items WHERE kind = 'drive'`).Scan(&card))
	require.Equal(t, "the target keeps restarting — last cause: stalled session #"+itoa(e.session), card)
}

// The cap park re-reads the count and finds it below the cap (a start left
// the window meanwhile): no cap card, no stall card, the stall stays open,
// and the next tick restarts.
func TestStall_CapRecheckUnderCapRetriesNextTick(t *testing.T) {
	e := newRestartEnv(t)
	for i := 0; i < MaxStartsPerDay; i++ {
		_, ok, err := e.db.ClaimWatchmanStart(context.Background(), db.WatchmanStart{TargetID: e.target, Cause: db.WatchmanStartDrive,
			StartedAt: stallT0}, MaxStartsPerDay, stallT0.Add(-startWindow))
		e.must(err)
		require.True(t, ok)
	}
	beforeCapPark = func() {
		_, err := e.db.Exec(`DELETE FROM watchman_starts WHERE id = (SELECT MAX(id) FROM watchman_starts)`)
		e.must(err)
	}
	t.Cleanup(func() { beforeCapPark = func() {} })
	at := e.decide(e.stalledAfterThreePings())
	beforeCapPark = func() {}
	require.Empty(t, e.stopped())
	require.Empty(t, e.placed())
	require.Zero(t, e.capCards(), "no cap card")
	require.Zero(t, e.stallItemCount(), "no stall card")
	require.Nil(t, e.row().ParkedAt, "the stall stays open")

	e.check(at.Add(time.Second))
	require.Equal(t, []int64{e.session}, e.stopped(), "the next tick restarts")
	require.Len(t, e.placed(), 1)
	require.Zero(t, e.stallItemCount())
}

// The second cap check, inside the start after the stop, finds the cap
// changed on fresh reads: the stall is not parked, the owed-restart marker
// stays, and the next tick starts the replacement.
func TestStall_StaleCapAfterStopKeepsTheMarker(t *testing.T) {
	e := newRestartEnv(t)
	claim := func() {
		_, ok, err := e.db.ClaimWatchmanStart(context.Background(), db.WatchmanStart{TargetID: e.target, Cause: db.WatchmanStartDrive,
			StartedAt: stallT0}, MaxStartsPerDay, stallT0.Add(-startWindow))
		e.must(err)
		require.True(t, ok)
	}
	for i := 0; i < MaxStartsPerDay-1; i++ {
		claim()
	}
	afterRestartPlace = func() { claim() } // the 10th start lands after the first check
	beforeCapPark = func() {               // and leaves the window before the park re-reads
		_, err := e.db.Exec(`DELETE FROM watchman_starts WHERE id = (SELECT MAX(id) FROM watchman_starts)`)
		e.must(err)
	}
	t.Cleanup(func() { afterRestartPlace, beforeCapPark = func() {}, func() {} })
	at := e.decide(e.stalledAfterThreePings())
	afterRestartPlace, beforeCapPark = func() {}, func() {}
	require.Equal(t, []int64{e.session}, e.stopped())
	require.Empty(t, e.placed())
	require.Zero(t, e.capCards())
	require.Zero(t, e.stallItemCount(), "the stall is not parked")
	require.Equal(t, stallRestarting, e.row().LastDelivery, "the owed-restart marker stays")

	e.check(at.Add(time.Second))
	require.Len(t, e.placed(), 1, "the next tick starts the replacement")
	require.Zero(t, e.stallItemCount())
	require.True(t, e.finished(e.session))
}

// The replacement's claim finds the target's armed target changed (its own
// arming taken back and the target moved under armed R3 after the start's
// live check, so its nearest armed target is R3 now): the stall is not
// parked, the owed-restart marker stays, and the next tick restarts.
func TestStall_ClaimMovedKeepsTheMarker(t *testing.T) {
	e := newRestartEnv(t)
	r3 := db.SeedTestWorkbenchTarget(t, e.db, e.wb, sql.NullInt64{}, "root 3")
	e.must(e.db.UpsertWatchmanArming(db.WatchmanArming{Scope: "target", RefID: r3, ArmedAt: stallT0, ArmedBy: "cli"}))
	calls := 0
	e.onLive = func() {
		calls++
		if calls == 2 { // inside the replacement's start, after its live check reads the old armed target
			_, err := e.db.Exec(`UPDATE targets SET parent_id = ? WHERE id = ?`, r3, e.target)
			e.must(err)
			_, err = e.db.DeleteWatchmanArming("target", e.target)
			e.must(err)
		}
	}
	at := e.decide(e.stalledAfterThreePings())
	e.onLive = nil
	require.Equal(t, 2, calls, "the decision's check and the start's")
	require.Equal(t, []int64{e.session}, e.stopped())
	require.Empty(t, e.placed())
	require.Zero(t, e.stallItemCount(), "the stall is not parked")
	require.Equal(t, stallRestarting, e.row().LastDelivery, "the owed-restart marker stays")
	require.Zero(t, e.startRows(), "no claim was written")

	e.check(at.Add(time.Second))
	require.Len(t, e.placed(), 1, "the next tick restarts under R3")
	require.Zero(t, e.stallItemCount())
}

// Retries spent for the restart: the start-failure card stands for the stall.
func TestStall_RetriesSpentWritesOneCardAndNoStop(t *testing.T) {
	e := newRestartEnv(t)
	for i := 0; i < MaxAttempts; i++ {
		_, ok, err := e.db.ClaimWatchmanStart(context.Background(), db.WatchmanStart{TargetID: e.target, Cause: db.WatchmanStartRestart,
			StartedAt: stallT0}, MaxStartsPerDay, stallT0.Add(-startWindow))
		e.must(err)
		require.True(t, ok)
	}
	e.decide(e.stalledAfterThreePings())
	require.Empty(t, e.stopped())
	require.Zero(t, e.stallItemCount())
	require.Equal(t, 1, e.capCards())
	require.NotNil(t, e.row().ParkedAt)
}

func TestStall_UnarmedNoRestart(t *testing.T) {
	e := newRestartEnv(t)
	at := e.stalledAfterThreePings()
	_, err := e.db.DeleteWatchmanArming("target", e.target)
	e.must(err)
	e.decide(at)
	require.Empty(t, e.stopped())
	require.Empty(t, e.placed())
	require.Equal(t, StallReason, e.parkedReason())
}

func TestStall_DisarmedMidwayStartsNothingAndWritesNoCard(t *testing.T) {
	e := newRestartEnv(t)
	e.afterStop = e.disarmAll // Take back between the stop and the start
	e.decide(e.stalledAfterThreePings())
	require.Len(t, e.stopped(), 1)
	require.Empty(t, e.placed())
	require.Zero(t, e.stallItemCount(), "nothing acts for a taken-back session")
}

func TestStall_DisarmedBeforeTheStopStopsNothing(t *testing.T) {
	e := newRestartEnv(t)
	e.onLive = e.disarmAll // between canStart's arming read and the stop
	e.decide(e.stalledAfterThreePings())
	require.Empty(t, e.stopped())
	require.Empty(t, e.placed())
	require.Zero(t, e.stallItemCount())
}

// The agent goes on between the decision and the stop: nothing is stopped.
func TestStall_ResumedBeforeTheStopStopsNothing(t *testing.T) {
	e := newRestartEnv(t)
	e.onLive = func() { e.state("working", e.clock()) }
	e.decide(e.stalledAfterThreePings())
	require.Empty(t, e.stopped())
	require.Empty(t, e.placed())
	require.Zero(t, e.startRows(), "no start was claimed")
}

// The run the decision saw is gone (a new run began): it is not stopped.
func TestStall_NewRunBeforeTheStopStopsNothing(t *testing.T) {
	e := newRestartEnv(t)
	e.onLive = func() { e.port.mu.Lock(); e.port.run = 2; e.port.mu.Unlock() }
	e.decide(e.stalledAfterThreePings())
	require.Empty(t, e.stopped())
	require.Empty(t, e.placed())
}

// Background AI paused: nothing is stopped or started and no start attempt
// is spent; the decision comes again once it is allowed.
func TestStall_PausedAIWaits(t *testing.T) {
	e := newRestartEnv(t)
	e.allowed = false
	at := e.decide(e.stalledAfterThreePings())
	require.Empty(t, e.stopped())
	require.Zero(t, e.startRows())
	require.Zero(t, e.stallItemCount())
	e.mu.Lock()
	e.allowed = true
	e.mu.Unlock()
	e.check(at.Add(time.Minute))
	require.Len(t, e.stopped(), 1)
	require.Len(t, e.placed(), 1)
}

// An owed restart (the run gone) waits while background AI is paused too.
func TestStall_PausedAIHoldsAnOwedRestart(t *testing.T) {
	e := newRestartEnv(t)
	at := e.stalledAfterThreePings()
	e.markOwed()
	e.setLive(e.session, false)
	e.allowed = false
	e.check(at)
	require.Empty(t, e.placed())
	require.Zero(t, e.startRows())
	e.mu.Lock()
	e.allowed = true
	e.mu.Unlock()
	e.check(at.Add(time.Minute))
	require.Len(t, e.placed(), 1)
}

func (e *restartEnv) markOwed() {
	st := e.row()
	st.LastDelivery = stallRestarting
	e.must(e.db.UpsertWatchmanStall(*st))
}

func TestStall_NoTargetParksWithoutStop(t *testing.T) {
	e := newRestartEnv(t)
	_, err := e.db.Exec(`UPDATE terminal_sessions SET target_id = NULL WHERE id = ?`, e.session)
	e.must(err)
	e.decide(e.stalledAfterThreePings())
	require.Empty(t, e.stopped())
	require.Empty(t, e.placed())
	require.Equal(t, StallReason, e.parkedReason())
}

func TestStall_CannotStartParksWithoutStop(t *testing.T) {
	e := newRestartEnv(t)
	at := e.stalledAfterThreePings()
	// A restart on the target failed just now: the retry rule holds the next.
	id, ok, err := e.db.ClaimWatchmanStart(context.Background(), db.WatchmanStart{TargetID: e.target, Cause: db.WatchmanStartRestart, StartedAt: at},
		MaxStartsPerDay, at.Add(-startWindow))
	e.must(err)
	require.True(t, ok)
	e.must(e.db.FailWatchmanStart(id, 0))
	e.decide(at)
	require.Empty(t, e.stopped())
	require.Empty(t, e.placed())
	require.Equal(t, StallReason, e.parkedReason())
	require.Zero(t, e.feedCalls, "no brief for a start that cannot be made")
}

// Other live sessions of the goal, past parallel_sessions too, do not hold a
// restart: it takes its own session's place.
func TestStall_RestartsBesideOtherLiveSessions(t *testing.T) {
	e := newRestartEnv(t)
	for range 3 {
		e.setLive(e.addSession(), true)
	}
	e.decide(e.stalledAfterThreePings())
	require.Equal(t, []int64{e.session}, e.stopped())
	require.Len(t, e.placed(), 1)
}

func (e *restartEnv) addSession() int64 {
	res, err := e.db.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path, agent_session_id, target_id)
		VALUES (?, 'claude', 'Other', '/tmp/acme', 'uuid3', ?)`, e.wb, e.target)
	e.must(err)
	id, _ := res.LastInsertId()
	return id
}

// A live session of another target does not stop the restart.
func TestStall_OtherTargetsSessionDoesNotBlock(t *testing.T) {
	e := newRestartEnv(t)
	res, err := e.db.Exec(`INSERT INTO targets (text, level, custom_label, period_start, period_end, source_type, project_id)
		VALUES ('Another', 'custom', 'project', '2026-11-21', '2026-11-21', 'chat', ?)`, e.wb)
	e.must(err)
	otherTarget, _ := res.LastInsertId()
	res, err = e.db.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path, agent_session_id, target_id)
		VALUES (?, 'claude', 'Other', '/tmp/acme', 'uuid4', ?)`, e.wb, otherTarget)
	e.must(err)
	other, _ := res.LastInsertId()
	e.setLive(other, true)
	e.decide(e.stalledAfterThreePings())
	require.Len(t, e.placed(), 1)
}

// A restart refused with git's words (a logredact.DetailError) parks with
// the whole reason on the owner's card (#2568).
func TestStall_StartFailureParkKeepsTheFullReason(t *testing.T) {
	e := newRestartEnv(t)
	e.startErr = logredact.Errorf("the session's worktree could not be made: %s", logredact.Text("/planted-dir/planted-file"))
	var logged bytes.Buffer
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	e.decide(e.stalledAfterThreePings())
	require.Contains(t, e.parkedReason(), "/planted-dir/planted-file")
	require.Contains(t, logged.String(), "parked for the owner", "the park is logged")
	require.NotContains(t, logged.String(), "planted", "FILES-01: the daemon log names no path")
}

func TestStall_StartFailsAfterStopParks(t *testing.T) {
	e := newRestartEnv(t)
	e.startErr = errors.New("host refused")
	e.decide(e.stalledAfterThreePings())
	require.Len(t, e.stopped(), 1)
	require.Equal(t, "The agent stalled and the restart failed: "+
		"watchman start on target "+itoa(e.target)+" failed (try 1 of 3): host refused", e.parkedReason())
	var failed int
	e.must(e.db.QueryRow(`SELECT failed FROM watchman_starts WHERE cause = 'restart'`).Scan(&failed))
	require.Equal(t, 1, failed, "the claim records that its launch failed")
	require.Empty(t, e.rowOf(e.session).LastDelivery)
	require.NotNil(t, e.rowOf(e.session).ParkedAt)
	require.False(t, e.finished(e.session), "the old session stays for the card")
	// The launch that failed after its row existed is still linked to its claim.
	var sid int64
	e.must(e.db.QueryRow(`SELECT session_id FROM watchman_starts WHERE cause = 'restart'`).Scan(&sid))
	require.NotZero(t, sid)
}

func TestStall_StopFailsParks(t *testing.T) {
	e := newRestartEnv(t)
	e.stopErr = errors.New("no such run")
	e.decide(e.stalledAfterThreePings())
	require.Len(t, e.stopped(), 1)
	require.Empty(t, e.placed())
	require.Equal(t, StallReason+" (stopping it failed: no such run)", e.parkedReason())
	require.Empty(t, e.rowOf(e.session).LastDelivery)
}

// Another start under the same armed target is under way while the agent is
// being stopped (it holds the start lock): the restart stays owed with no
// card, and the next tick makes the one replacement.
func TestStall_AnotherStartUnderWayKeepsTheRestartOwed(t *testing.T) {
	e := newRestartEnv(t)
	e.afterStop = func() { e.twin.targetStarts.Store(e.target, true) }
	at := e.decide(e.stalledAfterThreePings())
	require.Len(t, e.stopped(), 1)
	for i := range 3 { // reconcileRestart meets it too
		require.Empty(t, e.placed())
		require.Zero(t, e.stallItemCount(), "nothing is parked")
		require.Equal(t, stallRestarting, e.rowOf(e.session).LastDelivery, "the marker stays")
		e.check(at.Add(time.Duration(i+1) * time.Minute))
	}
	e.twin.targetStarts.Delete(e.target)
	e.check(at.Add(4 * time.Minute))
	e.check(at.Add(5 * time.Minute))
	require.Len(t, e.placed(), 1, "one replacement")
	require.Len(t, e.stopped(), 1)
	require.Zero(t, e.stallItemCount())
}

// A replacement that cannot be prepared after the stop holds the place for
// WatchmanStartInFlight at most: then the stall parks with the reason.
func TestStall_ReplacementNeverPreparedParks(t *testing.T) {
	for _, c := range []struct {
		name, reason string
		spoil        func(e *restartEnv)
	}{
		{"the parent is stuck in deletion", "being removed", func(e *restartEnv) {
			_, err := e.db.Exec(`UPDATE terminal_sessions SET delete_requested_at = ? WHERE id =
				(SELECT parent_session_id FROM terminal_sessions WHERE id = ?)`, stallT0.Format(time.RFC3339), e.session)
			e.must(err)
		}},
		{"the carried asks cannot be read", "owner_asks", func(e *restartEnv) {
			_, err := e.db.Exec(`ALTER TABLE owner_asks RENAME TO owner_asks_hidden`)
			e.must(err)
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newRestartEnv(t)
			e.makeSub()
			at := e.stalledAfterThreePings()
			e.markOwed() // stopped; the replacement is owed
			e.setLive(e.session, false)
			c.spoil(e)
			e.check(at)
			e.check(at.Add(db.WatchmanStartInFlight - time.Second))
			require.Zero(t, e.stallItemCount(), "still owed")
			require.Equal(t, stallRestarting, e.rowOf(e.session).LastDelivery)

			e.check(at.Add(db.WatchmanStartInFlight))
			require.Empty(t, e.placed())
			require.Contains(t, e.parkedReason(), "The agent stalled and the restart failed: ")
			require.Contains(t, e.parkedReason(), c.reason)
			require.Empty(t, e.rowOf(e.session).LastDelivery, "its place is free")
			require.NotNil(t, e.rowOf(e.session).ParkedAt)
		})
	}
}

// The time failed tries are counted over starts anew after a pause of
// background AI: nothing was tried meanwhile.
func TestStall_PausedAIRestartsTheCountOfFailedTries(t *testing.T) {
	for _, inRead := range []bool{false, true} { // the pause comes before the tick, or while it reads the host
		t.Run("during the host read "+strconv.FormatBool(inRead), func(t *testing.T) {
			e := newRestartEnv(t)
			at := e.stalledAfterThreePings()
			e.markOwed()
			e.setLive(e.session, false)
			_, err := e.db.Exec(`ALTER TABLE owner_asks RENAME TO owner_asks_hidden`)
			e.must(err)
			allow := func(on bool) {
				e.mu.Lock()
				defer e.mu.Unlock()
				e.allowed = on
			}
			e.check(at)
			if inRead {
				read := e.twin.d.Live
				e.twin.d.Live = func(ctx context.Context, id int64) (askanswer.LiveRun, bool, error) {
					allow(false)
					return read(ctx, id)
				}
				e.check(at.Add(time.Minute))
				e.twin.d.Live = read
			} else {
				allow(false)
				e.check(at.Add(time.Minute))
			}
			allow(true)
			at = at.Add(15 * time.Minute)
			e.check(at)
			e.check(at.Add(db.WatchmanStartInFlight - time.Second))
			require.Zero(t, e.stallItemCount(), "still owed")
			require.Equal(t, stallRestarting, e.rowOf(e.session).LastDelivery)
			e.check(at.Add(db.WatchmanStartInFlight))
			require.Equal(t, 1, e.stallItemCount())
			require.Empty(t, e.rowOf(e.session).LastDelivery)
		})
	}
}

// The agent moved from the worktree it was started in to another and is
// stopped, its restart owed: the first one is free for a fix. While git cannot
// tell where the agent works, no replacement starts (it would start in the
// first one, beside that fix) and both are held. Git back, it starts where the
// agent worked; never back, the stall parks.
func TestStall_OwedRestartWaitsUntilItsPlaceIsKnown(t *testing.T) {
	for _, back := range []bool{true, false} {
		t.Run("git back "+strconv.FormatBool(back), func(t *testing.T) {
			home, wts := realDir(t, t.TempDir()), realDir(t, t.TempDir())
			gitInit(t, home)
			started, moved := filepath.Join(wts, "a"), filepath.Join(wts, "b")
			gitCmd(t, home, "worktree", "add", "-q", "-b", "a", started)
			gitCmd(t, home, "worktree", "add", "-q", "-b", "b", moved)
			config := filepath.Join(home, ".git", "config")
			good, err := os.ReadFile(config)
			require.NoError(t, err)

			e := newRestartEnv(t)
			_, err = e.db.Exec(`UPDATE projects SET folder_path = ? WHERE id = ?`, home, e.wb)
			e.must(err)
			_, err = e.db.Exec(`UPDATE terminal_sessions SET folder_path = ?, agent_cwd = ?, agent_cwd_at = ? WHERE id = ?`,
				started, moved, db.AgentStateStamp(stallT0), e.session)
			e.must(err)
			e.folder = started
			at := e.stalledAfterThreePings()
			e.markOwed()
			e.setLive(e.session, false)
			fixIn := func(dir string) error {
				return e.twin.fixPlaceTaken(context.Background(), StartReq{Dir: dir}, at)
			}
			require.NoError(t, fixIn(started), "a fix may start there")
			require.Error(t, fixIn(moved))

			e.must(os.WriteFile(config, []byte("[broken"), 0o600)) // every git command fails
			e.check(at)
			require.Empty(t, e.placed(), "no start beside the fix")
			require.Equal(t, stallRestarting, e.rowOf(e.session).LastDelivery)
			require.Error(t, fixIn(started))
			require.Error(t, fixIn(moved))
			if back {
				e.must(os.WriteFile(config, good, 0o600))
				e.check(at.Add(time.Minute))
				require.Len(t, e.placed(), 1)
				require.Equal(t, moved, e.placed()[0].Dir)
				require.Zero(t, e.stallItemCount())
				return
			}
			e.check(at.Add(db.WatchmanStartInFlight - time.Second))
			require.Zero(t, e.stallItemCount(), "still owed")
			e.check(at.Add(db.WatchmanStartInFlight))
			require.Empty(t, e.placed())
			require.Equal(t, 1, e.stallItemCount())
			require.Contains(t, e.parkedReason(), "The agent stalled and the restart failed: resolving the agent's directory")
			require.NoError(t, fixIn(moved), "its place is free")
		})
	}
}

// The session host cannot be read for longer than the whole window, with
// background AI paused or not. An outage is no failed try: it parks nothing by
// itself. Alone it stops the count (the minute that failed before it still
// counts, so an unsteady host does not hold the place for ever); with the pause
// the count starts anew.
func TestStall_HostOutageIsNoFailedTry(t *testing.T) {
	for _, c := range []struct {
		name   string
		paused bool
		left   time.Duration // from the recovery to the park
	}{
		{"host alone", false, db.WatchmanStartInFlight - time.Minute},
		{"AI paused too", true, db.WatchmanStartInFlight},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newRestartEnv(t)
			at := e.stalledAfterThreePings()
			e.markOwed()
			e.setLive(e.session, false)
			_, err := e.db.Exec(`ALTER TABLE owner_asks RENAME TO owner_asks_hidden`)
			e.must(err)
			outage := func(on bool) {
				e.port.mu.Lock()
				e.port.liveErr = nil
				if on {
					e.port.liveErr = errors.New("session-host unreachable")
				}
				e.port.mu.Unlock()
				e.mu.Lock()
				e.allowed = !on || !c.paused
				e.mu.Unlock()
			}
			e.check(at) // the first failed try
			outage(true)
			e.check(at.Add(time.Minute))
			e.check(at.Add(2 * time.Minute))
			outage(false)
			at = at.Add(20 * time.Minute)
			e.check(at)
			e.check(at.Add(c.left - time.Second))
			require.Zero(t, e.stallItemCount(), "still owed")
			require.Equal(t, stallRestarting, e.rowOf(e.session).LastDelivery)
			e.check(at.Add(c.left))
			require.Equal(t, 1, e.stallItemCount())
			require.Empty(t, e.rowOf(e.session).LastDelivery)
		})
	}
}

// The target is deleted while its session's restart is owed: no replacement
// can come, so the next tick gives the checkout back, also while background AI
// is paused. A stopped agent parks for the owner; one whose run is still live
// goes on under the normal watch.
func TestStall_TargetRemovedRetiresAnOwedRestart(t *testing.T) {
	for _, live := range []bool{false, true} {
		t.Run("run live "+strconv.FormatBool(live), func(t *testing.T) {
			e := newRestartEnv(t)
			at := e.stalledAfterThreePings()
			e.markOwed()
			e.setLive(e.session, live)
			e.allowed = false
			fixInItsCheckout := func() error {
				e.setLive(e.session, false)
				defer e.setLive(e.session, live)
				return e.twin.fixPlaceTaken(context.Background(), StartReq{Dir: "/tmp/acme"}, at)
			}
			_, err := e.db.Exec(`DELETE FROM targets WHERE id = ?`, e.target)
			e.must(err)
			require.Error(t, fixInItsCheckout(), "owed")

			e.check(at)
			require.Empty(t, e.rowOf(e.session).LastDelivery)
			require.NoError(t, fixInItsCheckout())
			require.Empty(t, e.placed())
			if live {
				require.Zero(t, e.stallItemCount())
				return
			}
			require.Equal(t, "The agent stalled and the restart failed: its target was removed", e.parkedReason())
			e.check(at.Add(time.Minute))
			require.Equal(t, 1, e.stallItemCount(), "one card")
		})
	}
}

// The replacement launched but its claim can never be marked made: the
// completion (which marks it in its own transaction) does not settle, so the
// replacement is never an unrecorded restart; the marker stays and the next
// tick parks the stall as an unconfirmed start, the old session not ended.
func TestStall_StartedButNeverMarkedParksAsUnconfirmed(t *testing.T) {
	e := newRestartEnv(t)
	_, err := e.db.Exec(`CREATE TRIGGER no_mark BEFORE UPDATE OF ok ON watchman_starts BEGIN SELECT RAISE(ABORT, 'no mark'); END`)
	e.must(err)
	at := e.decide(e.stalledAfterThreePings())
	require.Len(t, e.placed(), 1)
	newID := e.newSessions[0]
	require.Zero(t, e.stallItemCount())
	require.Equal(t, stallRestarting, e.rowOf(e.session).LastDelivery, "the marker stays")
	require.Nil(t, e.rowOf(newID), "nothing linked")
	require.False(t, e.finished(e.session))
	e.check(at.Add(time.Minute))
	require.Len(t, e.placed(), 1, "no second start")
	require.Equal(t, "The agent stalled and the restart failed: "+unconfirmedStart, e.parkedReason())
	require.False(t, e.finished(e.session))
}

// A completed restart is recorded on its claim (ok, the replacement's id),
// which keeps the replacement from ever being restarted itself.
func TestStall_CompletedRestartIsRecordedOnTheClaim(t *testing.T) {
	e := newRestartEnv(t)
	e.decide(e.stalledAfterThreePings())
	newID := e.newSessions[0]
	var ok, sid int64
	e.must(e.db.QueryRow(`SELECT ok, session_id FROM watchman_starts WHERE cause = 'restart' AND replaces_session_id = ?`, e.session).Scan(&ok, &sid))
	require.Equal(t, int64(1), ok)
	require.Equal(t, newID, sid)
	by, err := e.db.WatchmanStartedByRestart(newID)
	e.must(err)
	require.True(t, by)
}

// A claim with no outcome while the old session's run is live again (the
// owner relaunched it after the stop): parked as unconfirmed, nothing stopped.
func TestStall_ClaimWithoutOutcomeAndALiveRunParksWithoutStopping(t *testing.T) {
	e := newRestartEnv(t)
	at := e.stalledAfterThreePings()
	e.markOwed()
	_, ok, err := e.db.ClaimWatchmanStart(context.Background(), db.WatchmanStart{TargetID: e.target, Cause: db.WatchmanStartRestart,
		StartedAt: at, Replacing: e.session}, MaxStartsPerDay, at.Add(-startWindow))
	e.must(err)
	require.True(t, ok)
	e.setLive(e.session, true)
	e.twin = e.newTwin()
	e.wire()
	e.decide(at)
	require.Empty(t, e.stopped())
	require.Empty(t, e.placed())
	require.Equal(t, "The agent stalled and the restart failed: "+unconfirmedStart, e.parkedReason())
	require.False(t, e.finished(e.session))
}

// The daemon dies between the stop and the start: the row says the
// replacement is owed and no claim exists; the next tick starts it.
func TestStall_DaemonDiesBetweenStopAndStartStartsOnNextTick(t *testing.T) {
	e := newRestartEnv(t)
	at := e.stalledAfterThreePings()
	e.markOwed()
	e.setLive(e.session, false)
	e.twin = e.newTwin()
	e.wire()
	e.check(at)
	require.Len(t, e.placed(), 1)
	require.Equal(t, "/tmp/acme", e.placed()[0].Dir)
	require.Zero(t, e.stallItemCount())
	require.Equal(t, e.session, e.rowOf(e.newSessions[0]).RestartedFrom)
	require.True(t, e.finished(e.session))
	e.check(at.Add(time.Minute))
	require.Len(t, e.placed(), 1, "the replacement is started once")
}

// The daemon dies after the start, before the old session is settled: the
// claim's link settles it, whether the replacement is live or already done.
func TestStall_DaemonDiesAfterStartSettlesByTheLink(t *testing.T) {
	for _, c := range []struct {
		name        string
		replacement bool // the replacement is still live
		oldLive     bool // the old run is still held by the host
	}{{"replacement live", true, false}, {"replacement finished", false, false}, {"old run still live", true, true}} {
		t.Run(c.name, func(t *testing.T) {
			e := newRestartEnv(t)
			at := e.stalledAfterThreePings()
			e.markOwed()
			newID := e.addSession()
			id, ok, err := e.db.ClaimWatchmanStart(context.Background(), db.WatchmanStart{TargetID: e.target, Cause: db.WatchmanStartRestart,
				StartedAt: at, Replacing: e.session}, MaxStartsPerDay, at.Add(-startWindow))
			e.must(err)
			require.True(t, ok)
			e.must(e.db.MarkWatchmanStartMade(context.Background(), id, newID, ""))
			e.setLive(e.session, c.oldLive)
			e.setLive(newID, c.replacement)
			if !c.replacement {
				e.must(e.db.FinishTerminalSession(newID, "done", at))
			}
			e.twin = e.newTwin()
			e.wire()
			e.check(at)
			require.Empty(t, e.placed(), "no second start")
			require.Zero(t, e.stallItemCount())
			require.Equal(t, e.session, e.rowOf(newID).RestartedFrom)
			require.True(t, e.finished(e.session))
		})
	}
}

// A claim with no session recorded (the death came before the link) is
// ambiguous: the stall parks and nothing is started twice — and a live session
// on the target (one the owner started by hand) is never adopted.
func TestStall_DaemonDiesBeforeTheLink(t *testing.T) {
	for _, live := range []bool{true, false} {
		e := newRestartEnv(t)
		at := e.stalledAfterThreePings()
		e.markOwed()
		_, ok, err := e.db.ClaimWatchmanStart(context.Background(), db.WatchmanStart{TargetID: e.target, Cause: db.WatchmanStartRestart,
			StartedAt: at, Replacing: e.session}, MaxStartsPerDay, at.Add(-startWindow))
		e.must(err)
		require.True(t, ok)
		e.setLive(e.session, false)
		var byHand int64
		if live {
			byHand = e.addSession()
			e.setLive(byHand, true)
		}
		e.twin = e.newTwin()
		e.wire()
		e.check(at)
		require.Empty(t, e.placed(), "live=%v: no second start", live)
		require.Equal(t, "The agent stalled and the restart failed: "+unconfirmedStart, e.parkedReason())
		if live {
			require.Nil(t, e.rowOf(byHand), "a session started by hand is not adopted")
			require.False(t, e.finished(e.session))
		}
	}
}

// A claim made for another stalled session is not this one's.
func TestStall_ClaimOfAnotherSessionIsNotAdopted(t *testing.T) {
	e := newRestartEnv(t)
	at := e.stalledAfterThreePings()
	e.markOwed()
	other := e.addSession()
	id, ok, err := e.db.ClaimWatchmanStart(context.Background(), db.WatchmanStart{TargetID: e.target, Cause: db.WatchmanStartRestart,
		StartedAt: at, Replacing: other}, MaxStartsPerDay, at.Add(-startWindow))
	e.must(err)
	require.True(t, ok)
	e.must(e.db.MarkWatchmanStartMade(context.Background(), id, other, ""))
	e.setLive(e.session, false)
	e.twin = e.newTwin()
	e.wire()
	e.check(at)
	require.Len(t, e.placed(), 1, "this session's own restart is started")
}

// The daemon dies after the link of a launch that had failed: the stall parks
// with the failure and the old session is not ended.
func TestStall_DaemonDiesAfterLinkOfAFailedLaunchParks(t *testing.T) {
	e := newRestartEnv(t)
	at := e.stalledAfterThreePings()
	e.markOwed()
	failed := e.addSession()
	id, ok, err := e.db.ClaimWatchmanStart(context.Background(), db.WatchmanStart{TargetID: e.target, Cause: db.WatchmanStartRestart,
		StartedAt: at, Replacing: e.session}, MaxStartsPerDay, at.Add(-startWindow))
	e.must(err)
	require.True(t, ok)
	e.must(e.db.FailWatchmanStart(id, failed))
	e.setLive(e.session, false)
	e.twin = e.newTwin()
	e.wire()
	e.check(at)
	require.Empty(t, e.placed())
	require.Equal(t, "The agent stalled and the restart failed: the replacement did not launch", e.parkedReason())
	require.False(t, e.finished(e.session))
	require.Nil(t, e.rowOf(failed))
}

// A start refused before any session row existed is recorded as failed with
// no session: the recovery parks it as the launch failure, not as a start
// that may have happened.
func TestStall_DaemonDiesAfterAFailedStartWithNoRowParksAsFailed(t *testing.T) {
	e := newRestartEnv(t)
	at := e.stalledAfterThreePings()
	e.markOwed()
	id, ok, err := e.db.ClaimWatchmanStart(context.Background(), db.WatchmanStart{TargetID: e.target, Cause: db.WatchmanStartRestart,
		StartedAt: at, Replacing: e.session}, MaxStartsPerDay, at.Add(-startWindow))
	e.must(err)
	require.True(t, ok)
	e.must(e.db.FailWatchmanStart(id, 0))
	e.setLive(e.session, false)
	e.twin = e.newTwin()
	e.wire()
	e.check(at)
	require.Empty(t, e.placed())
	require.Equal(t, "The agent stalled and the restart failed: the replacement did not launch", e.parkedReason())
	require.False(t, e.finished(e.session))
}

// A claim linked to a session with no outcome recorded (the daemon died
// during the launch: the row's insert writes the link) is not read as a
// success: the old session is not ended nor its worktree handed over.
func TestStall_LinkWithoutAnOutcomeIsNotASuccess(t *testing.T) {
	e := newRestartEnv(t)
	at := e.stalledAfterThreePings()
	e.markOwed()
	linked := e.addSession()
	id, ok, err := e.db.ClaimWatchmanStart(context.Background(), db.WatchmanStart{TargetID: e.target, Cause: db.WatchmanStartRestart,
		StartedAt: at, Replacing: e.session}, MaxStartsPerDay, at.Add(-startWindow))
	e.must(err)
	require.True(t, ok)
	_, err = e.db.Exec(`UPDATE watchman_starts SET session_id = ? WHERE id = ?`, linked, id)
	e.must(err)
	e.setLive(e.session, false)
	e.twin = e.newTwin()
	e.wire()
	e.check(at)
	require.Empty(t, e.placed())
	require.Equal(t, "The agent stalled and the restart failed: "+unconfirmedStart, e.parkedReason())
	require.False(t, e.finished(e.session))
	require.Nil(t, e.rowOf(linked))
}

// A failed launch whose outcome cannot be written gets no link from the
// failure's record either: the stall parks with the failure at once and the
// old session keeps its worktree.
func TestStall_FailedLaunchIsNeverLinkedWithoutItsFailure(t *testing.T) {
	e := newRestartEnv(t)
	_, err := e.db.Exec(`CREATE TRIGGER no_fail BEFORE UPDATE ON watchman_starts BEGIN SELECT RAISE(ABORT, 'no write'); END`)
	e.must(err)
	e.startErr = errors.New("launch refused")
	e.decide(e.stalledAfterThreePings())
	require.Len(t, e.placed(), 1)
	var sid, failed int64
	e.must(e.db.QueryRow(`SELECT session_id, failed FROM watchman_starts WHERE cause = 'restart'`).Scan(&sid, &failed))
	require.Zero(t, sid, "no link without the failure")
	require.Zero(t, failed)
	require.Contains(t, e.parkedReason(), "The agent stalled and the restart failed: ")
	require.False(t, e.finished(e.session))
}

// The owner relaunches the session in the gap before the stop: the stop is
// refused for the changed run, nothing is stopped, started or journalled.
func TestStall_RelaunchedBeforeTheStopIsNotStopped(t *testing.T) {
	e := newRestartEnv(t)
	e.relaunch = true
	e.decide(e.stalledAfterThreePings())
	require.Empty(t, e.stopped())
	require.Empty(t, e.placed())
	require.Zero(t, e.stallItemCount())
	require.Empty(t, e.rowOf(e.session).LastDelivery, "the owed marker is withdrawn")
	require.False(t, e.finished(e.session))
}

// Taken back and armed again while the stop is refused (arming deletes the
// stall row): withdrawing the owed marker does not bring the old count back.
func TestStall_WithdrawnMarkerRecreatesNoRow(t *testing.T) {
	e := newRestartEnv(t)
	e.twin.d.StopSession = func(_ context.Context, id int64, _ uint64) error {
		e.must(e.db.DeleteWatchmanStall(id))
		return ErrRunChanged
	}
	e.decide(e.stalledAfterThreePings())
	require.Nil(t, e.rowOf(e.session))
}

// The replacement is started for the stalled session's workbench folder.
func TestStall_RestartKeepsTheWorkbenchFolder(t *testing.T) {
	e := newRestartEnv(t)
	res, err := e.db.Exec(`INSERT INTO workbench_folders (workbench_id, folder_path, position, added_by, name)
		VALUES (?, '/tmp/acme-api', 1, 'owner', 'acme-api')`, e.wb)
	e.must(err)
	folderID, _ := res.LastInsertId()
	_, err = e.db.Exec(`UPDATE terminal_sessions SET workbench_folder_id = ? WHERE id = ?`, folderID, e.session)
	e.must(err)
	e.decide(e.stalledAfterThreePings())
	require.Len(t, e.placed(), 1)
	require.Equal(t, folderID, e.placed()[0].FolderID)
	var got int64
	e.must(e.db.QueryRow(`SELECT workbench_folder_id FROM terminal_sessions WHERE id = ?`, e.newSessions[0]).Scan(&got))
	require.Equal(t, folderID, got)
}

// The agent moved into another linked worktree of the workbench folder's
// repository: the replacement starts there — at the same subpath's worktree
// root, not the repository root above the folder — and the brief names it. A
// directory of another repository, or the main checkout, keeps the session's
// folder.
func TestStall_RestartUsesTheWorktreeTheAgentMovedTo(t *testing.T) {
	home := realDir(t, t.TempDir())
	gitInit(t, home)
	wt2 := filepath.Join(filepath.Dir(home), filepath.Base(home)+"-wt2")
	gitCmd(t, home, "worktree", "add", "-q", "-b", "wt2", wt2)
	wt2 = realDir(t, wt2)
	require.NoError(t, os.MkdirAll(filepath.Join(wt2, "sub"), 0o755))
	other := realDir(t, t.TempDir())
	gitInit(t, other)
	for _, c := range []struct{ name, cwd, want string }{
		{"linked worktree subdir", filepath.Join(wt2, "sub"), wt2},
		{"main checkout", home, "/tmp/acme"},
		{"another repository", other, "/tmp/acme"},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newRestartEnv(t)
			e.must(func() error {
				_, err := e.db.Exec(`UPDATE projects SET folder_path = ? WHERE id = ?`, home, e.wb)
				return err
			}())
			_, err := e.db.Exec(`UPDATE terminal_sessions SET agent_cwd = ?, agent_cwd_at = ? WHERE id = ?`, c.cwd, db.AgentStateStamp(stallT0), e.session)
			e.must(err)
			e.decide(e.stalledAfterThreePings())
			require.Len(t, e.placed(), 1)
			require.Equal(t, c.want, e.placed()[0].Dir)
			require.Contains(t, e.placed()[0].Brief, "Worktree: "+c.want)
		})
	}
}

func realDir(t *testing.T, p string) string {
	t.Helper()
	r, err := filepath.EvalSymlinks(p)
	require.NoError(t, err)
	return r
}

func gitCmd(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false"}, args...)...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, string(out))
}

func gitInit(t *testing.T, dir string) {
	t.Helper()
	gitCmd(t, dir, "init", "-q", "-b", "main")
	gitCmd(t, dir, "commit", "-q", "--allow-empty", "-m", "init")
}

// A later stall episode never reuses an earlier episode's restart claim for the
// same session.
func TestStall_EarlierEpisodesClaimIsNotReused(t *testing.T) {
	e := newRestartEnv(t)
	at := e.stalledAfterThreePings()
	old := e.addSession()
	id, ok, err := e.db.ClaimWatchmanStart(context.Background(), db.WatchmanStart{TargetID: e.target, Cause: db.WatchmanStartRestart,
		StartedAt: stallT0.Add(-time.Hour), Replacing: e.session}, MaxStartsPerDay, stallT0.Add(-startWindow))
	e.must(err)
	require.True(t, ok)
	e.must(e.db.MarkWatchmanStartMade(context.Background(), id, old, ""))
	e.markOwed()
	e.setLive(e.session, false)
	e.twin = e.newTwin()
	e.wire()
	e.check(at)
	require.Len(t, e.placed(), 1, "a new restart is made for this episode")
	require.False(t, e.finished(old))
}

// The placement is resolved before the re-check: a change between them (the
// agent goes on) stops the restart.
func TestStall_ChangeAfterPlacementIsCaughtByTheRecheck(t *testing.T) {
	e := newRestartEnv(t)
	afterRestartPlace = func() { e.state("working", e.clock()) }
	t.Cleanup(func() { afterRestartPlace = func() {} })
	e.decide(e.stalledAfterThreePings())
	require.Empty(t, e.stopped())
	require.Zero(t, e.startRows())
}

// A session or folder that cannot be read defers the restart before anything
// is stopped (it is not read as the home folder).
func TestStall_UnreadableWorkbenchFolderDefersTheRestart(t *testing.T) {
	e := newRestartEnv(t)
	res, err := e.db.Exec(`INSERT INTO workbench_folders (workbench_id, folder_path, position, added_by, name)
		VALUES (?, '/tmp/acme-api', 1, 'owner', 'acme-api')`, e.wb)
	e.must(err)
	folderID, _ := res.LastInsertId()
	_, err = e.db.Exec(`UPDATE terminal_sessions SET workbench_folder_id = ? WHERE id = ?`, folderID, e.session)
	e.must(err)
	_, err = e.db.Exec(`PRAGMA foreign_keys = OFF`)
	e.must(err)
	_, err = e.db.Exec(`ALTER TABLE workbench_folders RENAME COLUMN folder_path TO folder_gone`)
	e.must(err)
	e.decide(e.stalledAfterThreePings())
	require.Empty(t, e.stopped())
	require.Empty(t, e.placed())
	require.Zero(t, e.stallItemCount())
	require.Zero(t, e.startRows())
}

// The final write fails (the old session cannot be ended): nothing is half
// done, the marker stays, and the next tick finishes the restart.
func TestStall_CompletionIsOneTransactionAndRetried(t *testing.T) {
	e := newRestartEnv(t)
	_, err := e.db.Exec(`CREATE TRIGGER no_finish BEFORE UPDATE OF finished_at ON terminal_sessions BEGIN SELECT RAISE(ABORT, 'no finish'); END`)
	e.must(err)
	at := e.decide(e.stalledAfterThreePings())
	require.Len(t, e.placed(), 1)
	newID := e.newSessions[0]
	require.Equal(t, stallRestarting, e.rowOf(e.session).LastDelivery, "the marker stays")
	require.Nil(t, e.rowOf(newID), "and nothing was linked")
	require.False(t, e.finished(e.session))
	_, err = e.db.Exec(`DROP TRIGGER no_finish`)
	e.must(err)
	e.check(at.Add(time.Minute))
	require.Len(t, e.placed(), 1, "no second start")
	require.True(t, e.finished(e.session))
	require.Equal(t, e.session, e.rowOf(newID).RestartedFrom)
}

// The owner deleted the replacement before the recovery: nothing is recreated
// (no stall row for it), the old session is just ended.
func TestStall_ReplacementDeletedBeforeRecovery(t *testing.T) {
	e := newRestartEnv(t)
	at := e.stalledAfterThreePings()
	e.markOwed()
	gone := e.addSession()
	id, ok, err := e.db.ClaimWatchmanStart(context.Background(), db.WatchmanStart{TargetID: e.target, Cause: db.WatchmanStartRestart,
		StartedAt: at, Replacing: e.session}, MaxStartsPerDay, at.Add(-startWindow))
	e.must(err)
	require.True(t, ok)
	e.must(e.db.MarkWatchmanStartMade(context.Background(), id, gone, ""))
	_, err = e.db.Exec(`DELETE FROM terminal_sessions WHERE id = ?`, gone)
	e.must(err)
	e.setLive(e.session, false)
	e.twin = e.newTwin()
	e.wire()
	e.check(at)
	require.Empty(t, e.placed())
	require.Nil(t, e.rowOf(gone), "no row is recreated for a deleted session")
	require.True(t, e.finished(e.session))
	e.check(at.Add(time.Minute)) // and nothing loops
	require.Zero(t, e.stallItemCount())
}

// A cap hit on a target taken back in the meantime wrote no card: the stall
// is then parked for the owner as usual instead of being closed silently.
func TestStall_CapWithNoCardWrittenStillParks(t *testing.T) {
	e := newRestartEnv(t)
	for i := 0; i < MaxStartsPerDay; i++ {
		_, ok, err := e.db.ClaimWatchmanStart(context.Background(), db.WatchmanStart{TargetID: e.target, Cause: db.WatchmanStartDrive,
			StartedAt: stallT0}, MaxStartsPerDay, stallT0.Add(-startWindow))
		e.must(err)
		require.True(t, ok)
	}
	e.onLive = func() { // the target is taken back inside the start check
		_, err := e.db.DeleteWatchmanArming("target", e.target)
		e.must(err)
	}
	e.decide(e.stalledAfterThreePings())
	require.Empty(t, e.stopped())
	require.Zero(t, e.capCards())
	require.Equal(t, StallReason, e.parkedReason())
}

// The replacement takes over the worktree the ended session owned, so the
// cleanup of the ended session leaves it alone.
func TestStall_ReplacementTakesOverTheWorktree(t *testing.T) {
	e := newRestartEnv(t)
	wt := fakeWorkTree(t, realDir(t, t.TempDir()), "wt/export")
	e.stallEnv.mu.Lock()
	e.folder = wt
	e.stallEnv.mu.Unlock()
	_, err := e.db.Exec(`UPDATE terminal_sessions SET folder_path = ?, worktree_branch = 'wt/export', worktree_base = 'abc123' WHERE id = ?`, wt, e.session)
	e.must(err)
	_, err = e.db.Exec(`INSERT INTO terminal_session_worktrees (session_id, root, branch, first_at) VALUES (?, ?, 'wt/export', ?)`,
		e.session, wt, db.AgentStateStamp(stallT0))
	e.must(err)
	e.decide(e.stalledAfterThreePings())
	newID := e.newSessions[0]
	var branch, base *string
	e.must(e.db.QueryRow(`SELECT worktree_branch, worktree_base FROM terminal_sessions WHERE id = ?`, newID).Scan(&branch, &base))
	require.NotNil(t, branch)
	require.Equal(t, "wt/export", *branch)
	require.Equal(t, "abc123", *base)
	e.must(e.db.QueryRow(`SELECT worktree_branch FROM terminal_sessions WHERE id = ?`, e.session).Scan(&branch))
	require.Nil(t, branch, "the ended session owns no worktree")
	var old, moved int
	e.must(e.db.QueryRow(`SELECT COUNT(*) FROM terminal_session_worktrees WHERE session_id = ?`, e.session).Scan(&old))
	e.must(e.db.QueryRow(`SELECT COUNT(*) FROM terminal_session_worktrees WHERE session_id = ?`, newID).Scan(&moved))
	require.Zero(t, old)
	require.Equal(t, 1, moved)
}

// The marker with the old run still live and no claim (the death came before
// the stop): the normal decision runs again and restarts.
func TestStall_DaemonDiesBeforeTheStopDecidesAgain(t *testing.T) {
	e := newRestartEnv(t)
	at := e.stalledAfterThreePings()
	e.markOwed()
	e.twin = e.newTwin()
	e.wire()
	e.decide(at)
	require.Len(t, e.stopped(), 1)
	require.Len(t, e.placed(), 1)
}

func TestStall_RestartBriefWithoutFeedOnReadError(t *testing.T) {
	e := newRestartEnv(t)
	e.feedErr = errors.New("transcript missing")
	e.decide(e.stalledAfterThreePings())
	require.Len(t, e.placed(), 1)
	b := e.placed()[0].Brief
	require.NotContains(t, b, "The last lines")
	require.Contains(t, b, "Worktree: /tmp/acme")
	require.True(t, strings.HasSuffix(b, RestartLine))
}

// A StopFailure recorded on a replacement that runs (agent_error is set by any
// failed turn) is not a failed launch: the claim says what the launch did.
func TestStall_AgentErrorOnARunningReplacementIsNotAFailedLaunch(t *testing.T) {
	e := newRestartEnv(t)
	at := e.stalledAfterThreePings()
	e.markOwed()
	running := e.addSession()
	_, err := e.db.Exec(`UPDATE terminal_sessions SET agent_error = 'rate limit', agent_failed_at = ? WHERE id = ?`, db.AgentStateStamp(at), running)
	e.must(err)
	id, ok, err := e.db.ClaimWatchmanStart(context.Background(), db.WatchmanStart{TargetID: e.target, Cause: db.WatchmanStartRestart,
		StartedAt: at, Replacing: e.session}, MaxStartsPerDay, at.Add(-startWindow))
	e.must(err)
	require.True(t, ok)
	e.must(e.db.MarkWatchmanStartMade(context.Background(), id, running, ""))
	e.setLive(e.session, false)
	e.twin = e.newTwin()
	e.wire()
	e.check(at)
	require.Zero(t, e.stallItemCount())
	require.True(t, e.finished(e.session))
	require.Equal(t, e.session, e.rowOf(running).RestartedFrom)
}

// The ownership moves only with the worktree the replacement starts in, and
// only that worktree's ledger row goes with it.
func TestStall_OnlyTheStartWorktreeIsHandedOver(t *testing.T) {
	base := realDir(t, t.TempDir())
	acme := fakeWorkTree(t, filepath.Join(base, "acme"), "wt/export")
	side := fakeWorkTree(t, filepath.Join(base, "side"), "wt/export")
	otherWt := fakeWorkTree(t, filepath.Join(base, "other-wt"), "wt/export")
	cases := []struct {
		name        string
		start       string // the replacement's folder
		wantOwned   bool
		wantLedgers int // ledger rows the replacement ends with
	}{{"same worktree", acme, true, 1}, {"another worktree", otherWt, false, 0}}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := newRestartEnv(t)
			_, err := e.db.Exec(`UPDATE terminal_sessions SET folder_path = ?, worktree_branch = 'wt/export', worktree_base = 'abc123' WHERE id = ?`, acme, e.session)
			e.must(err)
			for _, root := range []string{acme, side} {
				_, err = e.db.Exec(`INSERT INTO terminal_session_worktrees (session_id, root, branch, first_at) VALUES (?, ?, 'b', ?)`,
					e.session, root, db.AgentStateStamp(stallT0))
				e.must(err)
			}
			_, ok, err := e.db.ClaimWatchmanStart(context.Background(), db.WatchmanStart{TargetID: e.target, Cause: db.WatchmanStartRestart,
				StartedAt: stallT0, Replacing: e.session}, MaxStartsPerDay, stallT0.Add(-startWindow))
			e.must(err)
			require.True(t, ok)
			newID := e.addSession()
			_, err = e.db.Exec(`UPDATE terminal_sessions SET folder_path = ? WHERE id = ?`, c.start, newID)
			e.must(err)
			e.must(e.db.CompleteWatchmanRestart(e.session, newID, "ended", stallT0))
			var branch *string
			e.must(e.db.QueryRow(`SELECT worktree_branch FROM terminal_sessions WHERE id = ?`, newID).Scan(&branch))
			require.Equal(t, c.wantOwned, branch != nil)
			e.must(e.db.QueryRow(`SELECT worktree_branch FROM terminal_sessions WHERE id = ?`, e.session).Scan(&branch))
			require.Equal(t, !c.wantOwned, branch != nil, "the ended session keeps what was not handed over")
			var moved, kept int
			e.must(e.db.QueryRow(`SELECT COUNT(*) FROM terminal_session_worktrees WHERE session_id = ?`, newID).Scan(&moved))
			e.must(e.db.QueryRow(`SELECT COUNT(*) FROM terminal_session_worktrees WHERE session_id = ?`, e.session).Scan(&kept))
			require.Equal(t, c.wantLedgers, moved)
			require.Equal(t, 2-c.wantLedgers, kept, "side worktrees keep their provenance with the ended session")
		})
	}
}

// fakeWorkTree makes dir a git work tree for the ledger's root lookup, on
// branch: a ".git" directory is what gitdir.FindWorkTree stops at, and its
// HEAD is the branch the hand-over checks the placement against.
func fakeWorkTree(t *testing.T, dir, branch string) string {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Join(dir, ".git"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, ".git", "HEAD"), []byte("ref: refs/heads/"+branch+"\n"), 0o644))
	return dir
}

// A session held behind its handover that stops again after the third ping is
// restarted like any other stall: stillStalled reads its held ask out as the
// tick did (spec 2026-12-08-watchman-held-handover §1).
func TestStall_HeldHandoverRestartsAfterThreePings(t *testing.T) {
	e := newRestartEnv(t)
	ask := e.openHeldHandover(stallT0)
	review := e.finishReview("done", stallT0)
	_, err := e.db.Exec(`UPDATE watchman_items SET outcome = 'parked', park_reason = 'x' WHERE id = ?`, review)
	e.must(err)
	e.decide(e.stalledAfterThreePings())
	require.Equal(t, []int64{e.session}, e.stopped(), "the held session is stopped")
	require.Len(t, e.placed(), 1, "and restarted")
	require.Zero(t, e.stallItemCount(), "a restart made is no card")

	// The held handover went over to the replacement, still open and held.
	newID := e.newSessions[0]
	var status string
	var askSession, itemSession int64
	e.must(e.db.QueryRow(`SELECT status, session_id FROM owner_asks WHERE id = ?`, ask).Scan(&status, &askSession))
	require.Equal(t, "open", status)
	require.Equal(t, newID, askSession, "the ask is the replacement's")
	var state, errText string
	e.must(e.db.QueryRow(`SELECT session_id, state, error FROM watchman_items WHERE ref_kind = 'ask' AND ref_id = ? AND kind = 'handover'`, ask).
		Scan(&itemSession, &state, &errText))
	require.Equal(t, [3]any{newID, "queued", db.WatchmanHandoverHeld}, [3]any{itemSession, state, errText}, "its held item too")
}

// The replacement learns from its brief the handover ask it inherits: a
// replacement that finishes naming only what the brief told it releases the
// carried item instead of superseding it (spec
// 2026-12-08-watchman-held-handover §1).
func TestStall_RestartBriefNamesTheInheritedHandoverAsk(t *testing.T) {
	e := newRestartEnv(t)
	ask := e.openHeldHandover(stallT0)
	review := e.finishReview("done", stallT0)
	_, err := e.db.Exec(`UPDATE watchman_items SET outcome = 'parked', park_reason = 'x' WHERE id = ?`, review)
	e.must(err)
	at := e.decide(e.stalledAfterThreePings())
	require.Len(t, e.placed(), 1)
	brief := e.placed()[0].Brief
	require.True(t, strings.HasSuffix(brief, RestartLine), "RestartLine stays last")

	var named int64
	if m := regexp.MustCompile(`handover_ask_id (\d+)`).FindStringSubmatch(brief); m != nil {
		named, err = strconv.ParseInt(m[1], 10, 64)
		e.must(err)
	}
	require.Equal(t, ask, named, "the brief names the inherited ask: %q", brief)
	require.Contains(t, brief, "finish without it", "the brief says what to do when the ask did not move")
	newID := e.newSessions[0]
	released, err := e.db.FinishTerminalSessionSettling(newID, "Done.", at, named)
	e.must(err)
	require.True(t, released, "the replacement's finish releases the carried item")
	var state, outcome, errText string
	e.must(e.db.QueryRow(`SELECT state, COALESCE(outcome, ''), error FROM watchman_items WHERE ref_kind = 'ask' AND ref_id = ? AND kind = 'handover'`, ask).
		Scan(&state, &outcome, &errText))
	require.Equal(t, [3]string{"queued", "", ""}, [3]string{state, outcome, errText}, "released, not superseded")
}

// A held handover whose ask the owner answered does not wait any more: it
// does not move, so the brief does not name it.
func TestStall_RestartBriefNamesNoAskThatDoesNotMove(t *testing.T) {
	e := newRestartEnv(t)
	ask := e.openHeldHandover(stallT0)
	_, err := e.db.Exec(`UPDATE owner_asks SET status = 'answered', answer = '{"note":"ok"}' WHERE id = ?`, ask)
	e.must(err)
	e.decide(e.stalledAfterThreePings())
	require.Len(t, e.placed(), 1)
	require.NotContains(t, e.placed()[0].Brief, "handover_ask_id")
}

// The inherit line is honest on both forms: an ask that did not move is
// refused by the finish gate, and with several asks only one is handed over
// while the others stay open for the owner (none of them "closes").
func TestStall_InheritLineSaysWhatARefusalMeansAndWhereTheOthersGo(t *testing.T) {
	one := InheritLine([]int64{7})
	require.Contains(t, one, "handover_ask_id 7;")
	require.Contains(t, one, "not filed by this session")
	require.Contains(t, one, "finish without it")

	many := InheritLine([]int64{7, 9})
	require.Contains(t, many, "#7, #9")
	require.Contains(t, many, "the others stay open for the owner")
	require.NotContains(t, many, "close")
	require.Contains(t, many, "not filed by this session")
	require.Contains(t, many, "finish without it")
}

// A failed read of the carried asks defers the replacement without parking:
// no start, no stall card, the marker kept; the next tick starts it with the
// inherit line (spec 2026-12-08-watchman-held-handover §1).
func TestStall_RestartDefersWhenTheCarriedAsksCannotBeRead(t *testing.T) {
	e := newRestartEnv(t)
	ask := e.openHeldHandover(stallT0)
	e.afterStop = func() { // hides the asks between the stop and the brief
		_, err := e.db.Exec(`ALTER TABLE owner_asks RENAME TO owner_asks_hidden`)
		e.must(err)
	}
	at := e.decide(e.stalledAfterThreePings())
	require.Empty(t, e.placed(), "no replacement without the carried asks")
	require.Zero(t, e.stallItemCount(), "a deferral parks nothing")

	e.afterStop = nil
	_, err := e.db.Exec(`ALTER TABLE owner_asks_hidden RENAME TO owner_asks`)
	e.must(err)
	e.check(at.Add(time.Second))
	require.Len(t, e.placed(), 1, "the next tick starts it")
	require.Contains(t, e.placed()[0].Brief, "handover_ask_id "+strconv.FormatInt(ask, 10))
}

// A stalled session of an agent nothing guards is not stopped for a restart
// that would be refused: one card tells the owner and the stall is closed.
func TestStall_UnguardedAgentIsNotRestarted(t *testing.T) {
	e := newRestartEnv(t)
	var asked []string
	e.twin.d.CheckAgent = func(_ context.Context, agent string) error {
		asked = append(asked, agent)
		return &workbenchfolders.Refusal{Code: workbenchfolders.CodeAgentUnguarded, Agent: agent, Detail: "Watchman can't start sessions of Acme"}
	}
	at := e.decide(e.stalledAfterThreePings())
	require.Equal(t, []string{"claude"}, asked, "the stalled session's own agent, not the default")
	require.Empty(t, e.stopped())
	require.Empty(t, e.placed())
	require.Zero(t, e.startRows())
	require.Equal(t, 1, e.capCards(), "the start-failure card")
	require.Zero(t, e.stallItemCount())
	require.NotNil(t, e.rowOf(e.session).ParkedAt)

	e.now = at.Add(StartRetryAfter + time.Minute)
	e.check(e.now)
	require.Equal(t, 1, e.capCards())
}

// limitOne sets the project's parallel_sessions to 1.
func (e *restartEnv) limitOne() {
	_, err := db.SetWatchmanProjectSetting(e.db, e.wb, "parallel_sessions", "1", stallT0)
	e.must(err)
}

// taskStart asks for a fix session on another task of the goal, through the
// same start path a fix, the drive or a hand-over uses.
func (e *restartEnv) taskStart(task int64) bool {
	started, _, err := e.twin.startForTarget(context.Background(), StartReq{WorkbenchID: e.wb, TargetID: task, Cause: db.WatchmanStartFix,
		Brief: "x", CapCause: "x"})
	e.must(err)
	return started
}

// addTask adds a task under the env's target.
func (e *restartEnv) addTask() int64 {
	res, err := e.db.Exec(`INSERT INTO targets (text, level, custom_label, period_start, period_end, source_type, project_id, parent_id)
		VALUES ('Another task', 'custom', 'task', '2026-11-21', '2026-11-21', 'chat', ?, ?)`, e.wb, e.target)
	e.must(err)
	id, _ := res.LastInsertId()
	return id
}

// With one place on the goal, a start that comes between the stop and the
// replacement is refused: the place is the restart's.
func TestStall_RestartKeepsItsPlaceWhileTheOldRunStops(t *testing.T) {
	e := newRestartEnv(t)
	e.limitOne()
	task := e.addTask()
	tried := false
	e.afterStop = func() {
		tried = true
		require.False(t, e.taskStart(task), "the place is reserved for the replacement")
	}
	e.decide(e.stalledAfterThreePings())
	require.True(t, tried)
	require.Len(t, e.placed(), 1, "the replacement takes its own place")
	require.Zero(t, e.stallItemCount())
}

// The place stays reserved over a daemon that died after the stop, until the
// replacement starts on the next tick.
func TestStall_RestartKeepsItsPlaceOverADaemonDeath(t *testing.T) {
	e := newRestartEnv(t)
	e.limitOne()
	task := e.addTask()
	at := e.stalledAfterThreePings()
	e.markOwed()
	e.setLive(e.session, false)
	e.twin = e.newTwin()
	e.wire()
	require.False(t, e.taskStart(task))
	e.check(at)
	require.Len(t, e.placed(), 1)
}

// makeSub makes the env's session a sub-session of a new session.
func (e *restartEnv) makeSub() (parent int64) {
	parent = e.addSession()
	_, err := e.db.Exec(`UPDATE terminal_sessions SET parent_session_id = ? WHERE id = ?`, parent, e.session)
	e.must(err)
	return parent
}

// A restarted sub-session stays its parent's, so it takes no place of
// parallel_sessions.
func TestStall_RestartedSubSessionKeepsItsParent(t *testing.T) {
	e := newRestartEnv(t)
	parent := e.makeSub()
	e.decide(e.stalledAfterThreePings())
	require.Len(t, e.placed(), 1)
	require.Equal(t, parent, e.placed()[0].ParentSessionID)
	counted, err := e.db.WatchmanTargetSessions(e.target)
	e.must(err)
	require.NotContains(t, counted, e.newSessions[0])
}

// The replacement of a helper is a helper too: it inherited the target, or it
// would have to finish its parent's leaves and could close them. One given its
// target by name stays its owner.
func TestStall_RestartedHelperStaysOne(t *testing.T) {
	for _, mark := range []int{1, 2} {
		e := newRestartEnv(t)
		e.makeSub()
		_, err := e.db.Exec(`UPDATE terminal_sessions SET target_inherited = ? WHERE id = ?`, mark, e.session)
		e.must(err)
		e.decide(e.stalledAfterThreePings())
		require.Len(t, e.placed(), 1)
		require.Equal(t, mark == 1, e.placed()[0].TargetInherited)
		require.True(t, e.placed()[0].Restart)
	}
}

// The parent moved to another target between the claim and the row: the claim
// goes, no try is counted and the restart stays owed; the next tick, or the
// next daemon's, claims again and starts.
func TestStall_RestartedHelperOfAMovedParentClaimsAgain(t *testing.T) {
	e := newRestartEnv(t)
	e.makeSub()
	_, err := e.db.Exec(`UPDATE terminal_sessions SET target_inherited = 1 WHERE id = ?`, e.session)
	e.must(err)
	e.startErr = fmt.Errorf("starting: %w", ErrTargetMoved)
	at := e.decide(e.stalledAfterThreePings())
	require.Len(t, e.placed(), 1)
	var claims int
	e.must(e.db.QueryRow(`SELECT COUNT(*) FROM watchman_starts`).Scan(&claims))
	require.Zero(t, claims)

	e.startErr = nil
	e.twin = e.newTwin()
	e.wire()
	e.check(at.Add(time.Second))
	require.Len(t, e.placed(), 2)
	require.Len(t, e.newSessions, 1)
}

// A parent being removed would refuse the start after the stop: nothing is
// stopped, and the restart comes once the parent is gone.
func TestStall_ParentBeingRemovedStopsNothing(t *testing.T) {
	e := newRestartEnv(t)
	parent := e.makeSub()
	_, err := e.db.Exec(`UPDATE terminal_sessions SET delete_requested_at = ? WHERE id = ?`, stallT0.Format(time.RFC3339), parent)
	e.must(err)
	at := e.decide(e.stalledAfterThreePings())
	require.Empty(t, e.stopped())
	require.Empty(t, e.placed())
	require.Zero(t, e.stallItemCount())

	_, err = e.db.Exec(`DELETE FROM terminal_sessions WHERE id = ?`, parent)
	e.must(err)
	e.check(at.Add(time.Second))
	require.Len(t, e.placed(), 1)
	require.Zero(t, e.placed()[0].ParentSessionID)
}
