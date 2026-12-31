package delivery

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"strings"
	"time"

	"watchtower/internal/agentbus"
	"watchtower/internal/db"
	"watchtower/internal/sessionmsg"
	"watchtower/internal/sessionstart"
)

// QueuedLifetime is how long a message or a notice waits for a receiver
// with no run before it fails expired (spec 2026-12-13 §4.4); a finish line
// never expires while its parent row exists.
const QueuedLifetime = 7 * 24 * time.Hour

// finishLine is a row a sub-session's end sends its parent: a finished
// line, or a start failure (a failure row that is no deliverer notice).
func finishLine(m db.SessionMessage) bool {
	return m.Kind == sessionmsg.KindFinished || (m.Kind == sessionmsg.KindFailure && !m.Notice)
}

// ownerChat is a row the Watchman chat relay queued: SendFromOwnerChat's
// starts with sessionmsg.OwnerChatHeader, a goal chat's SendOwnerLine has no
// sender and no peer header. It never wakes a session (spec §4.4 "The owner
// chat path does not change"). A peer's message whose sender row was deleted
// (from_session_id ON DELETE SET NULL) keeps its peer header and is no owner
// relay.
func ownerChat(m db.SessionMessage) bool {
	if m.Kind != sessionmsg.KindMessage {
		return false
	}
	return strings.HasPrefix(m.Text, sessionmsg.OwnerChatHeader+"\n") ||
		(!m.FromSessionID.Valid && !strings.HasPrefix(m.Text, sessionmsg.PeerHeaderPrefix))
}

// wakes is one tick's wake attempts: receiver → the Resume's error (nil:
// resumed; errWakeDeferred: no attempt this tick). Several rows to one
// stopped receiver cause one wake.
type wakes map[int64]error

// errWakeDeferred marks a receiver this tick did not try to wake: the
// workbench folders lock is held (a merge or a folder change runs), the rule
// changed under the lock, or a stale open wake was settled instead. Its
// rows wait for a later tick; no one is told.
var errWakeDeferred = errors.New("wake deferred")

// errWakeLive is a deferred wake whose session turned out to run (the host
// listed a live run under its reopen lock, or another launch won the row):
// liveSet counts it live for the rest of the tick, and its rows are
// delivered to that run on a later pass.
var errWakeLive = fmt.Errorf("%w: the session runs", errWakeDeferred)

// errWakeOldHost is a deferred wake whose session host lacks the row guard
// (sessionstart.ErrNoRowGuard): each message's sender is told once why it
// waits (ReasonOldHost), and the next ticks try again.
var errWakeOldHost = fmt.Errorf("%w: the session host is outdated", errWakeDeferred)

// ReasonOldHost is the waiting reason of a message whose wake the session
// host cannot take: an older host, alive across an update, that does not
// refuse a second run of a row.
const ReasonOldHost = "the session host is outdated; the session wakes after the app restarts its host"

// FolderLock takes the workbench folders lock without waiting (the one
// `workbench merge` and every folder change hold, workbenchfolders.LockPath):
// ok false when another process holds it.
type FolderLock func() (unlock func(), ok bool, err error)

