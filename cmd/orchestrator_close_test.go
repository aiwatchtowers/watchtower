package cmd

import (
	"bufio"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/askanswer"
	"watchtower/internal/db"
	"watchtower/internal/hub"
	"watchtower/internal/orchestrator"
	"watchtower/internal/tools"
	"watchtower/internal/watchmanact"
	"watchtower/internal/workbenchgit"
)

// TestClose_KeepsUnmerged (spec 2026-12-13-watchman-chat-session-control
// §3.6): the goal chat's close_session over the real cleanup in a real
// repository keeps a worktree with unsaved work, says what it kept, and
// leaves the row unmarked; once the work is gone a second close removes the
// worktree and deletes the row.
func TestClose_KeepsUnmerged(t *testing.T) {
	f := newCleanupFixture(t)
	root := f.pushedWorktree("wt", "feat/x")
	require.NoError(t, os.WriteFile(filepath.Join(root, "draft.txt"), []byte("wip"), 0o600))
	res, err := f.database.Exec(`INSERT INTO targets (text, period_start, period_end, status, project_id)
		VALUES ('feature/x', '2026-12-01', '2026-12-31', 'in_progress', ?)`, f.wb)
	require.NoError(t, err)
	goal, err := res.LastInsertId()
	require.NoError(t, err)
	_, err = f.database.Exec(`UPDATE terminal_sessions SET target_id = ? WHERE id = ?`, goal, f.session)
	require.NoError(t, err)
	res, err = f.database.Exec(`INSERT INTO chat_conversations (title, context_type, context_id, created_at, updated_at)
		VALUES ('', ?, ?, 0, 0)`, db.WatchmanGoalContextType, strconv.FormatInt(goal, 10))
	require.NoError(t, err)
	conv, err := res.LastInsertId()
	require.NoError(t, err)

	var notified [][2]int64
	deps := orchestrator.ToolDeps{
		// The session has stopped: the host lists no run.
		Run:       func(context.Context, int64) (askanswer.LiveRun, bool, error) { return askanswer.LiveRun{}, false, nil },
		Stop:      func(context.Context, int64, uint64) error { return nil },
		SaveLines: func(context.Context, int64, bool) error { return nil },
		Close:     orchestratorClose(f.database, log.New(io.Discard, "", 0), closeCleanupLock(f.dbPath(), cleanupLockWait), noRuns),
		NotifyClosed: func(_ context.Context, wb, id int64) error {
			notified = append(notified, [2]int64{wb, id})
			return nil
		},
	}
	reg := tools.New(f.database)
	for _, tl := range orchestrator.GoalTools(deps) {
		require.NoError(t, reg.Register(tl))
	}
	closeIt := func() tools.Receipt {
		t.Helper()
		raw, err := json.Marshal(map[string]any{"session_id": f.session, "reason": "the owner asked"})
		require.NoError(t, err)
		rc, err := reg.Propose(context.Background(), "close_session", raw, tools.Binding{
			Surface: tools.SurfaceWatchman, ConversationID: conv, ContextType: db.WatchmanGoalContextType,
			ContextID: strconv.FormatInt(goal, 10), WorkbenchID: f.wb, TurnID: "t1",
			TurnGate: orchestrator.WatchmanTurnGate(orchestrator.ParseAccess(orchestrator.OriginMac, "")),
		})
		require.NoError(t, err)
		require.Equal(t, "applied", rc.Status, rc.Error)
		return rc
	}
	lineOf := func(rc tools.Receipt) string {
		raw, err := json.Marshal(rc.Result)
		require.NoError(t, err)
		var r struct {
			Line string `json:"line"`
		}
		require.NoError(t, json.Unmarshal(raw, &r))
		return r.Line
	}

	line := lineOf(closeIt())
	assert.Equal(t, fmt.Sprintf("#%d was not running; kept: worktree %s: uncommitted changes", f.session, filepath.Base(root)), line)
	assert.DirExists(t, root)
	assert.FileExists(t, filepath.Join(root, "draft.txt"))
	mark, err := f.database.TerminalDeleteRequestedAt(context.Background(), f.session)
	require.NoError(t, err, "the row stays")
	assert.Empty(t, mark, "and is unmarked")
	assert.Empty(t, notified)

	// The owner drops the draft; the second close removes the pushed
	// worktree and deletes the row.
	require.NoError(t, os.Remove(filepath.Join(root, "draft.txt")))
	line = lineOf(closeIt())
	assert.Regexp(t, fmt.Sprintf(`^Closed #%d: \S`, f.session), line)
	assert.NoDirExists(t, root)
	_, err = f.database.TerminalDeleteRequestedAt(context.Background(), f.session)
	require.ErrorIs(t, err, db.ErrTerminalSessionNotFound)
	assert.Equal(t, [][2]int64{{f.wb, f.session}}, notified)
}

