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
	"sync/atomic"
	"time"

	"watchtower/internal/askanswer"
	"watchtower/internal/db"
	"watchtower/internal/logredact"
	"watchtower/internal/tools"
	"watchtower/internal/watchmanact"
	"watchtower/internal/workbenchgit"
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

// removeFolderTimeout bounds the removal of the closed session's own
// folder, which asks the session host for its runs first.
const removeFolderTimeout = 10 * time.Second

// closeSessionTool is the Watchman goal chat's close (spec
// 2026-12-13-watchman-chat-session-control §3.6): the phone close's steps
// (internal/hub/actions/handlers/session_close.go) on a session of the
// goal's tree. The watchman surface only.
func closeSessionTool(deps ToolDeps) *tools.Tool {
	t := goalWriteTool("close_session",
		"Close a session of this goal: stop it, clean up its worktree and branch, and delete it. "+
			"Unmerged work is kept, and so is the row of a session whose sub-sessions still exist.",
		deps, checkSessionArgs, scopeSession, goalSessionClose, runClose)
	t.Surfaces = []string{tools.SurfaceWatchman}
	return t
}

// closeBy is who closes a session: wb, its workbench; goal, the goal chat it is
// closed from (0 = none, the twin after a merge); unattended, that nobody
// asked for this close, so it takes only what is merged and clean; still, asked
// right before each effect of an unattended one, why the session is not its to
// close any more; covered, the same of the session alone, asked in the
// transactions that mark and delete the row and before each removal of the
// cleanup; onMark, written with the mark (its stamp, whether the agent was
// stopped); with, written in the transaction that deletes the row (nil =
// nothing).
type closeBy struct {
	wb, goal   int64
	unattended bool
	still      func(context.Context) error
	covered    func(context.Context, *sql.Tx) error
	onMark     func(tx *sql.Tx, stamp string, stopped bool) error
	with       func(*sql.Tx) error
}

// uncovered is err, a coverage check's answer, in a line's words.
func uncovered(err error) error {
	var refused *tools.ValidationError
	switch {
	case err == nil || errors.As(err, &refused):
		return err
	case errors.Is(err, watchmanact.ErrNotClosable):
		return inWords("it was taken back or is no longer to be closed", err)
	case errors.Is(err, db.ErrCloseMarkLost):
		return inWords("it was taken back, reopened or is being closed elsewhere", err)
	}
	return inWords("whether it is still handed to Watchman could not be read", err)
}

type closeGuardKey struct{}

// CloseGuard says why the cleanup running under ctx may remove nothing more,
// nil = it may go on: an unattended close reads again whether the session is
// still Watchman's to close. deps.Close asks it before each removal.
func CloseGuard(ctx context.Context) error {
	if guard, ok := ctx.Value(closeGuardKey{}).(func(context.Context) error); ok {
		return guard(ctx)
	}
	return nil
}

func runClose(ctx context.Context, d *db.DB, deps ToolDeps, a sessionArgs, call tools.Call) (any, error) {
	b := call.Binding
	by := closeBy{wb: b.WorkbenchID, goal: b.GoalTargetID, unattended: b.Unattended,
		still:   func(ctx context.Context) error { return stillCloses(ctx, d, b, a.SessionID) },
		covered: func(ctx context.Context, tx *sql.Tx) error { return closeScope(ctx)(tx, b, a.SessionID) }}
	if b.Unattended { // so the owner's Take back lifts the mark (db.LiftUncoveredCloses)
		by.onMark = func(tx *sql.Tx, stamp string, stopped bool) error {
			return d.SetWatchmanCloseIntent(tx, db.WatchmanCloseIntent{WorkbenchID: b.WorkbenchID, SessionID: a.SessionID,
				Stamp: stamp, Stopped: stopped, Checkin: true})
		}
		by.with = func(tx *sql.Tx) error {
			_, err := db.DropWatchmanCloseIntent(ctx, tx, a.SessionID)
			return err
		}
	}
	res, stopped, err := closeSession(ctx, d, deps, by, a.SessionID)
	switch {
	case err == nil:
		return res, nil
	case stopped && b.Unattended:
		return stoppedOnly("close_session", a.SessionID, err), nil
	}
	return nil, err // a typed zero result would not be a nil any
}

