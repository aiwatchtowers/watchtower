package watchmanact

import (
	"context"
	"fmt"
	"log"
	"strconv"
	"strings"
	"time"

	"watchtower/internal/askanswer"
	"watchtower/internal/db"
	"watchtower/internal/sessionstate"
)

// A stalled agent is restarted once (spec 2026-12-01-watchman-autofinish
// §5): after StallMaxPings pings with no progress Watchman stops the
// session and starts a replacement through the capped start path; only a
// restart that cannot be made parks the stall for the owner.
const (
	// RestartLine is the last line of the replacement's brief.
	RestartLine = "The previous session stopped and did not continue after 3 pings; pick up from the branch's state."
	// restartFeedLines is how many lines of the stalled session's feed the
	// brief carries.
	restartFeedLines = 20
	// stallRestarting marks, in the stalled session's row (last_delivery),
	// that its stop was ordered and the replacement is owed: a daemon that
	// dies between the stop and the start finds it and starts the replacement.
	stallRestarting = "restarting"
)

// restartOrPark is the decision after StallMaxPings pings, in order: a
// session that is itself a restart, one with no target, or a twin without a
// stop or a placed start parks with StallReason; with background AI paused
// nothing happens (the decision comes again next tick); a start that is not
// allowed now parks with StallReason without stopping anything — except at
// the cap or with the retries spent, where the start path's own card stands
// for the stall and the row is only closed; then the stall is re-checked
// (armed, the same run, still stopped since the same stop), and only then is
// the session stopped and the replacement started, a failure of either
// parking at once so a stopped agent never goes without a card.
func (t *Twin) restartOrPark(ctx context.Context, s db.ArmedSession, st *db.WatchmanStallRow, live askanswer.LiveRun, now time.Time) {
	if t.d.StopSession == nil || t.d.StartSessionIn == nil || s.TargetID == 0 || s.Folder == "" || st.RestartedFrom != 0 {
		t.parkStall(s, st, StallReason, now)
		return
	}
	if byRestart, err := t.d.DB.WatchmanStartedByRestart(s.SessionID); err != nil {
		log.Printf("watchman stall: %v", err)
		return
	} else if byRestart {
		t.parkStall(s, st, StallReason, now)
		return
	}
	if !t.aiAllowed() {
		return
	}
	req := t.restartReq(s)
	ok, carded, err := t.canStartCarded(ctx, req)
	if err != nil {
		log.Printf("watchman stall: session %d: %v", s.SessionID, err)
		return
	}
	if !ok {
		if carded {
			t.closeStall(st, now)
		} else {
			t.parkStall(s, st, StallReason, now)
		}
		return
	}
	if !t.stillStalled(ctx, s, st, live) {
		return
	}
	// The owed restart is written before the stop, so a death after it finds it.
	owed := *st
	owed.LastDelivery = stallRestarting
	if err := t.d.DB.UpsertWatchmanStall(owed); err != nil {
		log.Printf("watchman stall: %v", err)
		return
	}
	*st = owed
	if err := t.d.StopSession(ctx, s.SessionID); err != nil {
		st.LastDelivery = ""
		t.parkStall(s, st, StallReason+" (stopping it failed: "+err.Error()+")", now)
		return
	}
	t.startReplacement(ctx, s, st, now)
}

func (t *Twin) aiAllowed() bool { return t.d.AIAllowed == nil || t.d.AIAllowed() }

// closeStall marks the stall's row parked with no item of its own: a card of
// the start path (cap, spent retries) already tells the owner.
func (t *Twin) closeStall(st *db.WatchmanStallRow, now time.Time) {
	next := *st
	next.ParkedAt, next.LastDelivery = &now, ""
	if err := t.d.DB.UpsertWatchmanStall(next); err != nil {
		log.Printf("watchman stall: %v", err)
		return
	}
	*st = next
}

// stillStalled re-reads, right before the stop, what the decision rested on:
// the session armed, its run the one observed and not exited, no new ask, no
// Watchman item pending, no sub-session live, and stopped since the same stop
// (not resumed and stopped again).
func (t *Twin) stillStalled(ctx context.Context, s db.ArmedSession, st *db.WatchmanStallRow, seen askanswer.LiveRun) bool {
	id := s.SessionID
	if armed, err := t.d.DB.WatchmanSessionArmed(id); err != nil || !armed {
		if err != nil {
			log.Printf("watchman stall: %v", err)
		}
		return false
	}
	now := t.d.Clock()
	run, ok, err := t.d.Live(ctx, id)
	if err != nil || !ok || run.Exited || run.Run != seen.Run {
		return false
	}
	if asks, err := t.d.DB.WatchmanSessionAskCount(id); err != nil || asks != st.AsksSeen {
		return false
	}
	if pending, err := t.d.DB.WatchmanSessionItemsPending(id); err != nil || pending {
		return false
	}
	_, row, fresh := askanswer.ReadState(ctx, t.d.DB, id, run, now)
	if !fresh {
		return false
	}
	if row.LiveChildren, err = t.liveChildren(ctx, id); err != nil || row.LiveChildren > 0 {
		return false
	}
	if sessionstate.Resolve(row, now) != sessionstate.StateStopped {
		return false
	}
	stop, ok := sessionstate.StoppedSince(row)
	return ok && !stop.After(st.StoppedAt)
}