// noRun is a queued row's turn while its receiver has no live run. An owner
// chat row fails not_running as before; a message or a notice past
// QueuedLifetime fails expired; a notice waits without waking anyone (its
// stopped receiver reads it on its next run); a message or a finish line
// wakes its receiver when agentbus.Wakeable says so, else waits (a
// message's sender told why once). A receiver whose folder is gone fails the row.
func (d *Deliverer) noRun(ctx context.Context, m db.SessionMessage, runs map[int64]time.Time, tried wakes) {
	if ownerChat(m) {
		d.fail(ctx, m, sessionmsg.ReasonNotRunning, false)
		return
	}
	if !finishLine(m) && d.olderThan(m, QueuedLifetime) {
		d.fail(ctx, m, sessionmsg.ReasonExpired, false)
		return
	}
	d.storeHold(ctx, m, "") // no run holds it: the row waits for the next one
	if m.Kind == sessionmsg.KindFailure && m.Notice {
		return // a notice never wakes
	}
	to := m.ToSessionID.Int64
	// One wake at a time across the tick's recipients: each reads the
	// sessions the ones before it woke.
	d.wakeMu.Lock()
	defer d.wakeMu.Unlock()
	d.mu.Lock()
	err, done := tried[to]
	live := liveSet(runs, tried)
	d.mu.Unlock()
	if done {
		d.afterWake(ctx, m, err)
		return
	}
	dec, err := agentbus.Wakeable(ctx, d.DB, to, m.FromSessionID.Int64, live, d.now())
	if err != nil {
		d.logf("message %d: %v", m.ID, err)
		return
	}
	// Background AI paused (BGAI-01) holds a wake the rule allows: no wake,
	// no wake row, nothing charged; the row waits and a later tick wakes
	// once it resumes.
	dec = agentbus.HeldByConsent(dec, d.consent())
	switch {
	case dec.FolderGone:
		d.failLine(ctx, m, sessionmsg.ReasonFolderGone, false, sessionmsg.FolderGoneLine(to, dec.Path))
	case !dec.OK:
		d.markWaiting(ctx, m, dec.Reason)
	case d.stoppedRecently(to):
		// Stopped moments ago (a Desktop delete's Undo window may be open,
		// PROJ-17): a later tick decides; nothing is written or charged.
	default:
		err := d.wakeSession(ctx, to, m.ID, m.FromSessionID.Int64, live)
		d.mu.Lock()
		tried[to] = err
		d.mu.Unlock()
		d.afterWake(ctx, m, err)
	}
}

// afterWake is row m's answer to its receiver's wake this tick: a failed
// wake tells the sender (wakeFailed); a host without the row guard marks
// the row waiting (its sender told once); any other deferral waits silently.
func (d *Deliverer) afterWake(ctx context.Context, m db.SessionMessage, err error) {
	switch {
	case errors.Is(err, errWakeOldHost):
		d.markWaiting(ctx, m, ReasonOldHost)
	case err != nil && !errors.Is(err, errWakeDeferred):
		d.wakeFailed(ctx, m, err)
	}
}

// markWaiting stores on row m why its receiver is not woken; the first
// time, a message's sender gets the line (MarkSessionMessageWaiting's
// once-only notice).
func (d *Deliverer) markWaiting(ctx context.Context, m db.SessionMessage, reason string) {
	var notice *db.SessionMessage
	if m.Kind == sessionmsg.KindMessage {
		// A finish line's sender is the finished child: no one to tell.
		notice = senderNotice(m, sessionmsg.WaitingLine(m.ToSessionID.Int64, reason))
	}
	if _, err := d.DB.MarkSessionMessageWaiting(ctx, m.ID, reason, notice); err != nil {
		d.logf("%v", err)
	}
}

// WakeStopGrace is how long after a session stopped running no wake is
// started for it. It only saves a needless launch; it guarantees nothing.
// The Desktop's delete stops the run at once but marks the row deleting
// (delete_requested_at) only when its Undo window (PendingSessionDeletes
// .window, 5 s) ends; Undo writes nothing. The guarantee is the Desktop's
// commit: it writes the mark, then stops every host run of the row (a
// wake that landed in the window included), then queues the cleanup; once
// marked, the wake rule and the touch (NotDeletingSQL) refuse any new wake.
// The grace keeps the common case — a wake right after the delete — from
// launching an agent the commit then kills; the window can run longer (a
// later delete restarts it, a slow close delays the commit), and a wake
// that lands then is stopped by the commit, or, undone, leaves the session
// back in its list, running.
const WakeStopGrace = 30 * time.Second

