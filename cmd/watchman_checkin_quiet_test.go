package cmd

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/config"
	"watchtower/internal/daemon"
	"watchtower/internal/db"
	"watchtower/internal/logcanary"
	"watchtower/internal/logredact"
	"watchtower/internal/sessionhost"
	"watchtower/internal/sessionstart"
	"watchtower/internal/watchmangoal"
)

// A quiet slot (spec 2026-12-29-watchman-manager-design §2.3, D12): the digest
// of what the turn would read is the one the last report was made on, so no
// turn runs.

func (f *digestFixture) runWith(ctx context.Context, h checkinHost, c *fakeCompose) (daemon.CheckinResult, error) {
	h.spawn = c.spawn
	return runCheckin(ctx, f.d, h, f.claim)
}

// slot runs the claimed slot and returns its result and how many children it
// spawned.
func (f *digestFixture) slot(t *testing.T) (daemon.CheckinResult, int) {
	t.Helper()
	c := &fakeCompose{d: f.d, reply: "All on track."}
	res, err := f.runWith(context.Background(), f.digestHost(), c)
	require.NoError(t, err)
	return res, c.calls
}

func (f *digestFixture) stored(t *testing.T) string {
	t.Helper()
	got, err := f.d.WatchmanCheckinDigest(context.Background(), f.goal)
	require.NoError(t, err)
	return got
}

// rows is how many rows each table has.
func (f *digestFixture) rows(t *testing.T) map[string]int {
	t.Helper()
	names, err := f.d.Query(`SELECT name FROM sqlite_master WHERE type = 'table'`)
	require.NoError(t, err)
	defer func() { _ = names.Close() }()
	var tables []string
	for names.Next() {
		var name string
		require.NoError(t, names.Scan(&name))
		tables = append(tables, name)
	}
	require.NoError(t, names.Err())
	require.Contains(t, tables, "chat_messages")
	out := map[string]int{}
	for _, name := range tables {
		out[name] = f.count(t, fmt.Sprintf(`SELECT COUNT(*) FROM %q`, name))
	}
	return out
}

// goalRow is the goal's check-in columns, as text.
func (f *digestFixture) goalRow(t *testing.T) string {
	t.Helper()
	var at, ask, reply, armed sql.NullString
	var digest, seen string
	require.NoError(t, f.d.QueryRow(`SELECT checkin_at, checkin_ask_id, checkin_reply_id, checkin_armed_at, checkin_digest, checkin_pr_seen
		FROM watchman_goals WHERE target_id = ?`, f.goal).Scan(&at, &ask, &reply, &armed, &digest, &seen))
	return fmt.Sprint(at, ask, reply, armed, digest, seen)
}

// reported runs a first slot and claims the next one.
func (f *digestFixture) reported(t *testing.T) {
	t.Helper()
	res, calls := f.slot(t)
	require.Equal(t, daemon.CheckinDone, res.Outcome)
	require.Equal(t, 1, calls)
	require.NotEmpty(t, f.stored(t))
	f.finishAndClaimNext(t, res)
}

func TestRunCheckin_EqualDigestSpawnsNothing(t *testing.T) {
	f := newDigestFixture(t)
	f.reported(t)
	rows, goal := f.rows(t), f.goalRow(t)

	res, calls := f.slot(t)
	assert.Equal(t, daemon.CheckinResult{Outcome: daemon.CheckinQuiet}, res)
	assert.Zero(t, calls)
	require.NoError(t, f.d.SkipWatchmanCheckinQuiet(context.Background(), f.claim, f.clock))
	// No chat line, no ask, no push (it reads checkin_reply_id and checkin_at).
	assert.Equal(t, rows, f.rows(t))
	assert.Equal(t, goal, f.goalRow(t))
	var due, slot sql.NullString
	require.NoError(t, f.d.QueryRow(`SELECT checkin_due_at, checkin_slot FROM watchman_goals WHERE target_id = ?`, f.goal).Scan(&due, &slot))
	assert.Equal(t, f.claim.Slot.Add(30*time.Minute).Format(time.RFC3339), due.String)
	assert.False(t, slot.Valid)
}

// A goal whose chat was deleted gets none back from a quiet slot.
func TestRunCheckin_QuietOpensNoChat(t *testing.T) {
	f := newDigestFixture(t)
	require.NoError(t, f.d.SetWatchmanCheckinDigest(context.Background(), f.claim, f.digest(t)))
	res, calls := f.slot(t)
	assert.Equal(t, daemon.CheckinQuiet, res.Outcome)
	assert.Zero(t, calls)
	_, ok := f.goalChat(t)
	assert.False(t, ok)
}