// noRuns is a session host listing no live session.
func noRuns(context.Context) (map[int64]time.Time, error) { return map[int64]time.Time{}, nil }

// TestClose_KeepsWorktreeSharedWithLiveSession (codex P1): the close's
// cleanup gets the host's live sessions, as the phone close does, so the
// worktree another live session works in is kept; with that session
// stopped, the same close removes it.
func TestClose_KeepsWorktreeSharedWithLiveSession(t *testing.T) {
	f := newCleanupFixture(t)
	root := f.pushedWorktree("wt", "feat/x")
	other := f.addSession(f.wb)
	_, err := f.database.Exec(`UPDATE terminal_sessions SET title = 'colleague A', agent_cwd = ?, finished_at = ? WHERE id = ?`,
		root, time.Now().UTC().Format(time.RFC3339), other)
	require.NoError(t, err)
	f.markClosing()
	lock := closeCleanupLock(f.dbPath(), cleanupLockWait)

	otherLive := func(context.Context) (map[int64]time.Time, error) {
		return map[int64]time.Time{other: time.Now()}, nil
	}
	out, err := orchestratorClose(f.database, log.New(io.Discard, "", 0), lock, otherLive)(context.Background(), f.wb, f.session)
	require.NoError(t, err)
	require.Len(t, out.Kept, 1, "%+v", out)
	assert.Contains(t, out.Kept[0], "worktree "+filepath.Base(root)+": ")
	assert.DirExists(t, root)

	out, err = orchestratorClose(f.database, log.New(io.Discard, "", 0), lock, noRuns)(context.Background(), f.wb, f.session)
	require.NoError(t, err)
	assert.Empty(t, out.Kept)
	assert.NoDirExists(t, root)
}

// TestClose_TakenBackAfterTheMark: the owner takes the session back while
// Watchman's close is under way: the real cleanup removes nothing more and the
// row is shown again.
func TestClose_TakenBackAfterTheMark(t *testing.T) {
	for _, takeBack := range []bool{false, true} {
		t.Run(fmt.Sprintf("taken back=%v", takeBack), func(t *testing.T) { closeAfterMark(t, takeBack) })
	}
}

// closeWhile is Watchman's close of the fixture's session with the real
// cleanup: taken, that the owner took it back; onMark runs with the mark; runs
// is the session host's list.
func (f *cleanupFixture) closeWhile(taken *bool, onMark func(), runs func(context.Context) (map[int64]time.Time, error)) (deleted bool, err error) {
	err = orchestrator.CloseUnattended(context.Background(), f.database, orchestrator.ToolDeps{
		Run:          func(context.Context, int64) (askanswer.LiveRun, bool, error) { return askanswer.LiveRun{}, false, nil },
		Stop:         func(context.Context, int64, uint64) error { return nil },
		SaveLines:    func(context.Context, int64, bool) error { return nil },
		CloseReady:   func(context.Context, int64, int64) error { return nil },
		Close:        orchestratorClose(f.database, log.New(io.Discard, "", 0), closeCleanupLock(f.dbPath(), cleanupLockWait), runs),
		NotifyClosed: func(context.Context, int64, int64) error { return nil },
	}, watchmanact.CloseRequest{
		WorkbenchID: f.wb, SessionID: f.session,
		Still: func(context.Context, *sql.Tx) error {
			if *taken {
				return watchmanact.ErrNotClosable
			}
			return nil
		},
		Marked: func(*sql.Tx, string, bool) error { onMark(); return nil },
		With:   func(*sql.Tx) error { deleted = true; return nil },
	})
	return deleted, err
}