// closeSession is the whole close of session id; stopped: it stopped the agent,
// whatever came after.
func closeSession(ctx context.Context, d *db.DB, deps ToolDeps, by closeBy, id int64) (res sessionResult, stopped bool, err error) {
	if deps.Close == nil {
		return res, false, errors.New("no session cleanup in this process")
	}
	if deps.SaveLines == nil {
		return res, false, errors.New("nothing keeps the owner's lines in this process")
	}
	// A running sub-session refuses the close before the stop: deleting the
	// parent's row would cut it off the tree. A close from no goal chat has no
	// tree: checkinCloseLook refuses it for any sub-session at all.
	if by.goal != 0 {
		running, err := runningChildren(ctx, d, deps, by.goal, id)
		if err != nil {
			return res, false, err
		}
		if len(running) > 0 {
			return res, false, refusedf("#%d has running sub-sessions %s; stop or close them first", id, idList(running))
		}
	}
	// 1. Stop, the same stop as stop_session (deps.Stop with the launch
	// read; not stopLaunch, whose words are stop_session's). A failed stop
	// touches nothing, and every refusal says so in the spec's words. The run
	// is read before a check-in's look, which may take long.
	run, live, err := runOf(ctx, deps, id)
	if err != nil {
		return res, false, fmt.Errorf("#%d did not stop; nothing was cleaned: %w", id, err)
	}
	if err := checkinCloseLook(ctx, d, deps, by, id, run, live); err != nil {
		return res, false, tools.Permanent(fmt.Errorf("#%d was not stopped: %w", id, err))
	}
	// The cleanup and the delete take what the owner wrote in the session with
	// them: it is saved before the stop, which a failure then spares the agent,
	// and again after it, for what came in between.
	if err := saveLines(ctx, deps, id, !live); err != nil {
		return res, false, wordedf("#%d was not stopped: %w", id, err)
	}
	if live {
		if by.unattended { // the save may be the first to read a line of his
			if err := by.still(ctx); err != nil {
				return res, false, tools.Permanent(fmt.Errorf("#%d was not stopped: %w", id, err))
			}
		}
		if err := deps.Stop(ctx, id, run.Run); err != nil {
			if errors.Is(err, watchmanact.ErrRunChanged) {
				return res, false, refusedf("#%d did not stop; nothing was cleaned: it was restarted meanwhile", id)
			}
			return res, false, fmt.Errorf("#%d did not stop; nothing was cleaned: %w", id, err)
		}
		if err := saveLines(ctx, deps, id, true); err != nil {
			return res, true, wordedf("#%d was stopped but not cleaned up: %w", id, err)
		}
	}
	res, err = finishClose(ctx, d, deps, by, id, live)
	return res, live, err
}

// saveLines keeps what the owner wrote in session id; stopped: its agent is
// not running, whatever its row says of a turn. The error is a
// *watchmanact.CloseRefusal that says so, or ctx's own when that ended.
func saveLines(ctx context.Context, deps ToolDeps, id int64, stopped bool) error {
	err := deps.SaveLines(ctx, id, stopped)
	if err == nil {
		return nil
	}
	if ctx.Err() != nil {
		return ctx.Err() //nolint:wrapcheck // the close was cut, nothing refused it
	}
	log.Printf("orchestrator: saving the owner's lines of #%d before its close: %s", id, logredact.Class(err))
	refused := &watchmanact.CloseRefusal{Why: "could not save what you wrote in this session"}
	return inWords(refused.Why, refused)
}

// alreadyClosed is the close of a session another close finished first: its row
// is gone, so nothing is cleaned and nobody is told twice.
func alreadyClosed(id int64, stopped bool) sessionResult {
	res := sessionResult{Line: fmt.Sprintf("#%d is already closed", id), closed: true}
	if stopped {
		res.Stopped = id
	}
	return res
}