func TestRunCheckin_ChangedDigestSpawns(t *testing.T) {
	f := newDigestFixture(t)
	f.reported(t)
	old := f.stored(t)
	f.commit(t)
	want := f.digest(t)
	require.NotEqual(t, old, want)

	var during string
	c := &fakeCompose{d: f.d, reply: "The index is in.", during: func() { during = f.stored(t) }}
	res, err := f.runWith(context.Background(), f.digestHost(), c)
	require.NoError(t, err)
	assert.Equal(t, daemon.CheckinDone, res.Outcome)
	assert.Equal(t, 1, c.calls)
	assert.Equal(t, old, during, "the digest is stored after the reply")
	assert.Equal(t, want, f.stored(t))
}

// What changes while the model writes is in the next digest only: that slot
// runs.
func TestRunCheckin_ChangeDuringTheTurnRunsTheNext(t *testing.T) {
	f := newDigestFixture(t)
	c := &fakeCompose{d: f.d, reply: "All on track.", during: func() { f.commit(t) }}
	res, err := f.runWith(context.Background(), f.digestHost(), c)
	require.NoError(t, err)
	f.finishAndClaimNext(t, res)
	_, calls := f.slot(t)
	assert.Equal(t, 1, calls)
}

// failDigestWrites makes every write of checkin_digest fail until the
// returned call.
func (f *digestFixture) failDigestWrites(t *testing.T) (restore func()) {
	t.Helper()
	_, err := f.d.Exec(`CREATE TRIGGER no_digest BEFORE UPDATE OF checkin_digest ON watchman_goals BEGIN SELECT RAISE(ABORT, 'disk full'); END`)
	require.NoError(t, err)
	return func() {
		_, err := f.d.Exec(`DROP TRIGGER no_digest`)
		require.NoError(t, err)
	}
}

func TestRunCheckin_DeathBeforeDigestRunsOneExtraTurn(t *testing.T) {
	t.Run("the write fails", func(t *testing.T) {
		f := newDigestFixture(t)
		restore := f.failDigestWrites(t)
		res, calls := f.slot(t)
		require.Equal(t, daemon.CheckinDone, res.Outcome, "the report stands")
		require.Equal(t, 1, calls)
		require.Empty(t, f.stored(t))
		require.Len(t, f.logs, 1)
		restore()
		f.finishAndClaimNext(t, res)
		f.extraTurnThenQuiet(t)
	})
	t.Run("the daemon dies", func(t *testing.T) {
		f := newDigestFixture(t)
		restore := f.failDigestWrites(t)
		_, calls := f.slot(t)
		require.Equal(t, 1, calls)
		restore()
		// Nothing ended the claim: the lease runs out, the same slot comes
		// again and finds its reply. What that report read is not known.
		f.claimAt(t, f.claim.Lease.Add(time.Minute))
		require.Equal(t, checkinRunSlot, f.claim.Slot)
		res, calls := f.slot(t)
		require.Equal(t, daemon.CheckinDone, res.Outcome)
		require.Zero(t, calls)
		require.Empty(t, f.stored(t))
		require.NoError(t, f.d.FinishWatchmanCheckin(context.Background(), f.claim, res.ReplyAt, res.DigestAt, res.ReplyID))
		f.claimAt(t, f.clock.Add(time.Hour))
		f.extraTurnThenQuiet(t)
	})
}

func (f *digestFixture) extraTurnThenQuiet(t *testing.T) {
	t.Helper()
	f.reported(t) // one spawn
	res, calls := f.slot(t)
	assert.Equal(t, daemon.CheckinQuiet, res.Outcome)
	assert.Zero(t, calls)
}

// uncheckable gives the goal a criterion the judge could not check, judged
// before the claimed slot.
func (f *digestFixture) uncheckable(t *testing.T) {
	t.Helper()
	_, err := f.d.Exec(`INSERT INTO watchman_criteria (target_id, pos, text, uncheckable, judged_at) VALUES (?, 0, 'users are happy', 1, ?)`,
		f.goal, f.claim.Slot.Add(-time.Minute).Format(time.RFC3339))
	require.NoError(t, err)
}