// noteStops records, from the host's list this tick, which sessions
// stopped since the last list (the first tick that found each gone: no
// earlier than the stop itself) and forgets the ones running again or
// stopped longer than WakeStopGrace ago. A host that does not answer lists
// nothing, so every session it ran counts as stopped now.
func (d *Deliverer) noteStops(runs map[int64]time.Time) {
	now := d.now()
	d.mu.Lock()
	defer d.mu.Unlock()
	for id := range d.prevLive {
		if _, running := runs[id]; !running {
			d.stoppedAt[id] = now
		}
	}
	for id, at := range d.stoppedAt {
		if _, running := runs[id]; running || now.Sub(at) >= WakeStopGrace {
			delete(d.stoppedAt, id)
		}
	}
	clear(d.prevLive)
	for id := range runs {
		d.prevLive[id] = true
	}
}

// stoppedRecently says session id stopped less than WakeStopGrace ago, as
// far as this deliverer knows: a stop it saw, or any session during the
// first WakeStopGrace after it started (a stop before a daemon restart is
// not seen).
func (d *Deliverer) stoppedRecently(id int64) bool {
	now := d.now()
	if now.Sub(d.started) < WakeStopGrace {
		return true
	}
	d.mu.Lock()
	at, ok := d.stoppedAt[id]
	d.mu.Unlock()
	return ok && now.Sub(at) < WakeStopGrace
}

// liveSet is the sessions with a run: the host's list, plus every session
// this tick woke or found running (errWakeLive; the list was read before
// the wake), so each takes one of its armed Watchman subtree's
// parallel_sessions places within the same tick too.
func liveSet(runs map[int64]time.Time, tried wakes) map[int64]bool {
	live := make(map[int64]bool, len(runs)+len(tried))
	for id := range runs {
		live[id] = true
	}
	for id, err := range tried {
		if err == nil || errors.Is(err, errWakeLive) {
			live[id] = true
		}
	}
	return live
}

// DefaultSessionLockWait is how long a wake waits for the session's reopen
// lock (another open of it runs) while it holds the workbench folders lock.
const DefaultSessionLockWait = 2 * time.Second