// TestClose_TakenBackDuringTheHostRead: a read of the session host takes
// seconds, and the owner may take the session back meanwhile. Whichever read
// that is, the cleanup removes nothing after it.
func TestClose_TakenBackDuringTheHostRead(t *testing.T) {
	for read := 1; ; read++ {
		f := newCleanupFixture(t)
		root := f.pushedWorktree("wt", "feat/x")
		left := func() string {
			_, err := os.Stat(root)
			return fmt.Sprintf("worktree %v, branch %q", err == nil, gitOut(t, f.repo, "branch", "--list", "feat/x"))
		}
		taken, reads, atRead := false, 0, ""
		_, err := f.closeWhile(&taken, func() {}, func(context.Context) (map[int64]time.Time, error) {
			if reads++; reads == read {
				taken, atRead = true, left()
			}
			return map[int64]time.Time{}, nil
		})
		if !taken {
			require.NoError(t, err)
			require.Greater(t, read, 2, "the cleanup asks the host again before it removes")
			assert.NoDirExists(t, root)
			return
		}
		assert.Equal(t, atRead, left(), "taken back during read %d", read)
	}
}

func closeAfterMark(t *testing.T, takeBack bool) {
	f := newCleanupFixture(t)
	root := f.pushedWorktree("wt", "feat/x")
	taken := false
	deleted, err := f.closeWhile(&taken, func() { taken = takeBack }, noRuns)
	assert.Equal(t, !takeBack, deleted)
	if !takeBack {
		require.NoError(t, err)
		assert.NoDirExists(t, root, "the same close, not taken back, removes it")
		return
	}
	require.ErrorContains(t, err, "taken back")
	assert.DirExists(t, root)
	mark, err := f.database.TerminalDeleteRequestedAt(context.Background(), f.session)
	require.NoError(t, err, "the row stays")
	assert.Empty(t, mark)
}

// TestClose_UnattendedRunsNoHook (inventory PROJ-18): a check-in's cleanup
// (its ctx marked by close_session) runs no hook of the repository's; the
// owner's close does.
func TestClose_UnattendedRunsNoHook(t *testing.T) {
	for _, unattended := range []bool{true, false} {
		t.Run(fmt.Sprintf("unattended=%v", unattended), func(t *testing.T) {
			f := newCleanupFixture(t)
			root := f.pushedWorktree("wt", "feat/x")
			ran := filepath.Join(t.TempDir(), "ran")
			hooks := filepath.Join(f.repo, ".git", "hooks")
			require.NoError(t, os.MkdirAll(hooks, 0o755))
			require.NoError(t, os.WriteFile(filepath.Join(hooks, "reference-transaction"),
				[]byte("#!/bin/sh\necho ran >> '"+ran+"'\n"), 0o755))
			f.markClosing()
			ctx := context.Background()
			if unattended {
				ctx = workbenchgit.WithUnattendedCheckout(ctx)
			}
			out, err := orchestratorClose(f.database, log.New(io.Discard, "", 0), closeCleanupLock(f.dbPath(), cleanupLockWait), noRuns)(
				ctx, f.wb, f.session)
			require.NoError(t, err)
			assert.Empty(t, out.Kept)
			assert.NoDirExists(t, root)
			if unattended {
				assert.NoFileExists(t, ran)
			} else {
				assert.FileExists(t, ran)
			}
		})
	}
}

// TestClose_ListFailureRunsNothing: a failing host list fails the
// cleanup before anything is removed.
func TestClose_ListFailureRunsNothing(t *testing.T) {
	f := newCleanupFixture(t)
	root := f.pushedWorktree("wt", "feat/x")
	f.markClosing()
	broken := func(context.Context) (map[int64]time.Time, error) { return nil, errors.New("the session host stalled") }
	_, err := orchestratorClose(f.database, log.New(io.Discard, "", 0), closeCleanupLock(f.dbPath(), cleanupLockWait), broken)(
		context.Background(), f.wb, f.session)
	require.ErrorContains(t, err, "listing the running sessions")
	assert.DirExists(t, root)
}

