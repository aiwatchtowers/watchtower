package delivery

import (
	"context"
	"strings"
	"time"

	"watchtower/internal/agentbus"
	"watchtower/internal/db"
	"watchtower/internal/sessionmsg"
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

// ownerChat is a row the Watchman chat relay queued: it has no sender, and
// it never wakes a session (spec §4.4 "The owner chat path does not change").
func ownerChat(m db.SessionMessage) bool {
	return m.Kind == sessionmsg.KindMessage && !m.FromSessionID.Valid
}

// wakes is one tick's wake attempts: receiver → the Resume's error (nil:
// resumed). Several rows to one stopped receiver cause one wake.
type wakes map[int64]error

// noRun is a queued row's turn while its receiver has no live run. An owner
// chat row fails not_running as before; a message or a notice past
// QueuedLifetime fails expired; a notice waits without waking anyone (its
// stopped receiver reads it on its next run); a message or a finish line
// wakes its receiver when agentbus.Wakeable says so, else waits (a
// message's sender told why once). A receiver whose folder is gone fails the row.
func (d *Deliverer) noRun(ctx context.Context, m db.SessionMessage, workbench int64, runs map[int64]time.Time, tried wakes) {
	if ownerChat(m) {
		d.fail(ctx, m, sessionmsg.ReasonNotRunning, false)
		return
	}
	if !finishLine(m) && d.olderThan(m, QueuedLifetime) {
		d.fail(ctx, m, sessionmsg.ReasonExpired, false)
		return
	}
	if m.Kind == sessionmsg.KindFailure && m.Notice {
		return // a notice never wakes
	}
	to := m.ToSessionID.Int64
	if err, done := tried[to]; done {
		if err != nil {
			d.wakeFailed(ctx, m, err)
		}
		return
	}
	live := make(map[int64]bool, len(runs))
	for id := range runs {
		live[id] = true
	}
	dec, err := agentbus.Wakeable(ctx, d.DB, to, m.FromSessionID.Int64, live, d.now())
	if err != nil {
		d.logf("message %d: %v", m.ID, err)
		return
	}
	switch {
	case dec.FolderGone:
		d.failLine(ctx, m, sessionmsg.ReasonFolderGone, false, sessionmsg.FolderGoneLine(to, dec.Path))
	case !dec.OK:
		changed, err := d.DB.MarkSessionMessageWaiting(ctx, m.ID, dec.Reason)
		if err != nil {
			d.logf("%v", err)
			return
		}
		if changed && m.Kind == sessionmsg.KindMessage {
			// A finish line's sender is the finished child: no one to tell.
			d.tellSender(ctx, m, sessionmsg.WaitingLine(to, dec.Reason))
		}
	default:
		err := d.wakeSession(ctx, to, workbench)
		tried[to] = err
		if err != nil {
			d.wakeFailed(ctx, m, err)
		}
	}
}

// wakeSession opens a wake row, resumes session id through the port and
// settles the row resumed or failed. A crash between the open and the
// settle leaves the row waking; the next Start resolves it.
func (d *Deliverer) wakeSession(ctx context.Context, id, workbench int64) error {
	wake, err := agentbus.OpenWake(ctx, d.DB, id, workbench, d.now())
	if err != nil {
		return err //nolint:wrapcheck // OpenWake names the session
	}
	err = d.Port.Resume(ctx, id)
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

// wakeFailed keeps m queued and tells its sender the wake failed; the row is
// marked waiting, so the cooldown that follows sends it no second line.
func (d *Deliverer) wakeFailed(ctx context.Context, m db.SessionMessage, err error) {
	if _, merr := d.DB.MarkSessionMessageWaiting(ctx, m.ID, "wake failed"); merr != nil {
		d.logf("%v", merr)
	}
	d.tellSender(ctx, m, sessionmsg.WakeFailedLine(m.ToSessionID.Int64, err))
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
	at, ok, err := agentbus.WokeAt(ctx, d.DB, m.ToSessionID.Int64, queued, runStarted)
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