// finishClose is the close past its stop: the check-in's second look, the
// mark, the cleanup, the delete. stopped: this close stopped the agent (else it
// was not running).
func finishClose(ctx context.Context, d *db.DB, deps ToolDeps, by closeBy, id int64, stopped bool) (sessionResult, error) {
	wb, was := by.wb, "was not running and was"
	if stopped {
		was = "was stopped but"
	}
	if gone, _ := closeRowMark(ctx, d, id); gone {
		return alreadyClosed(id, stopped), nil
	}
	if by.unattended {
		if err := checkinCleanLook(ctx, deps, by, id); err != nil {
			return sessionResult{}, tools.Permanent(wordedf("#%d %s not cleaned up: %w", id, was, err))
		}
		// Nobody asked for this cleanup: its git writes run no repository hook.
		ctx = workbenchgit.WithUnattendedCheckout(ctx)
	}
	// 2. A session with sub-session rows is never marked: its row stays
	// (deleting it would cut them off the tree), and a mark a crash left
	// behind would let the Desktop's launch recovery delete it. Its cleanup
	// runs unmarked.
	children, err := childRows(ctx, d, id)
	if err != nil {
		return sessionResult{}, wordedf("#%d %s not closed: %w", id, was, inWords("its sub-sessions could not be read", err))
	}
	if len(children) > 0 {
		if by.unattended { // one that appeared since the look may work in the worktree
			return sessionResult{}, wordedf("#%d %s not cleaned up: %w", id, was, childrenKeepRow(children))
		}
		// Another close (the phone's, a Desktop delete) that claimed the row
		// owns its cleanup: this one runs none of its own.
		mark, err := d.TerminalDeleteRequestedAt(ctx, id)
		if err != nil {
			return sessionResult{}, fmt.Errorf("#%d %s not closed: %w", id, was, err)
		}
		if mark != "" {
			return sessionResult{}, fmt.Errorf("#%d is already being closed elsewhere; nothing was cleaned", id)
		}
		return cleanUnmarked(ctx, deps, wb, id, children, stopped, was)
	}
	// 3. Mark. The stamp is this close's own: the clear and the delete act
	// only on it. An unattended close is refused in the mark's transaction once
	// the session was taken back: whichever commits first wins.
	stamp := time.Now().UTC().Format(time.RFC3339Nano)
	c := closing{wb: wb, id: id, stamp: stamp, stopped: stopped, with: by.with}
	var refused error
	var onMark func(*sql.Tx) error
	if by.unattended {
		c.covered = by.covered
		onMark = func(tx *sql.Tx) error {
			if refused = uncovered(by.covered(ctx, tx)); refused != nil || by.onMark == nil {
				return refused
			}
			return by.onMark(tx, stamp, stopped)
		}
	}
	marked, err := d.MarkTerminalClosing(ctx, id, stamp, onMark)
	if refused != nil {
		return sessionResult{}, wordedf("#%d %s not closed: %w", id, was, refused)
	}
	if err != nil {
		return sessionResult{}, wordedf("#%d %s not closed: %w", id, was, inWords("its close could not be recorded", err))
	}
	res, err := sessionResult{}, refusedf("#%d is already being closed", id)
	if marked {
		res, err = closeMarked(ctx, d, deps, c)
	} else if gone, _ := closeRowMark(ctx, d, id); gone {
		return alreadyClosed(id, stopped), nil
	}
	if err != nil && by.unattended {
		switch {
		case stopped:
			err = wordedf("#%d was stopped; %w", id, err) // these errors do not say it
		case marked && by.goal != 0:
			// The cleanup began and may have removed something: an effect, so
			// the write is applied and costs its place of the budget, as a stop
			// alone does (stoppedOnly).
			return sessionResult{Line: appliedLine("close_session", id, wordedf("#%d was not running; %w", id, err))}, nil
		}
	}
	return res, err
}

// closing is one marked close of session id: stamp, its own mark; stopped,
// whether it stopped the agent (else it was not running); covered (nil = the
// owner's own close, not asked) and with, closeBy's.
type closing struct {
	wb, id  int64
	stamp   string
	stopped bool
	covered func(context.Context, *sql.Tx) error
	with    func(*sql.Tx) error
}

// guarded is ctx whose CloseGuard asks c.covered as if the row were not marked;
// refused is what it answered first, nil = nothing against. The cleanup may ask
// from several goroutines.
func (c closing) guarded(ctx context.Context, d *db.DB) (_ context.Context, refused func() error) {
	var first atomic.Pointer[error]
	refused = func() error {
		if err := first.Load(); err != nil {
			return *err
		}
		return nil
	}
	if c.covered == nil {
		return ctx, refused
	}
	return context.WithValue(ctx, closeGuardKey{}, func(ctx context.Context) error {
		if err := refused(); err != nil {
			return err
		}
		err := uncovered(d.CheckMarkedSession(ctx, c.id, c.stamp, func(tx *sql.Tx) error { return c.covered(ctx, tx) }))
		if err != nil {
			first.CompareAndSwap(nil, &err)
		}
		return err
	}), refused
}