// digestNow stores what the claimed slot reads now as the last report's.
func (f *digestFixture) digestNow(t *testing.T) {
	t.Helper()
	require.NoError(t, f.d.SetWatchmanCheckinDigest(context.Background(), f.claim, f.digest(t)))
}

// A report that filed no card for a criterion nothing can settle is followed
// by two more tries on an unchanged digest, then by quiet slots; the tries are
// counted from the chat's rows, so a restart does not start them again. A new
// judge run does.
func TestRunCheckin_MissedRewriteCardIsTriedAgain(t *testing.T) {
	f := newDigestFixture(t)
	f.uncheckable(t)
	f.reported(t)
	first := f.stored(t)
	f.reported(t)
	f.reported(t)
	require.Equal(t, first, f.stored(t), "nothing changed in between")
	res, calls := f.slot(t)
	assert.Equal(t, daemon.CheckinQuiet, res.Outcome)
	assert.Zero(t, calls)

	_, err := f.d.Exec(`UPDATE watchman_criteria SET judged_at = ? WHERE target_id = ?`, f.claim.Slot.Format(time.RFC3339), f.goal)
	require.NoError(t, err)
	f.digestNow(t)
	res, calls = f.slot(t)
	assert.Equal(t, daemon.CheckinDone, res.Outcome)
	assert.Equal(t, 1, calls)
}

// A card at the goal's revision ends the tries, whoever filed it and also when
// the owner declined it.
func TestRunCheckin_RewriteCardKeepsTheNextSlotQuiet(t *testing.T) {
	for name, file := range map[string]func(t *testing.T, f *digestFixture){
		"a check-in's card": func(t *testing.T, f *digestFixture) {
			_, err := f.d.Exec(`UPDATE watchman_criteria SET rewrite_card_rev = 1 WHERE target_id = ?`, f.goal)
			require.NoError(t, err)
		},
		"the owner's card, declined": func(t *testing.T, f *digestFixture) {
			conv, ok := f.goalChat(t)
			require.True(t, ok)
			_, err := f.d.Exec(`INSERT INTO agent_actions (conversation_id, turn_id, tool, args_json, status, surface)
				VALUES (?, 't2', 'watchman_goal_set', ?, 'rejected', 'watchman')`, conv,
				fmt.Sprintf(`{"target_id":%d,"goal":"g","criteria":["the survey is sent"],"revision":1,"reason":"r"}`, f.goal))
			require.NoError(t, err)
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newDigestFixture(t)
			f.uncheckable(t)
			f.reported(t)
			file(t, f)
			f.digestNow(t)
			res, calls := f.slot(t)
			assert.Equal(t, daemon.CheckinQuiet, res.Outcome)
			assert.Zero(t, calls)
		})
	}
}

// The child applies an action and dies before its reply: the action stays, and
// the slot runs again.
func TestRunCheckin_EmptyReplyStoresNoDigest(t *testing.T) {
	f := newDigestFixture(t)
	f.reported(t)
	old := f.stored(t)
	f.commit(t)
	c := &fakeCompose{d: f.d, reason: "provider_failed", exit: 1, during: func() {
		conv, ok := f.goalChat(t)
		require.True(t, ok)
		_, err := f.d.Exec(`INSERT INTO agent_actions (conversation_id, turn_id, tool, args_json, status, surface) VALUES (?, 't2', 'agent_line', '{}', 'applied', 'watchman')`, conv)
		require.NoError(t, err)
	}}
	_, err := f.runWith(context.Background(), f.digestHost(), c)
	require.ErrorIs(t, err, errCheckinNoReply)
	assert.Equal(t, 1, c.calls)
	assert.Equal(t, old, f.stored(t))
	assert.Equal(t, 1, f.count(t, `SELECT COUNT(*) FROM agent_actions WHERE status = 'applied'`))
	_, calls := f.slot(t)
	assert.Equal(t, 1, calls)
}

// A slot tried once runs again even when what it saw is gone: its trigger is
// in the chat without a reply.
func TestRunCheckin_TriedSlotIsNeverQuiet(t *testing.T) {
	f := newDigestFixture(t)
	f.reported(t)
	conv, ok := f.goalChat(t)
	require.True(t, ok)
	_, err := f.d.Exec(`INSERT INTO chat_messages (conversation_id, role, text, created_at, turn_id, client_key) VALUES (?, 'user', ?, 1, 't2', ?)`,
		conv, db.CheckinTriggerText, db.CheckinTriggerKey(f.goal, f.claim.Slot))
	require.NoError(t, err)
	res, calls := f.slot(t)
	assert.Equal(t, daemon.CheckinDone, res.Outcome)
	assert.Equal(t, 1, calls)
}

