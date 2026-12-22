package sessionstart

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"strconv"
	"time"

	"watchtower/internal/db"
	"watchtower/internal/fsutil"
)

// ErrResumeEnded is Resume's answer when the resumed run ended within the
// launch watch: the agent refused to resume (its conversation is gone) or
// failed at start.
var ErrResumeEnded = errors.New("the resumed run ended at once")

// Resume reopens session sessionID with its stored conversation, as the
// Desktop's open does (reopen, under the control connection's lease): a run
// that is live is answered as is, a stopped one resumes in its launch folder.
// A row that is gone or being deleted is an error; so is a run that ended
// within the launch watch (ErrResumeEnded). Two Go opens of one session —
// this one and a phone open or `session resume`, in this process or another
// — take the row's reopen lock (lockReopen) in turn, so the second answers
// the first's run. A Desktop launch takes no lock; the host refuses a second
// live run of the row (sessionhost.ErrRowRunning) and this answers that run.
func (p *Port) Resume(ctx context.Context, sessionID int64) error {
	return p.resume(ctx, sessionID, nil)
}

// ErrStillStarting is Resume's answer for a row a start is still placing
// (Starting…, #3471): that start launches it; nothing was launched here.
var ErrStillStarting = errors.New("the session is still starting: its start launches it")

// ErrWakeStarting is Wake's ErrWakeSkipped for a row a start is still
// placing: the message waits for the run that start brings up.
var ErrWakeStarting = fmt.Errorf("%w: the session is still starting", ErrWakeSkipped)

// ErrReopenBusy is Wake's answer when another open held the row's reopen
// lock past the guard's LockWait: nothing was read or launched.
var ErrReopenBusy = errors.New("another open of the session holds its reopen lock")

// ErrWakeSkipped is Wake's answer when, under the row's reopen lock, the
// wake no longer holds: the host lists a live run of the row (ErrWakeLive,
// which wraps it), or Admit said no. Nothing was launched.
var ErrWakeSkipped = errors.New("the wake no longer holds")

// ErrWakeLive is Wake's ErrWakeSkipped when the host lists a live run of
// the row: the session runs, so the caller counts it live.
var ErrWakeLive = fmt.Errorf("%w: the session has a live run", ErrWakeSkipped)

// ErrWakeRaced is Wake's answer when Admit said yes but the host refused
// the launch as row_running: a launch outside the reopen lock (the
// Desktop's click or Restart, a new session's first launch) won the row
// between the list and the launch. The session runs; the wake did not
// bring it up.
var ErrWakeRaced = errors.New("another launch of the session won the row")

// ErrWakeReplaced is Wake's answer when Admit said yes but the row the
// launch's touch would update no longer matches the read Admit judged:
// its conversation id changed (the Desktop's Start fresh, or its undo,
// #2965), or it was marked deleting or deleted since. Nothing was
// launched and the row was not touched; the caller drops the admitted
// wake uncharged and decides again on a later tick. Returned before Admit
// too, for a row marked deleting or gone since the wake was planned (no
// wake row is opened then). Returned after the launch too, for a row a
// delete marked between the touch and the launch: the run just launched
// is stopped first (the row's touch did happen then).
var ErrWakeReplaced = errors.New("the session's conversation was replaced while the wake was admitted")

// ErrNoRowGuard is Wake's answer when the session host does not advertise
// sessionhost.FeatureRowGuard (an older host alive across an update): it
// would launch a second run beside a racing open, so the wake does not
// run. Nothing was admitted or launched; Desktop opens are unchanged.
var ErrNoRowGuard = errors.New("the session host does not refuse a second run of a row (an older host)")

// NoRowGuardError is ErrNoRowGuard naming the host process that answered
// (HostPid, from its HelloOK): one pid is one host epoch, so a caller that
// retries can tell the same old host from a restarted one.
type NoRowGuardError struct{ HostPid int }

func (e *NoRowGuardError) Error() string {
	return fmt.Sprintf("%v, pid %d", ErrNoRowGuard, e.HostPid)
}

func (e *NoRowGuardError) Unwrap() error { return ErrNoRowGuard }

// WakeGuard narrows Resume to the deliverer's wake.
type WakeGuard struct {
	// LockWait bounds the wait for the row's reopen lock (the deliverer
	// waits under the workbench folders lock); past it Wake returns
	// ErrReopenBusy. Zero waits until ctx is done.
	LockWait time.Duration
	// Admit runs under the reopen lock once the host lists no live run of
	// the row, just before the launch: it re-reads whether the wake still
	// holds (and records it). live is the rows the host lists running in
	// this scope, read under the lock, so a session another launcher
	// started since the caller's own list counts. false returns
	// ErrWakeSkipped; an error is returned wrapped. Nothing is launched in
	// either case.
	Admit func(ctx context.Context, live map[int64]bool) (bool, error)
	// Unit names the background unit the woken agent runs as (asked once
	// Admit said yes): its launch env carries the admitted background origin
	// (aiconsent.ChildEnv), so the agent's own watchtower calls are
	// background, admitted under that unit. nil launches with no origin.
	Unit func() string
	// StillOn runs after Admit and the agent's install, right before the
	// launch's touch: false (or an error) launches nothing and returns
	// ErrWakeOff, with the row untouched. It catches a wake switch turned
	// off while the install ran.
	StillOn func(ctx context.Context) (bool, error)
}