// takenBack is the line of a marked close whose session is not Watchman's to
// close any more (why): the row stays, and what the cleanup had removed by then
// (summary) is said, since nothing brings it back.
func takenBack(why error, summary string) string {
	what := "kept the row: " + lineWords(why)
	if summary = strings.TrimSpace(summary); summary != "" {
		what += "; the cleanup had already done: " + summary
	}
	return what
}

// keptResult is a close that kept something: what follows how the agent was
// found, and Stopped only for an agent this close stopped.
func keptResult(id int64, stopped bool, what string) sessionResult {
	if stopped {
		return sessionResult{Line: fmt.Sprintf("Stopped #%d, %s", id, what), Stopped: id}
	}
	return sessionResult{Line: fmt.Sprintf("#%d was not running; %s", id, what)}
}

// checkinCleanLook is why a check-in may not clean up session id now that no
// agent of it runs. The agent may have committed until its stop (the cleanup's
// own re-checks pass pushed work that is not merged), and the owner may have
// reopened the session, or taken it back, since: the look at the work comes
// first, it is the slow one. A host that cannot be read refuses. Its caller
// makes every answer permanent, as checkinCloseLook's.
func checkinCleanLook(ctx context.Context, deps ToolDeps, by closeBy, id int64) error {
	if err := deps.CloseReady(ctx, by.wb, id); err != nil {
		return inWords("its work could not be confirmed merged and clean", err)
	}
	if _, live, err := runOf(ctx, deps, id); err != nil {
		return inWords("whether it runs could not be read", err)
	} else if live {
		return refusedf("it runs again")
	}
	return by.still(ctx)
}

// childrenKeepRow refuses a check-in's close: the sub-sessions keep the
// session's row.
func childrenKeepRow(children []int64) error {
	return refusedf("sub-sessions %s still exist, so its row would stay", idList(children))
}

// checkinCloseLook is why a check-in may not stop session id to close it: it
// closes only what is merged and clean and has no child rows, and learns it
// before the stop (the owner's close may stop first and keep the rest). run
// and live were read before the look: a session restarted or reopened during
// it is the owner's again. An attended close passes.
//
// Its caller makes every answer permanent (tools.Permanent), a read that
// failed too: the row ends failed and dismissed with the reason on it, no card
// waits, and the next check-in decides again.
func checkinCloseLook(ctx context.Context, d *db.DB, deps ToolDeps, by closeBy, id int64, run askanswer.LiveRun, live bool) error {
	if !by.unattended {
		return nil
	}
	if deps.CloseReady == nil {
		return errors.New("whether it may be closed cannot be read here")
	}
	if err := deps.CloseReady(ctx, by.wb, id); err != nil {
		return err //nolint:wrapcheck // CloseReady names what keeps it
	}
	children, err := childRows(ctx, d, id)
	if err != nil {
		return err
	}
	if len(children) > 0 {
		return childrenKeepRow(children)
	}
	now, nowLive, err := runOf(ctx, deps, id)
	if err != nil {
		return err
	}
	if nowLive != live || now.Run != run.Run || !now.StartedAt.Equal(run.StartedAt) {
		return refusedf("it was restarted or stopped meanwhile")
	}
	return by.still(ctx)
}

// errClosePanicked is a cleanup that panicked (cleanUp).
var errClosePanicked = errors.New("the cleanup panicked")

// cleanUp is deps.Close with its panic recovered: the cleanup is the one
// step past the mark that runs foreign code (git, the file system), and a
// panic there must not leave the row hidden behind the mark. Only it: a
// panic after the delete must never read "it is visible again".
func cleanUp(ctx context.Context, deps ToolDeps, wb, id int64) (out CloseOutcome, err error) {
	defer func() {
		if p := recover(); p != nil {
			// The value's type and the stack, never the value (FILES-01).
			log.Printf("orchestrator: close_session's cleanup panicked (%T)\n%s", p, debug.Stack())
			out, err = CloseOutcome{}, errClosePanicked
		}
	}()
	return deps.Close(ctx, wb, id)
}