// wakeSession wakes session id for queued row cause (stored on the wake).
// It runs under the workbench folders lock: a merge (or any folder change)
// that holds it defers the wake to a later tick, and the rule is read again
// under the lock — a merge that landed since the first read may have moved
// the session or flipped the switch. The port's
// Wake then takes the session's reopen lock, waiting at most
// SessionLockWait (busy: deferred, the folders lock let go); under it, with
// no live run listed, admit reads the rule a third time (a switch turned off
// or a session deleted while the wake waited) and opens the wake row. A
// wake that no longer holds is skipped: no row, no launch, no line. A wake
// row found already open (its settle was never written) is settled stale
// and nothing launches. A session found running (a live run listed, or a
// launch that lost the row to another launcher: the reservation dropped,
// no charge, no woke line) is errWakeLive. A host without the row guard
// defers the wake before anything is read (errWakeOldHost: each row's
// sender told once, one log line per session per host process). A failure
// before the row was opened gets a failed row of its own, so the limits
// count it; if a wake row is found already open there, it is settled stale
// instead and the wake deferred (the cool-down holds, no one is told each
// tick). A crash between the open and the settle leaves the row waking; the
// next Start resolves it.
func (d *Deliverer) wakeSession(ctx context.Context, id, cause, sender int64, live map[int64]bool) error {
	if d.FolderLock != nil {
		unlock, ok, err := d.FolderLock()
		if err != nil {
			d.logf("waking session %d: taking the workbench folders lock: %v", id, err)
			return errWakeDeferred
		}
		if !ok {
			return errWakeDeferred // a merge or a folder change runs: a later tick
		}
		defer unlock()
	}
	dec, err := agentbus.Wakeable(ctx, d.DB, id, sender, live, d.now())
	if err != nil {
		d.logf("waking session %d: %v", id, err)
		return errWakeDeferred
	}
	if !dec.OK {
		return errWakeDeferred // the next tick reads the new rule and tells the sender
	}
	var wake int64
	admitted := false
	admit := func(ctx context.Context, running map[int64]bool) (bool, error) {
		if !d.consent().Allowed() {
			return false, nil // paused since the first read: the next tick tells the sender
		}
		// The host's list read under the reopen lock joins the tick's: a
		// session of the same armed subtree launched since (Watchman's
		// start, a Desktop click) takes one of its places.
		all := maps.Clone(live)
		for row := range running {
			all[row] = true
		}
		dec, err := agentbus.Wakeable(ctx, d.DB, id, sender, all, d.now())
		if err != nil {
			d.logf("waking session %d: %v", id, err)
			return false, nil
		}
		if !dec.OK {
			return false, nil
		}
		var opened bool
		if wake, opened, err = agentbus.OpenWake(ctx, d.DB, id, dec.Workbench, cause, d.now()); err != nil {
			d.logf("%v", err)
			return false, nil
		}
		if !opened {
			d.logf("waking session %d: wake %d was left open; settled, not relaunched", id, wake)
			if ferr := agentbus.FinishWake(ctx, d.DB, wake, agentbus.WakeFailed, agentbus.ReasonStaleOpenWake, d.now()); ferr != nil {
				d.logf("%v", ferr)
			}
			return false, nil
		}
		admitted = true
		return true, nil
	}
	// The woken agent runs as background work admitted under its wake
	// (BGAI-01); a wake started while allowed may finish if consent is
	// paused meanwhile (D12).
	unit := func() string { return fmt.Sprintf("wake:%d", wake) }
	// The switch is read once more right before the launch: turned off
	// while the agent's install ran, nothing launches (ErrWakeOff).
	stillOn := func(ctx context.Context) (bool, error) {
		on, err := agentbus.WakesOn(ctx, d.DB, dec.Workbench)
		if err != nil {
			d.logf("waking session %d: reading the wake switch: %v", id, err)
		}
		return on, err
	}
	err = d.Port.Wake(ctx, id, sessionstart.WakeGuard{LockWait: d.sessionLockWait(), Admit: admit, Unit: unit, StillOn: stillOn})
	if !admitted {
		switch {
		case errors.Is(err, sessionstart.ErrWakeLive):
			return errWakeLive
		case errors.Is(err, sessionstart.ErrNoRowGuard):
			d.oldHost(id, err)
			return errWakeOldHost
		case err == nil || errors.Is(err, sessionstart.ErrReopenBusy) || errors.Is(err, sessionstart.ErrWakeSkipped),
			errors.Is(err, sessionstart.ErrWakeReplaced): // a row marked deleting or gone since: no wake row, no charge
			return errWakeDeferred // a later tick reads the rule again
		}
		// Failed before the row was opened (the host, the agent's policy):
		// a failed row of its own, so the limits and the cool-down hold.
		var opened bool
		var oerr error
		wctx := context.WithoutCancel(ctx)
		if wake, opened, oerr = agentbus.OpenWake(wctx, d.DB, id, dec.Workbench, cause, d.now()); oerr != nil {
			d.logf("%v", oerr)
			d.logf("waking session %d: %v", id, err)
			return err
		}
		if !opened {
			// A wake row left open (its settle was never written) holds the
			// session's slot: settle it stale (a failed row, so the
			// cool-down holds) and defer — no failure line each tick.
			d.logf("waking session %d: %v; wake %d was left open, settled", id, err, wake)
			if ferr := agentbus.FinishWake(wctx, d.DB, wake, agentbus.WakeFailed, agentbus.ReasonStaleOpenWake, d.now()); ferr != nil {
				d.logf("%v", ferr)
			}
			return errWakeDeferred
		}
	}
	if errors.Is(err, sessionstart.ErrWakeOff) {
		// The switch went off after the admission, or could not be read
		// (fail closed; stillOn logged the error): no launch, no charge; the
		// message stays queued and the next tick marks it waiting.
		if derr := agentbus.DropWake(context.WithoutCancel(ctx), d.DB, wake); derr != nil {
			d.logf("%v", derr)
		}
		return errWakeDeferred
	}
	if errors.Is(err, sessionstart.ErrWakeReplaced) {
		// Start fresh replaced the conversation the admission judged, or the
		// row was marked deleting or deleted since: no launch, no charge;
		// the message stays queued and a later tick reads the rule again.
		if derr := agentbus.DropWake(context.WithoutCancel(ctx), d.DB, wake); derr != nil {
			d.logf("%v", derr)
		}
		return errWakeDeferred
	}
	if errors.Is(err, sessionstart.ErrWakeRaced) {
		// Another launch won the row: no wake, no charge, no woke line.
		if derr := agentbus.DropWake(context.WithoutCancel(ctx), d.DB, wake); derr != nil {
			d.logf("%v", derr)
		}
		return errWakeLive
	}
	state, reason := agentbus.WakeResumed, ""
	if err != nil {
		state, reason = agentbus.WakeFailed, err.Error()
		d.logf("waking session %d: %v", id, err)
	}
	if ferr := agentbus.FinishWake(context.WithoutCancel(ctx), d.DB, wake, state, reason, d.now()); ferr != nil {
		d.logf("%v", ferr)
	}
	return err
}