// ErrWakeOff is Wake's answer when Admit said yes but StillOn, read right
// before the launch, said no: nothing was launched or touched; the caller
// drops the admitted wake uncharged.
var ErrWakeOff = errors.New("agent wakes were turned off before the launch")

func (g *WakeGuard) lockWait() time.Duration {
	if g == nil {
		return 0
	}
	return g.LockWait
}

// Wake is Resume for the deliverer's wake (spec §4.4): the reopen lock is
// waited for at most g.LockWait, and under it a live run of the row or a
// false Admit skips the wake instead of answering it running.
func (p *Port) Wake(ctx context.Context, sessionID int64, g WakeGuard) error {
	return p.resume(ctx, sessionID, &g)
}

func (p *Port) resume(ctx context.Context, sessionID int64, g *WakeGuard) error {
	if p.closed.Load() {
		return errPortClosed
	}
	r, err := loadExistingRow(ctx, p.d.DB, sessionID)
	if err != nil {
		return err
	}
	d := p.d
	d.host = p.control.lease
	d.wake = g
	res, err := reopen(ctx, d, r)
	if err != nil {
		return err
	}
	if res.State == StateStarting {
		return ErrStillStarting
	}
	info, ok, err := p.find(ctx, sessionID)
	if err != nil {
		return fmt.Errorf("reading session %d's run after the resume: %w", sessionID, err)
	}
	if !ok || info.Exited {
		if ok && info.Code != nil {
			return fmt.Errorf("%w (exit code %d)", ErrResumeEnded, *info.Code)
		}
		return ErrResumeEnded
	}
	return nil
}

// loadExistingRow is session sessionID as reopen reads it; a row that is
// gone or being deleted (#1716) is never reopened.
func loadExistingRow(ctx context.Context, q *db.DB, sessionID int64) (existingRow, error) {
	r := existingRow{id: sessionID}
	var wb sql.NullInt64
	err := q.QueryRowContext(ctx, `SELECT project_id, kind, folder_path, COALESCE(claude_session_id, '')
		FROM terminal_sessions WHERE id = ? AND `+db.NotDeletingSQL, sessionID).Scan(&wb, &r.kind, &r.folder, &r.agentSessionID)
	if errors.Is(err, sql.ErrNoRows) {
		return r, fmt.Errorf("session %d: %w", sessionID, db.ErrTerminalSessionNotFound)
	}
	if err != nil {
		return r, fmt.Errorf("reading session %d: %w", sessionID, err)
	}
	if !wb.Valid {
		return r, fmt.Errorf("session %d belongs to no workbench", sessionID)
	}
	r.workbench = wb.Int64
	return r, nil
}

// reopenLocking and reopenLocked, when set (tests only), run just before the
// row's reopen lock is taken and once it is held (before the host is
// listed); beforeReopenLaunch runs after the host was listed with no live
// run, just before the launch.
var reopenLocking, reopenLocked, beforeReopenLaunch func(row int64)

// lockReopen takes the cross-process lock of row's reopen: a flock on
// <dbPath>.session-locks/<row>.lock, held from before the host is listed
// until the host holds the launch (reopen lets it go before the launch
// watch). It serialises the Go reopens — the daemon's wake, the hub's
// (phone's) open, `workbench session resume` — so the second lists the host
// after the first launched and answers its run without trying a launch.
// It does not cover the Desktop's own launches (a click, Restart) or a new
// session's first launch: those take no flock. The host covers every path:
// it refuses a second live run of a row (sessionhost.ErrorRowRunning), and
// reopen answers that refusal as running. It waits until ctx is done, or at
// most wait when wait > 0 (then ErrReopenBusy). A Deps with no DBPath (no file to lock beside)
// takes no lock. The lock files stay (one per reopened row, empty): removing
// one while another process waits on it would split the lock.
func lockReopen(ctx context.Context, dbPath string, row int64, wait time.Duration) (func(), error) {
	if dbPath == "" {
		return func() {}, nil
	}
	if reopenLocking != nil {
		reopenLocking(row)
	}
	dir := dbPath + ".session-locks"
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("opening session %d: %w", row, err)
	}
	lockCtx := ctx
	if wait > 0 {
		var cancel context.CancelFunc
		lockCtx, cancel = context.WithTimeout(ctx, wait)
		defer cancel()
	}
	unlock, err := fsutil.LockFile(lockCtx, dir+"/"+strconv.FormatInt(row, 10)+".lock")
	if err != nil && ctx.Err() == nil && errors.Is(lockCtx.Err(), context.DeadlineExceeded) {
		return nil, fmt.Errorf("opening session %d: %w", row, ErrReopenBusy)
	}
	if err != nil {
		return nil, fmt.Errorf("opening session %d: waiting for its other open: %w", row, err)
	}
	if reopenLocked != nil {
		reopenLocked(row)
	}
	return unlock, nil
}