// TestCheckin_CloseReady (spec 2026-12-29-watchman-manager D17): a check-in
// closes a session only after its leaf's merge landed and with nothing
// unsaved, read while the session's agent still runs, and a list that fails
// is not ready.
func TestCheckin_CloseReady(t *testing.T) {
	f := newCleanupFixture(t)
	root := f.pushedWorktree("wt", "feat/x")
	head, err := exec.Command(f.git, "-C", root, "rev-parse", "HEAD").Output()
	require.NoError(t, err)
	res, err := f.database.Exec(`INSERT INTO targets (text, period_start, period_end, status, project_id)
		VALUES ('Part A', '2026-12-01', '2026-12-31', 'done', ?)`, f.wb)
	require.NoError(t, err)
	leaf, err := res.LastInsertId()
	require.NoError(t, err)
	_, err = f.database.Exec(`UPDATE terminal_sessions SET target_id = ?, agent_cwd = ? WHERE id = ?`, leaf, root, f.session)
	require.NoError(t, err)
	own := func(context.Context) (map[int64]time.Time, error) {
		return map[int64]time.Time{f.session: time.Now()}, nil
	}
	ready := func(runs func(context.Context) (map[int64]time.Time, error)) error {
		return orchestratorCloseReady(f.database, runs)(context.Background(), f.wb, f.session)
	}

	require.ErrorContains(t, ready(own), "not merged")

	_, err = f.database.Exec(`INSERT INTO watchman_items (workbench_id, session_id, target_id, kind, ref_kind, ref_id, question,
		state, outcome, approved_head, created_at, decided_at)
		VALUES (?, ?, ?, 'merge', 'round', 1, 'feat/x', 'done', 'merged', ?, '2026-12-01T10:00:00Z', '2026-12-01T11:00:00Z')`,
		f.wb, f.session, leaf, strings.TrimSpace(string(head)))
	require.NoError(t, err)
	require.NoError(t, ready(own), "merged and clean, its own agent running")

	require.ErrorContains(t, ready(func(context.Context) (map[int64]time.Time, error) {
		return nil, errors.New("the session host stalled")
	}), "listing the running sessions")

	require.NoError(t, os.WriteFile(filepath.Join(root, "draft.txt"), []byte("wip"), 0o600))
	require.ErrorContains(t, ready(own), "uncommitted changes")
	assert.DirExists(t, root, "the check removes nothing")
}

// TestClose_AfterMergeOverARealRepository (spec 2026-12-29-watchman-manager
// §4.6): the twin's close over the real checks and cleanup. Work that is not
// merged, or not saved, keeps the session, its worktree and its running agent,
// and says so; once merged and clean the agent is stopped, the worktree goes
// and so does the row.
func TestClose_AfterMergeOverARealRepository(t *testing.T) {
	f := newCleanupFixture(t)
	root := f.pushedWorktree("wt", "feat/x")
	head, err := exec.Command(f.git, "-C", root, "rev-parse", "HEAD").Output()
	require.NoError(t, err)
	res, err := f.database.Exec(`INSERT INTO targets (text, period_start, period_end, status, project_id)
		VALUES ('Part A', '2026-12-01', '2026-12-31', 'done', ?)`, f.wb)
	require.NoError(t, err)
	leaf, err := res.LastInsertId()
	require.NoError(t, err)
	_, err = f.database.Exec(`UPDATE terminal_sessions SET target_id = ?, agent_cwd = ? WHERE id = ?`, leaf, root, f.session)
	require.NoError(t, err)
	_, err = f.database.Exec(`INSERT INTO watchman_items (workbench_id, session_id, target_id, kind, ref_kind, ref_id, question,
		state, outcome, approved_head, created_at, decided_at)
		VALUES (?, ?, ?, 'merge', 'round', 1, 'feat/x', 'done', 'merged', ?, '2026-12-01T10:00:00Z', '2026-12-01T11:00:00Z')`,
		f.wb, f.session, leaf, strings.TrimSpace(string(head)))
	require.NoError(t, err)

	started, running := time.Now(), true
	runs := func(context.Context) (map[int64]time.Time, error) {
		if running {
			return map[int64]time.Time{f.session: started}, nil
		}
		return map[int64]time.Time{}, nil
	}
	deps := orchestrator.ToolDeps{
		Run: func(context.Context, int64) (askanswer.LiveRun, bool, error) {
			return askanswer.LiveRun{Run: 1, StartedAt: started}, running, nil
		},
		Stop:         func(context.Context, int64, uint64) error { running = false; return nil },
		SaveLines:    func(context.Context, int64, bool) error { return nil },
		CloseReady:   orchestratorCloseReady(f.database, runs),
		Close:        orchestratorClose(f.database, log.New(io.Discard, "", 0), closeCleanupLock(f.dbPath(), cleanupLockWait), runs),
		NotifyClosed: func(context.Context, int64, int64) error { return nil },
		Now:          time.Now,
	}
	noted := 0
	closeIt := func() error {
		return orchestrator.CloseUnattended(context.Background(), f.database, deps, watchmanact.CloseRequest{
			WorkbenchID: f.wb, SessionID: f.session,
			Still: func(context.Context, *sql.Tx) error { return nil },
			With:  func(*sql.Tx) error { noted++; return nil },
		})
	}
	var kept *watchmanact.CloseRefusal

	draft := filepath.Join(root, "draft.txt")
	require.NoError(t, os.WriteFile(draft, []byte("wip"), 0o600))
	require.ErrorAs(t, closeIt(), &kept)
	assert.Contains(t, kept.Why, "uncommitted changes")
	assert.FileExists(t, draft)
	assert.True(t, running, "its agent was not stopped")

	f.gitIn(root, "add", "draft.txt")
	f.gitIn(root, "commit", "-q", "-m", "after the merge")
	f.gitIn(root, "push", "-q", "origin", "feat/x")
	require.ErrorAs(t, closeIt(), &kept)
	assert.Contains(t, kept.Why, "not merged")
	assert.FileExists(t, draft)
	assert.True(t, running)
	assert.Zero(t, noted)

	f.gitIn(root, "reset", "-q", "--hard", "HEAD~1")
	f.gitIn(root, "push", "-q", "--force", "origin", "feat/x")
	require.NoError(t, closeIt())
	assert.False(t, running)
	assert.NoDirExists(t, root)
	assert.Equal(t, 1, noted)
	_, err = f.database.TerminalDeleteRequestedAt(context.Background(), f.session)
	require.ErrorIs(t, err, db.ErrTerminalSessionNotFound)

	require.NoError(t, closeIt(), "closed again: nothing to do")
	assert.Equal(t, 1, noted)
}