// setState is the armed session's agent state, which the digest reads.
func (f *digestFixture) setState(t *testing.T, state string) {
	t.Helper()
	_, err := f.d.Exec(`UPDATE terminal_sessions SET agent_state = ? WHERE id = ?`, state, f.session)
	require.NoError(t, err)
}

// The report on the way there (A to B) was made on a digest nobody knows: back
// at A the older digest must not make the slot quiet, or the owner's newest
// report keeps saying B.
func TestRunCheckin_BackAfterAnUnknownDigestRuns(t *testing.T) {
	reportedA := func(t *testing.T) *digestFixture {
		t.Helper()
		f := newDigestFixture(t)
		f.setState(t, "working")
		f.reported(t)
		f.setState(t, "waiting")
		return f
	}
	backAtA := func(t *testing.T, f *digestFixture, res daemon.CheckinResult) {
		t.Helper()
		require.Equal(t, daemon.CheckinDone, res.Outcome)
		f.finishAndClaimNext(t, res)
		f.setState(t, "working")
		f.extraTurnThenQuiet(t)
	}
	t.Run("the digest was not read", func(t *testing.T) {
		f := reportedA(t)
		h := f.digestHost()
		h.live = func(context.Context) (map[int64]bool, error) { return nil, errors.New("host down") }
		res, err := f.runWith(context.Background(), h, &fakeCompose{d: f.d, reply: "It waits."})
		require.NoError(t, err)
		require.Empty(t, f.stored(t))
		backAtA(t, f, res)
	})
	t.Run("the daemon died after the reply", func(t *testing.T) {
		f := reportedA(t)
		restore := f.failDigestWrites(t)
		_, calls := f.slot(t)
		require.Equal(t, 1, calls)
		restore()
		f.claimAt(t, f.claim.Lease.Add(time.Minute))
		res, calls := f.slot(t)
		require.Zero(t, calls, "the reply is there")
		require.Empty(t, f.stored(t))
		backAtA(t, f, res)
	})
	t.Run("the digest was not stored", func(t *testing.T) {
		f := reportedA(t)
		restore := f.failDigestWrites(t)
		res, calls := f.slot(t)
		require.Equal(t, 1, calls)
		require.True(t, res.DigestLost)
		restore()
		backAtA(t, f, res)
	})
}

// git's own words may name a folder or a branch: the log gets a fingerprint.
func TestFILES01_CheckinDigestLogsNoGitText(t *testing.T) {
	f := newDigestFixture(t)
	canary := logcanary.Text("gitstderr")
	gitIn(t, f.repo, "config", "core.repositoryformatversion", "1")
	gitIn(t, f.repo, "config", "extensions."+canary, "x")
	_, calls := f.slot(t)
	assert.Equal(t, 1, calls)
	require.Len(t, f.logs, 1)
	assert.Contains(t, f.logs[0], "git symbolic-ref")
	assert.NotContains(t, f.logs[0], logcanary.Marker)
}

