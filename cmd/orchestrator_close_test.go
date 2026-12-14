package cmd

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/askanswer"
	"watchtower/internal/db"
	"watchtower/internal/hub"
	"watchtower/internal/orchestrator"
	"watchtower/internal/tools"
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
		Run:   func(context.Context, int64) (askanswer.LiveRun, bool, error) { return askanswer.LiveRun{}, false, nil },
		Stop:  func(context.Context, int64, uint64) error { return nil },
		Close: orchestratorClose(f.database, log.New(io.Discard, "", 0), closeCleanupLock(f.dbPath(), cleanupLockWait)),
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
	assert.Equal(t, fmt.Sprintf("Stopped #%d, kept: worktree %s: uncommitted changes", f.session, filepath.Base(root)), line)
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

// TestClose_NotifySessionClosed: the notice reaches a listening hub as one
// session_closed request with the ids; with no hub it is an error (the
// tool logs it), and a hub that never answers is cut at ctx's deadline.
func TestClose_NotifySessionClosed(t *testing.T) {
	dir, err := os.MkdirTemp("", "wtclose") // short: a unix socket path is capped
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	at := func() (string, error) { return dir, nil }

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	require.Error(t, notifySessionClosed(ctx, at, 3, 9), "no hub")

	ln, err := net.Listen("unix", filepath.Join(dir, hub.SocketName))
	require.NoError(t, err)
	t.Cleanup(func() { _ = ln.Close() })
	got := make(chan hub.ControlRequest, 2)
	answer := make(chan bool, 2) // true: answer ok; false: hold the connection, never answer
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			var r hub.ControlRequest
			if err := json.NewDecoder(bufio.NewReader(c)).Decode(&r); err == nil {
				got <- r
			}
			if <-answer {
				_, _ = c.Write([]byte(`{"op":"session_closed","ok":true}` + "\n"))
			} else {
				<-release
			}
			_ = c.Close()
		}
	}()

	answer <- true
	require.NoError(t, notifySessionClosed(ctx, at, 3, 9))
	r := <-got
	assert.Equal(t, hub.ControlRequest{Op: hub.OpSessionClosed, WorkbenchID: 3, SessionID: 9}, r)

	// A hub that reads and never answers: the read ends at ctx's deadline
	// (already passed here, so no wall-clock wait).
	short, cancelShort := context.WithDeadline(context.Background(), time.Now())
	defer cancelShort()
	answer <- false
	require.Error(t, notifySessionClosed(short, at, 3, 9))
	<-got
}