// TestClose_NotifySessionClosed: the notice reaches a listening hub as one
// session_closed request with the ids; with no hub it is an error (the
// tool logs it). ctx's deadline bounds the dial: past it, the hub accepts
// no connection at all. It bounds the exchange too: a hub that is
// connected and never answers fails the notice at the deadline. No case
// waits on the clock: the deadlines have already passed.
func TestClose_NotifySessionClosed(t *testing.T) {
	dir, err := os.MkdirTemp("", "wtclose") // short: a unix socket path is capped
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	at := func() (string, error) { return dir, nil }

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	require.Error(t, notifySessionClosed(ctx, at, hub.DialContext, 3, 9), "no hub")

	ln, err := net.Listen("unix", filepath.Join(dir, hub.SocketName))
	require.NoError(t, err)
	t.Cleanup(func() { _ = ln.Close() })
	var accepts atomic.Int32
	got := make(chan hub.ControlRequest, 3)
	answer := make(chan bool, 3) // true: answer ok; false: hold the connection, never answer
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			accepts.Add(1)
			if <-answer {
				var r hub.ControlRequest
				if err := json.NewDecoder(bufio.NewReader(c)).Decode(&r); err == nil {
					got <- r
				}
				_, _ = c.Write([]byte(`{"op":"session_closed","ok":true}` + "\n"))
			} else {
				<-release
			}
			_ = c.Close()
		}
	}()
	expired, cancelExpired := context.WithDeadline(context.Background(), time.Now())
	defer cancelExpired()

	// Past the deadline: no connection reaches the hub.
	require.Error(t, notifySessionClosed(expired, at, hub.DialContext, 3, 10))
	answer <- true
	require.NoError(t, notifySessionClosed(ctx, at, hub.DialContext, 3, 9))
	assert.Equal(t, hub.ControlRequest{Op: hub.OpSessionClosed, WorkbenchID: 3, SessionID: 9}, <-got)
	assert.Equal(t, int32(1), accepts.Load(), "the expired notice never connected")

	// Connected (a dial that ignores ctx), a hub that never answers: the
	// exchange ends at the deadline already passed.
	answer <- false
	connected := func(_ context.Context, dir string) (*hub.ControlClient, error) { return hub.Dial(dir) }
	require.Error(t, notifySessionClosed(expired, at, connected, 3, 11))
}