// A silent host's error names its socket, an unreadable folder's the folder:
// both reach the log as a class and a fingerprint.
func TestFILES01_CheckinDigestLogsNoPath(t *testing.T) {
	path := filepath.Join(t.TempDir(), logcanary.Text("folder"))
	_, err := boundedRuns(context.Background(), func(context.Context) (map[int64]bool, error) {
		return nil, &net.OpError{Op: "read", Net: "unix", Addr: &net.UnixAddr{Name: path, Net: "unix"}, Err: os.ErrDeadlineExceeded}
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "timeout")
	assert.NotContains(t, err.Error(), logcanary.Marker)

	require.NoError(t, os.WriteFile(path, nil, 0o600))
	_, err = isRepositoryFolder(filepath.Join(path, "under-a-file"))
	require.Error(t, err)
	assert.NotContains(t, err.Error(), logcanary.Marker)
}

// No digest never means "nothing new": the turn runs, and the digest of the
// report before it goes, so the next slot runs too.
func TestRunCheckin_NoDigestRunsTheTurn(t *testing.T) {
	f := newDigestFixture(t)
	f.reported(t)
	h := f.digestHost()
	h.live = func(context.Context) (map[int64]bool, error) { return nil, errors.New("host down") }
	c := &fakeCompose{d: f.d, reply: "All on track."}
	res, err := f.runWith(context.Background(), h, c)
	require.NoError(t, err)
	assert.Equal(t, daemon.CheckinDone, res.Outcome)
	assert.Equal(t, 1, c.calls)
	assert.Empty(t, f.stored(t))
	require.Len(t, f.logs, 1)
	assert.Contains(t, f.logs[0], "host down")
}

// A digest that hangs gets a third of the lease: the turn still has its time.
func TestRunCheckin_SlowDigestLeavesTheTurnItsTime(t *testing.T) {
	f := newDigestFixture(t)
	h := f.digestHost()
	var limit time.Duration
	h.live = func(ctx context.Context) (map[int64]bool, error) {
		end, ok := ctx.Deadline()
		require.True(t, ok)
		limit = time.Until(end)
		return nil, context.DeadlineExceeded
	}
	c := &fakeCompose{d: f.d, reply: "All on track."}
	_, err := f.runWith(context.Background(), h, c)
	require.NoError(t, err)
	assert.Equal(t, 1, c.calls)
	assert.Positive(t, limit)
	assert.LessOrEqual(t, limit, db.WatchmanCheckinLease/3)
}

// The daemon stops while the digest is read: no turn, nothing written; the
// lease keeps the slot.
func TestRunCheckin_StopDuringTheDigest(t *testing.T) {
	f := newDigestFixture(t)
	rows := f.rows(t)
	ctx, cancel := context.WithCancel(context.Background())
	h := f.digestHost()
	h.live = func(ctx context.Context) (map[int64]bool, error) { cancel(); return nil, ctx.Err() }
	c := &fakeCompose{d: f.d, reply: "x"}
	_, err := f.runWith(ctx, h, c)
	require.ErrorIs(t, err, context.Canceled)
	assert.Zero(t, c.calls)
	assert.Equal(t, rows, f.rows(t))
}

// Another run took the slot while the digest was read: this one neither skips
// it nor runs.
func TestRunCheckin_LostLeaseIsNotQuiet(t *testing.T) {
	f := newDigestFixture(t)
	f.reported(t)
	h := f.digestHost()
	live := h.live
	h.live = func(ctx context.Context) (map[int64]bool, error) {
		_, err := f.d.ClaimWatchmanCheckins(ctx, f.claim.Lease.Add(time.Minute))
		require.NoError(t, err)
		return live(ctx)
	}
	c := &fakeCompose{d: f.d, reply: "x"}
	res, err := f.runWith(context.Background(), h, c)
	require.ErrorIs(t, err, db.ErrWatchmanCheckinLeaseLost)
	assert.Zero(t, res.Outcome)
	assert.Zero(t, c.calls)
}

// serveSessionHost is a session host's socket whose connections go to serve,
// and are closed at the test's end.
func serveSessionHost(t *testing.T, serve func(net.Conn)) {
	t.Helper()
	socket := filepath.Join(shortTempDir(t), "h.sock")
	t.Setenv(sessionhost.SocketEnv, socket)
	l, err := net.Listen("unix", socket)
	require.NoError(t, err)
	served := make(chan struct{})
	var open []net.Conn
	go func() {
		defer close(served)
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			open = append(open, c)
			serve(c)
		}
	}()
	t.Cleanup(func() {
		_ = l.Close()
		<-served
		for _, c := range open {
			_ = c.Close()
		}
	})
}

func hangUp(c net.Conn) { _ = c.Close() }

// serveRuns is a session host's socket that answers every List with runs.
func serveRuns(t *testing.T, runs ...sessionhost.SessionInfo) {
	t.Helper()
	listed, err := json.Marshal(sessionhost.ListResp{Sessions: runs})
	require.NoError(t, err)
	serveSessionHost(t, func(c net.Conn) {
		defer func() { _ = c.Close() }()
		if !answerHello(c) {
			return
		}
		if ft, _, err := sessionhost.ReadFrame(c); err == nil && ft == sessionhost.List {
			_ = sessionhost.WriteFrame(c, sessionhost.Listed, listed)
		}
	})
}

// A host that takes the connection and never answers is given up on after
// HostRunsTimeout, on synctest's clock.
func TestCheckinRuns_HungHostIsAnError(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		_, err := boundedRuns(context.Background(), func(ctx context.Context) (map[int64]bool, error) {
			<-ctx.Done()
			return nil, ctx.Err()
		})
		require.ErrorContains(t, err, "timeout")
		assert.Equal(t, sessionstart.HostRunsTimeout, time.Since(start))
	})
}