// oldHost logs that session id's wake waits for a host with the row
// guard: once per session per host process (NoRowGuardError's pid; 0 when
// the error names none), not once per tick.
func (d *Deliverer) oldHost(id int64, err error) {
	pid := 0
	var e *sessionstart.NoRowGuardError
	if errors.As(err, &e) {
		pid = e.HostPid
	}
	d.mu.Lock()
	logged, seen := d.oldHostLogged[id]
	d.oldHostLogged[id] = pid
	d.mu.Unlock()
	if !seen || logged != pid {
		d.logf("waking session %d: %v; it waits for a newer host", id, err)
	}
}

func (d *Deliverer) sessionLockWait() time.Duration {
	if d.SessionLockWait > 0 {
		return d.SessionLockWait
	}
	return DefaultSessionLockWait
}

// wakeFailed keeps m queued and tells its sender the wake failed, in one
// transaction with marking the row waiting.
func (d *Deliverer) wakeFailed(ctx context.Context, m db.SessionMessage, err error) {
	line := sessionmsg.WakeFailedLine(m.ToSessionID.Int64, err)
	changed, merr := d.DB.MarkSessionMessageWaiting(ctx, m.ID, "wake failed", senderNotice(m, line))
	if merr != nil {
		d.logf("%v", merr)
		return
	}
	if !changed {
		// Already marked (the waiting line went earlier): this failure is
		// news, so it goes on its own.
		d.tellSender(ctx, m, line)
	}
}

// olderThan: m was queued more than age ago by the deliverer's clock. A
// created_at that does not parse never expires.
func (d *Deliverer) olderThan(m db.SessionMessage, age time.Duration) bool {
	at, err := time.Parse(time.RFC3339, m.CreatedAt)
	return err == nil && d.now().Sub(at) > age
}

// wokeText is m's text with the line that says a wake brought this run up
// for it (sessionmsg.WokeLine): after a message's header line, so the peer
// header stays the text's first token, or as the last line of any other
// row. A row no wake brought a run up for is unchanged.
func (d *Deliverer) wokeText(ctx context.Context, m db.SessionMessage, runStarted time.Time) string {
	queued, err := time.Parse(time.RFC3339, m.CreatedAt)
	if err != nil {
		return m.Text
	}
	at, ok, err := agentbus.WokeAt(ctx, d.DB, m.ToSessionID.Int64, m.ID, queued, runStarted)
	if err != nil {
		d.logf("message %d: %v", m.ID, err)
	}
	if !ok {
		return m.Text
	}
	line := sessionmsg.WokeLine(at)
	if m.Kind != sessionmsg.KindMessage {
		return m.Text + "\n" + line
	}
	head, rest, found := strings.Cut(m.Text, "\n")
	if !found {
		return head + "\n" + line
	}
	return head + "\n" + line + "\n" + rest
}
