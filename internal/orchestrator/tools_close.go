package orchestrator

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"runtime/debug"
	"slices"
	"strings"
	"time"

	"watchtower/internal/db"
	"watchtower/internal/tools"
	"watchtower/internal/watchmanact"
)

// CloseOutcome is a close's cleanup (cmd: daemonSessionClose, the phone
// close's own): Summary, what it removed; Kept, each worktree or branch it
// left and why, in the owner's words.
type CloseOutcome struct {
	Summary string
	Kept    []string
}

// closeClearTimeout bounds each try of taking the close's mark back, on a
// context of its own (the call's may have ended), as the phone close does.
const closeClearTimeout = 10 * time.Second

// notifyClosedTimeout bounds the hub notice (spec §3.6 step 5).
const notifyClosedTimeout = time.Second

// closeSessionTool is the Watchman goal chat's close (spec
// 2026-12-13-watchman-chat-session-control §3.6): the phone close's steps
// (internal/hub/actions/handlers/session_close.go) on a session of the
// goal's tree. The watchman surface only.
func closeSessionTool(deps ToolDeps) *tools.Tool {
	t := goalWriteTool("close_session",
		"Close a session of this goal: stop it, clean up its worktree and branch, and delete it. "+
			"Unmerged work is kept, and so is the row of a session whose sub-sessions still exist.",
		deps, checkSessionArgs, scopeSession,
		func(ctx context.Context, d *db.DB, a sessionArgs, b tools.Binding) error {
			if b.GoalTargetID == 0 {
				return &tools.ValidationError{Msg: "close_session works only from a goal's Watchman chat"}
			}
			return goalSession(ctx, d, a, b)
		},
		runClose)
	t.Surfaces = []string{tools.SurfaceWatchman}
	return t
}

func runClose(ctx context.Context, d *db.DB, deps ToolDeps, a sessionArgs, call tools.Call) (any, error) {
	id, wb := a.SessionID, call.Binding.WorkbenchID
	if deps.Close == nil {
		return nil, errors.New("no session cleanup in this process")
	}
	// A running sub-session refuses the close before the stop: deleting the
	// parent's row would cut it off the tree.
	running, err := runningChildren(ctx, d, deps, call.Binding.GoalTargetID, id)
	if err != nil {
		return nil, err
	}
	if len(running) > 0 {
		return nil, fmt.Errorf("#%d has running sub-sessions %s; stop or close them first", id, idList(running))
	}
	// 1. Stop, the same stop as stop_session. A failed stop touches nothing.
	run, live, err := runOf(ctx, deps, id)
	if err != nil {
		return nil, fmt.Errorf("#%d did not stop; nothing was cleaned: %w", id, err)
	}
	if live {
		if err := deps.Stop(ctx, id, run.Run); err != nil {
			if errors.Is(err, watchmanact.ErrRunChanged) {
				return nil, fmt.Errorf("#%d did not stop (it was restarted meanwhile); nothing was cleaned", id)
			}
			return nil, fmt.Errorf("#%d did not stop; nothing was cleaned: %w", id, err)
		}
	}
	// 2. Mark. The stamp is this close's own: the clear and the delete act
	// only on it.
	stamp := time.Now().UTC().Format(time.RFC3339Nano)
	marked, err := d.MarkTerminalDeleteRequested(ctx, id, stamp)
	if err != nil {
		return nil, fmt.Errorf("#%d was stopped but not closed: %w", id, err)
	}
	if !marked {
		return nil, fmt.Errorf("#%d is already being closed", id)
	}
	res, err := closeMarked(ctx, d, deps, wb, id, stamp)
	if err != nil {
		return nil, err // a typed zero result would not be a nil any
	}
	return res, nil
}

// closeMarked is the close past its mark: clean up, decide, tell the
// Desktop. A panic here never leaves the row hidden behind the mark: it is
// recovered, the mark taken back (only this close's stamp) and the action
// fails.
func closeMarked(ctx context.Context, d *db.DB, deps ToolDeps, wb, id int64, stamp string) (res sessionResult, err error) {
	defer func() {
		p := recover()
		if p == nil {
			return
		}
		// The value's type and the stack, never the value (FILES-01).
		log.Printf("orchestrator: close_session panicked after the mark (%T)\n%s", p, debug.Stack())
		res, err = sessionResult{}, fmt.Errorf("closing #%d failed part-way; %s", id, clearCloseMark(ctx, d, id, stamp))
	}()
	// 3. Clean up.
	out, err := deps.Close(ctx, wb, id)
	if err != nil {
		// The Desktop's launch recovery of marked rows may have run the same
		// cleanup first and deleted the row: whoever deletes first wins, and
		// the session is closed.
		if gone, _ := closeRowMark(ctx, d, id); gone {
			return closed(ctx, deps, wb, id, ""), nil
		}
		return sessionResult{}, fmt.Errorf("#%d was not cleaned up: %w; %s", id, err, clearCloseMark(ctx, d, id, stamp))
	}
	// 4. Decide.
	if len(out.Kept) > 0 {
		return kept(ctx, d, id, stamp, "kept: "+strings.Join(out.Kept, "; ")), nil
	}
	children, err := childRows(ctx, d, id)
	if err != nil {
		return kept(ctx, d, id, stamp, "kept the row: its sub-sessions could not be read"), nil
	}
	if len(children) > 0 {
		return kept(ctx, d, id, stamp, "kept the row: sub-sessions "+idList(children)+" still exist"), nil
	}
	// A run started again since the stop (a restart from elsewhere) keeps
	// the row, as the phone close does.
	if _, live, err := runOf(ctx, deps, id); err != nil || live {
		return kept(ctx, d, id, stamp, "kept the row: its agent is running again"), nil
	}
	deleted, err := d.DeleteMarkedTerminalSession(ctx, id, stamp)
	if err != nil {
		log.Printf("orchestrator: close_session: deleting #%d failed (%T)", id, err)
		return kept(ctx, d, id, stamp, "kept the row: deleting it failed"), nil
	}
	if !deleted {
		gone, mark := closeRowMark(ctx, d, id)
		switch {
		case gone:
			return closed(ctx, deps, wb, id, out.Summary), nil
		case mark == "":
			return kept(ctx, d, id, stamp, "kept the row: it was reopened meanwhile"), nil
		}
		return kept(ctx, d, id, stamp, "kept the row: another delete holds it"), nil
	}
	return closed(ctx, deps, wb, id, out.Summary), nil
}