// reconcileRestart finishes or settles a restart the daemon left half done,
// by the link the restart left rather than by the host: a row marked as
// owed. A restart claim since the stall's stop that recorded its session
// means the replacement was launched (live or already finished): it is
// linked and the old session ended, never started again. A claim with no
// session is settled by what is live on the target. With no claim and the
// old run gone, the replacement is started now (once background AI is
// allowed); with the run still live the normal decision comes again.
// True when it handled the session this tick.
func (t *Twin) reconcileRestart(ctx context.Context, s db.ArmedSession, live askanswer.LiveRun, hostOK bool, now time.Time) bool {
	if t.d.StartSessionIn == nil || s.TargetID == 0 {
		return false
	}
	st, err := t.d.DB.WatchmanStall(s.SessionID)
	if err != nil {
		log.Printf("watchman stall: %v", err)
		return false
	}
	if st == nil || st.LastDelivery != stallRestarting {
		return false
	}
	sid, found, err := t.d.DB.WatchmanRestartClaimSince(s.TargetID, st.StoppedAt)
	if err != nil {
		log.Printf("watchman stall: %v", err)
		return true
	}
	if found && sid != 0 {
		t.completeRestart(s, st, sid, now)
		return true
	}
	if hostOK && !live.Exited {
		return false
	}
	if found { // claimed, no session recorded: did it launch?
		if t.d.LiveForTarget != nil {
			other, ok, err := t.d.LiveForTarget(ctx, s.TargetID, s.SessionID)
			if err != nil {
				log.Printf("watchman stall: session %d: %v", s.SessionID, err)
				return true
			}
			if ok {
				t.completeRestart(s, st, other, now)
				return true
			}
		}
		st.LastDelivery = ""
		t.parkStall(s, st, "The agent stalled and the restart failed: "+unconfirmedStart, now)
		return true
	}
	if !t.aiAllowed() {
		return true
	}
	t.startReplacement(ctx, s, st, now)
	return true
}

// startReplacement starts the session replacing s (already stopped) and
// settles the restart; a start that did not happen parks s's stall at once,
// so the stopped agent has its card.
func (t *Twin) startReplacement(ctx context.Context, s db.ArmedSession, st *db.WatchmanStallRow, now time.Time) {
	req := t.restartReq(s)
	req.Brief = t.restartBrief(ctx, s)
	started, err := t.startForTarget(ctx, req)
	if !started {
		why := "it was not started"
		if err != nil {
			why = err.Error()
		}
		st.LastDelivery = ""
		t.parkStall(s, st, "The agent stalled and the restart failed: "+why, now)
		return
	}
	if err != nil { // started, only its record failed: the replacement runs
		log.Printf("watchman stall: session %d: %v", s.SessionID, err)
	}
	sid, err := t.d.DB.WatchmanLastRestartSession(s.TargetID)
	if err != nil || sid == 0 {
		log.Printf("watchman stall: session %d: the replacement is not linked yet (%v)", s.SessionID, err)
		return // the marker stays: the next tick reconciles by the claim
	}
	t.completeRestart(s, st, sid, now)
}

// completeRestart links the replacement newID to s, clears the owed marker
// and ends s (Take back + end: it leaves the armed list, its worktree kept).
func (t *Twin) completeRestart(s db.ArmedSession, st *db.WatchmanStallRow, newID int64, now time.Time) {
	next, err := t.d.DB.WatchmanStall(newID)
	if err != nil {
		log.Printf("watchman stall: %v", err)
		return
	}
	if next == nil {
		next = &db.WatchmanStallRow{SessionID: newID, StoppedAt: now}
	}
	next.RestartedFrom = s.SessionID
	if err := t.d.DB.UpsertWatchmanStall(*next); err != nil {
		log.Printf("watchman stall: %v", err)
		return
	}
	st.LastDelivery = ""
	if err := t.d.DB.UpsertWatchmanStall(*st); err != nil {
		log.Printf("watchman stall: %v", err)
		return
	}
	if err := t.d.DB.FinishTerminalSession(s.SessionID, "Watchman restarted this session after it stalled.", now); err != nil {
		log.Printf("watchman stall: session %d: ending it: %v", s.SessionID, err)
		return
	}
	log.Printf("watchman stall: session %d restarted as %d", s.SessionID, newID)
}

// restartReq is the start path's request for the session replacing s, in
// s's worktree and of its kind (no brief: see startReplacement).
func (t *Twin) restartReq(s db.ArmedSession) StartReq {
	return StartReq{WorkbenchID: s.WorkbenchID, TargetID: s.TargetID, Cause: db.WatchmanStartRestart,
		Replacing: s.SessionID, Dir: s.Folder, Agent: s.Kind,
		CapCause: "stalled session #" + strconv.FormatInt(s.SessionID, 10)}
}

// restartBrief tells the replacement where it stands: the target, the
// branch and worktree of the stalled session, the last lines of its feed
// (none when the feed cannot be read) and RestartLine.
func (t *Twin) restartBrief(ctx context.Context, s db.ArmedSession) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Target #%d.\n", s.TargetID)
	if out, err := t.d.Run(ctx, s.Folder, "git", "branch", "--show-current"); err == nil {
		if branch := strings.TrimSpace(string(out)); branch != "" {
			fmt.Fprintf(&b, "Branch: %s\n", branch)
		}
	}
	fmt.Fprintf(&b, "Worktree: %s\n", s.Folder)
	if t.d.Feed != nil {
		if lines, err := t.d.Feed(ctx, s.SessionID, restartFeedLines); err != nil {
			log.Printf("watchman stall: session %d: reading its feed: %v", s.SessionID, err)
		} else if len(lines) > 0 {
			b.WriteString("\nThe last lines of the previous session:\n")
			for _, l := range lines {
				b.WriteString(l + "\n")
			}
		}
	}
	b.WriteString("\n" + RestartLine)
	return b.String()
}