// cleanUnmarked is the close of a session that still has sub-session
// rows: its cleanup runs, its row is never marked nor deleted, and the
// line says why it stays. A failed or panicked cleanup has no mark to take
// back. stopped and was: finishClose's, whether the agent was stopped and the
// words for it.
func cleanUnmarked(ctx context.Context, deps ToolDeps, wb, id int64, children []int64, stopped bool, was string) (sessionResult, error) {
	out, err := cleanUp(ctx, deps, wb, id)
	if errors.Is(err, errClosePanicked) {
		return sessionResult{}, fmt.Errorf("closing #%d failed part-way; its row stays", id)
	}
	if err != nil {
		return sessionResult{}, fmt.Errorf("#%d %s not cleaned up: %w", id, was, err)
	}
	line := fmt.Sprintf("kept the row: sub-sessions %s still exist", idList(children))
	switch summary := strings.TrimSpace(out.Summary); {
	case len(out.Kept) > 0:
		line += "; kept: " + strings.Join(out.Kept, "; ")
	case summary != "":
		line += "; " + summary
	}
	return keptResult(id, stopped, line), nil
}

// closeMarked is the close past its mark: clean up, decide, tell the
// Desktop. Everything between the mark and the delete (the cleanup and
// the re-checks) is settleMarked; a failure or a panic there takes the
// mark back (only this close's stamp) and the action fails. The notice
// after the delete is best effort (closed).
func closeMarked(ctx context.Context, d *db.DB, deps ToolDeps, c closing) (sessionResult, error) {
	id := c.id
	res, summary, gone, err := settleMarked(ctx, d, deps, c)
	if errors.Is(err, errClosePanicked) {
		// A panic past the delete would leave nothing to take back: the row
		// is gone, and the close says so.
		if g, _ := closeRowMark(ctx, d, id); g {
			return closed(ctx, deps, c, summary), nil
		}
		return sessionResult{}, wordedf("closing #%d failed part-way; %s", id, clearCloseMark(ctx, d, id, c.stamp))
	}
	if err != nil {
		return sessionResult{}, err
	}
	if gone {
		return closed(ctx, deps, c, summary), nil
	}
	return res, nil
}