// closed is a close whose row is gone: the Desktop hears of it (5), best
// effort.
func closed(ctx context.Context, deps ToolDeps, wb, id int64, summary string) sessionResult {
	if deps.NotifyClosed != nil {
		nctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), notifyClosedTimeout)
		err := deps.NotifyClosed(nctx, wb, id)
		cancel()
		if err != nil {
			// Not the action's failure: the Desktop's reload drops the row.
			log.Printf("orchestrator: close_session: telling the Desktop #%d closed failed (%T)", id, err)
		}
	}
	line := fmt.Sprintf("Closed #%d", id)
	if summary = strings.TrimSpace(summary); summary != "" {
		line += ": " + summary
	}
	return sessionResult{Line: line, Stopped: id}
}

// kept is a close that leaves the row: its mark taken back, the row shown
// stopped.
func kept(ctx context.Context, d *db.DB, id int64, stamp, what string) sessionResult {
	line := fmt.Sprintf("Stopped #%d, %s", id, what)
	if !clearMark(ctx, d, id, stamp) {
		line += "; the row stays hidden until the app's next launch"
	}
	return sessionResult{Line: line, Stopped: id}
}

// clearCloseMark takes the mark back and says whether the row is visible
// again.
func clearCloseMark(ctx context.Context, d *db.DB, id int64, stamp string) string {
	if clearMark(ctx, d, id, stamp) {
		return "it is visible again"
	}
	return "it stays hidden until the app's next launch"
}

// clearMark clears this close's stamp (never another writer's), each try on
// a context of its own; one retry. false when both failed: the Desktop's
// launch recovery of marked rows takes the row over.
func clearMark(ctx context.Context, d *db.DB, id int64, stamp string) bool {
	for range 2 {
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), closeClearTimeout)
		err := d.ClearTerminalDeleteRequested(cctx, id, stamp)
		cancel()
		if err == nil {
			return true
		}
		log.Printf("orchestrator: close_session: clearing #%d's mark failed (%T)", id, err)
	}
	return false
}

// closeRowMark re-reads the row's mark on a context of its own: gone when
// the row is; a failed read is neither.
func closeRowMark(ctx context.Context, d *db.DB, id int64) (gone bool, mark string) {
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), closeClearTimeout)
	defer cancel()
	mark, err := d.TerminalDeleteRequestedAt(cctx, id)
	if errors.Is(err, db.ErrTerminalSessionNotFound) {
		return true, ""
	}
	if err != nil {
		return false, "unread"
	}
	return false, mark
}

// runningChildren are the session's sub-sessions in the goal's tree that
// run: started or running in the database and live on the session host (a
// row the host lists no live run for is stopped). A host that cannot be
// read refuses the close.
func runningChildren(ctx context.Context, d *db.DB, deps ToolDeps, goal, id int64) ([]int64, error) {
	tx, err := d.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, fmt.Errorf("reading the goal's sessions: %w", err)
	}
	tree, err := db.GoalSessionTreeTx(tx, goal)
	_ = tx.Rollback()
	if err != nil {
		return nil, err //nolint:wrapcheck // GoalSessionTreeTx names the target
	}
	live := deps.liveFunc()
	var out []int64
	for _, s := range tree {
		if s.ParentSessionID != id || (s.State != "running" && s.State != "starting") {
			continue
		}
		ok, err := live(ctx, s.ID)
		if err != nil {
			return nil, fmt.Errorf("reading sub-session #%d's run: %w", s.ID, err)
		}
		if ok {
			out = append(out, s.ID)
		}
	}
	slices.Sort(out)
	return out, nil
}

// childRows are every agent row whose parent is id, rows being deleted
// included: deleting the parent would set their parent to NULL (the foreign
// key's ON DELETE SET NULL) and cut them off the tree.
func childRows(ctx context.Context, d *db.DB, id int64) ([]int64, error) {
	rows, err := d.QueryContext(ctx, `SELECT id FROM terminal_sessions WHERE parent_session_id = ? AND kind <> 'shell' ORDER BY id`, id)
	if err != nil {
		return nil, fmt.Errorf("reading #%d's sub-sessions: %w", id, err)
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var c int64
		if err := rows.Scan(&c); err != nil {
			return nil, fmt.Errorf("reading #%d's sub-sessions: %w", id, err)
		}
		out = append(out, c)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reading #%d's sub-sessions: %w", id, err)
	}
	return out, nil
}

// idList is "#1, #2".
func idList(ids []int64) string {
	parts := make([]string, len(ids))
	for i, id := range ids {
		parts[i] = fmt.Sprintf("#%d", id)
	}
	return strings.Join(parts, ", ")
}