// A real host that takes the request and never answers: what ends the wait is
// an error, never "nothing runs". The read is checkinRuns' own (liveSessions)
// without HostRunsTimeout around it, so only the test ends the wait, once the
// host was asked. The length of the wait is TestCheckinRuns_HungHostIsAnError's.
func TestCheckinRuns_SilentHostIsAnError(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	serveSessionHost(t, func(c net.Conn) {
		if _, err := c.Read(make([]byte, 1)); err == nil {
			cancel()
		}
	})
	p := sessionstart.NewPort(sessionStartDeps(&config.Config{ActiveWorkspace: "acme"}, nil), nil)
	defer func() { _ = p.Close() }()
	runs, err := liveSessions(p)(ctx)
	require.Error(t, err)
	assert.Equal(t, "cancelled", logredact.Class(err))
	assert.Nil(t, runs)
}

// With no session host nothing runs, which is known: an empty map, not the nil
// of a host that did not answer, so a dead agent's log is not read for its call.
func TestCheckinRunStarts_AbsentHostRunsNothing(t *testing.T) {
	t.Setenv(sessionhost.SocketEnv, filepath.Join(shortTempDir(t), "h.sock"))
	runs, err := checkinRunStarts(context.Background(), &config.Config{ActiveWorkspace: "acme"})
	require.NoError(t, err)
	assert.NotNil(t, runs)
	assert.Empty(t, runs)
	read := false
	activity := watchmangoal.ActivityFunc(func(context.Context, int64) watchmangoal.Activity {
		read = true
		return watchmangoal.Activity{Known: true, Text: "running tests"}
	})
	assert.Equal(t, watchmangoal.Activity{}, activity.OfRuns(runs)(context.Background(), 1))
	assert.False(t, read)
}

// checkinRuns ends with its caller: a context cancelled before the call is
// "cancelled" at once. One it did not pass down would end as "timeout".
func TestCheckinRuns_EndsWithItsCaller(t *testing.T) {
	serveSessionHost(t, func(net.Conn) {})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	runs, err := checkinRuns(ctx, &config.Config{ActiveWorkspace: "acme"})
	require.ErrorContains(t, err, "(cancelled)")
	assert.Nil(t, runs)
}

// The daemon's host reads the sessions through checkinRuns, for which a host
// that hangs up is an error; hostRuns would say that nothing runs.
func TestWatchmanCheckinHost_ReadsTheSessionHost(t *testing.T) {
	serveSessionHost(t, hangUp)
	h := watchmanCheckinHost(&config.Config{ActiveWorkspace: "acme"}, db.OpenTestDB(t), "/usr/bin/false", func() string { return "claude" })
	require.NotNil(t, h.live)
	_, err := h.live(context.Background())
	require.Error(t, err)
	require.NotNil(t, h.starts)
	_, err = h.starts(context.Background())
	require.Error(t, err)
	assert.NotNil(t, h.pr)
	assert.NotNil(t, h.spawn)
	assert.NotNil(t, h.now)
	assert.NotNil(t, h.logf)
	assert.True(t, h.withTools())
}

// The prompt sees the session host as the digest does: one that hangs up
// leaves the states unknown, not every session stopped.
func TestWatchmanCompose_CheckinHungUpHostIsUnknown(t *testing.T) {
	e, goal := newCheckinEnv(t)
	var wb int64
	require.NoError(t, e.d.QueryRow(`SELECT COALESCE(project_id, 0) FROM targets WHERE id = ?`, goal).Scan(&wb))
	if wb == 0 {
		var err error
		wb, err = e.d.CreateWorkbench("acme", t.TempDir())
		require.NoError(t, err)
		_, err = e.d.Exec(`UPDATE targets SET project_id = ? WHERE id = ?`, wb, goal)
		require.NoError(t, err)
	}
	_, err := e.d.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path, agent_session_id, target_id, agent_state)
		VALUES (?, 'claude', 'Search', '/nowhere', 'uuid-1', ?, 'working')`, wb, goal)
	require.NoError(t, err)
	serveSessionHost(t, hangUp)
	runQuery(t, query(t, "", nil, ""), e.checkinArgs("checkin-1")...)
	assert.Contains(t, strings.Join([]string{e.captured(t, "system.txt"), e.captured(t, "prompt.txt")}, "\n"), "session states unknown")
}