// settleMarked runs the cleanup and decides: gone (the row is deleted,
// summary what the cleanup removed) or a kept result. A panic anywhere in it
// is errClosePanicked.
func settleMarked(ctx context.Context, d *db.DB, deps ToolDeps, c closing) (res sessionResult, summary string, gone bool, err error) {
	id, stamp := c.id, c.stamp
	defer func() {
		if p := recover(); p != nil {
			// The value's type and the stack, never the value (FILES-01).
			log.Printf("orchestrator: close_session panicked past its mark (%T)\n%s", p, debug.Stack())
			err = errClosePanicked
		}
	}()
	// 4. Clean up.
	gctx, refused := c.guarded(ctx, d)
	out, err := cleanUp(gctx, deps, c.wb, id)
	if errors.Is(err, errClosePanicked) {
		return sessionResult{}, "", false, err
	}
	if why := refused(); why != nil {
		if g, _ := closeRowMark(ctx, d, id); g {
			return sessionResult{}, out.Summary, true, nil
		}
		return notCovered(ctx, d, c, why, out.Summary)
	}
	if err != nil {
		// The Desktop's launch recovery of marked rows may have run the same
		// cleanup first and deleted the row: whoever deletes first wins, and
		// the session is closed.
		if g, _ := closeRowMark(ctx, d, id); g {
			return sessionResult{}, "", true, nil
		}
		return sessionResult{}, "", false, wordedf("#%d was not cleaned up: %w; %s", id,
			inWords("its cleanup failed part-way", err), clearCloseMark(ctx, d, id, stamp))
	}
	// 5. Decide.
	if len(out.Kept) > 0 {
		return notDone(ctx, d, c, "kept: "+strings.Join(out.Kept, "; "))
	}
	children, err := childRows(ctx, d, id)
	if err != nil {
		return notDone(ctx, d, c, "kept the row: its sub-sessions could not be read")
	}
	if len(children) > 0 {
		return kept(ctx, d, c, "kept the row: sub-sessions "+idList(children)+" still exist"), "", false, nil
	}
	// A run started again since the stop (a restart from elsewhere) keeps
	// the row, as the phone close does.
	const runsAgain = "kept the row: its agent is running again"
	if _, live, err := runOf(ctx, deps, id); err != nil {
		return notDone(ctx, d, c, runsAgain)
	} else if live {
		return kept(ctx, d, c, runsAgain), "", false, nil
	}
	// The delete re-checks the children in its own statement: a sub-session
	// launched since the check above keeps the row. So does a Take back that
	// committed first.
	var why error
	var check func(*sql.Tx) error
	if c.covered != nil {
		check = func(tx *sql.Tx) error {
			why = uncovered(c.covered(ctx, tx))
			return why
		}
	}
	deleted, err := d.DeleteMarkedChildlessTerminalSession(ctx, id, stamp, check, c.with)
	if why != nil {
		return notCovered(ctx, d, c, why, out.Summary)
	}
	if err != nil {
		log.Printf("orchestrator: close_session: deleting #%d failed (%T)", id, err)
		return notDone(ctx, d, c, "kept the row: deleting it failed")
	}
	if !deleted {
		g, mark := closeRowMark(ctx, d, id)
		switch {
		case g:
			return sessionResult{}, out.Summary, true, nil
		case mark == "":
			return kept(ctx, d, c, "kept the row: it was reopened meanwhile"), "", false, nil
		case mark == stamp:
			// Still this close's own claim: only a child held the delete.
			if children, err := childRows(ctx, d, id); err == nil && len(children) > 0 {
				return kept(ctx, d, c, "kept the row: sub-sessions "+idList(children)+" still exist"), "", false, nil
			}
			return kept(ctx, d, c, "kept the row: a sub-session holds it"), "", false, nil
		}
		return kept(ctx, d, c, "kept the row: another delete holds it"), "", false, nil
	}
	return sessionResult{}, out.Summary, true, nil
}

// notDone is settleMarked's answer for a step that failed or left something:
// kept with what, or, for a close nobody asked for whose process is stopping,
// an error. Its context was cancelled, so what may be only the cut, not a
// reason to keep the session: the mark is taken back and the next pass tries
// again.
func notDone(ctx context.Context, d *db.DB, c closing, what string) (sessionResult, string, bool, error) {
	if err := ctx.Err(); c.covered != nil && errors.Is(err, context.Canceled) {
		return sessionResult{}, "", false, wordedf("#%d was not closed: %w; %s", c.id,
			inWords("the close was cut short", err), clearCloseMark(ctx, d, c.id, c.stamp))
	}
	return kept(ctx, d, c, what), "", false, nil
}

// notCovered is settleMarked's answer for a session the close may not take any
// more (why, uncovered's). A read that failed is notDone; a real answer stays
// one while the process stops, since the next pass may never ask again.
func notCovered(ctx context.Context, d *db.DB, c closing, why error, summary string) (sessionResult, string, bool, error) {
	var refused *tools.ValidationError
	what := takenBack(why, summary)
	if errors.As(why, &refused) || errors.Is(why, watchmanact.ErrNotClosable) || errors.Is(why, db.ErrCloseMarkLost) {
		return kept(ctx, d, c, what), "", false, nil
	}
	return notDone(ctx, d, c, what)
}

// closed is a close whose row is gone: the Desktop hears of it (5) and the
// session's own folder goes, both best effort.
func closed(ctx context.Context, deps ToolDeps, c closing, summary string) sessionResult {
	id := c.id
	if err := notifyClosed(ctx, deps, c.wb, id); err != nil {
		// Not the action's failure: the Desktop's reload drops the row.
		log.Printf("orchestrator: close_session: telling the Desktop #%d closed failed (%T)", id, err)
	}
	if err := removeFolder(ctx, deps, id); err != nil {
		// Not the action's failure either: the daemon's sweep takes the folder.
		log.Printf("orchestrator: close_session: removing #%d's folder failed (%T)", id, err)
	}
	res := sessionResult{Line: fmt.Sprintf("Closed #%d", id), closed: true}
	if summary = strings.TrimSpace(summary); summary != "" {
		res.Line += ": " + summary
	}
	if c.stopped {
		res.Stopped = id
	}
	return res
}

// notifyClosed is deps.NotifyClosed on a context of its own, bounded by
// notifyClosedTimeout; a panic in it is an error: the row is gone, and the
// close must say so.
func notifyClosed(ctx context.Context, deps ToolDeps, wb, id int64) (err error) {
	if deps.NotifyClosed == nil {
		return nil
	}
	defer func() {
		if p := recover(); p != nil {
			log.Printf("orchestrator: close_session's notice panicked (%T)\n%s", p, debug.Stack())
			err = errors.New("the notice panicked")
		}
	}()
	nctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), notifyClosedTimeout)
	defer cancel()
	return deps.NotifyClosed(nctx, wb, id)
}

// removeFolder is deps.RemoveFolder on a context of its own, bounded by
// removeFolderTimeout; a panic in it is an error, as in notifyClosed.
func removeFolder(ctx context.Context, deps ToolDeps, id int64) (err error) {
	if deps.RemoveFolder == nil {
		return nil
	}
	defer func() {
		if p := recover(); p != nil {
			log.Printf("orchestrator: close_session's folder removal panicked (%T)\n%s", p, debug.Stack())
			err = errors.New("the folder removal panicked")
		}
	}()
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), removeFolderTimeout)
	defer cancel()
	return deps.RemoveFolder(rctx, id)
}

// kept is a close that leaves the row: its mark taken back, the row shown
// stopped.
func kept(ctx context.Context, d *db.DB, c closing, what string) sessionResult {
	if !clearMark(ctx, d, c.id, c.stamp) {
		what += "; the row " + staysHidden
	}
	return keptResult(c.id, c.stopped, what)
}

// clearCloseMark takes the mark back and says whether the row is visible
// again.
func clearCloseMark(ctx context.Context, d *db.DB, id int64, stamp string) string {
	if clearMark(ctx, d, id, stamp) {
		return "it is visible again"
	}
	return "it " + staysHidden
}

// staysHidden says what becomes of a row whose mark could not be taken back.
// Who comes first is not known: the app's recovery of marked rows (at its launch
// or when its watch of the hub reconnects) finishes the delete, or, for a close
// of the twin's own, its next pass shows the row again
// (watchmanact.Twin.SettleCloses).
const staysHidden = "stays hidden until Watchtower tries again"

// clearMark clears this close's stamp (never another writer's), each try on
// a context of its own; one retry. false when both failed (staysHidden).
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

// startingGrace is how long a sub-session row stays "starting" after its
// launch while its run may not be on the host yet: a younger one counts as
// running.
const startingGrace = 5 * time.Minute

// runningChildren are the session's sub-sessions in the goal's tree that
// run: one the host lists live (running or starting), and a starting one
// launched less than startingGrace ago (by deps' clock) even with no run on
// the host yet. An older starting row with no run is stopped, so a launch
// that never came up does not block the close. A host or a row that cannot
// be read refuses the close.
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
		if s.State == "starting" {
			fresh, err := startedWithin(ctx, d, s.ID, deps.now(), startingGrace)
			if err != nil {
				return nil, err
			}
			if fresh {
				out = append(out, s.ID)
				continue
			}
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

// startedWithin: row id was launched less than grace before now. The
// launch is the later of created_at and last_active_at: every launch writes
// one of them — an insert both, a reopen or a Start fresh (the Desktop's
// TerminalSessionQueries.touch, sessionstart's reopen) last_active_at, a
// placement created_at — so an old row relaunched just now is fresh. A row
// gone meanwhile is not running; a stamp that cannot be parsed counts as
// fresh (the close is refused rather than cut a launch off).
func startedWithin(ctx context.Context, d *db.DB, id int64, now time.Time, grace time.Duration) (bool, error) {
	var launched string
	err := d.QueryRowContext(ctx, `SELECT MAX(created_at, last_active_at) FROM terminal_sessions WHERE id = ?`, id).Scan(&launched)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("reading sub-session #%d's start: %w", id, err)
	}
	at, err := time.Parse(time.RFC3339, launched)
	if err != nil {
		return true, nil //nolint:nilerr // an unreadable stamp counts as a fresh launch
	}
	return now.Sub(at) < grace, nil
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
