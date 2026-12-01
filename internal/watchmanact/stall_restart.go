package watchmanact

import (
	"context"
	"errors"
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
	req := StartReq{WorkbenchID: s.WorkbenchID, TargetID: s.TargetID, Cause: db.WatchmanStartRestart, Replacing: s.SessionID,
		CapCause: "stalled session #" + strconv.FormatInt(s.SessionID, 10)}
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
	place := t.restartReq(ctx, s) // where it starts: resolved before the stop
	// The owed restart is written before the stop, so a death after it finds it.
	owed := *st
	owed.LastDelivery = stallRestarting
	if err := t.d.DB.UpsertWatchmanStall(owed); err != nil {
		log.Printf("watchman stall: %v", err)
		return
	}
	*st = owed
	if err := t.d.StopSession(ctx, s.SessionID, live.Run); err != nil {
		st.LastDelivery = ""
		if errors.Is(err, ErrRunChanged) { // relaunched since the decision: not ours to stop
			if uerr := t.d.DB.UpsertWatchmanStall(*st); uerr != nil {
				log.Printf("watchman stall: %v", uerr)
			}
			return
		}
		t.parkStall(s, st, StallReason+" (stopping it failed: "+err.Error()+")", now)
		return
	}
	t.startReplacement(ctx, s, st, now, place)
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
// by the claim made for this very session (never by time, never by what runs
// on the target — a session the owner started by hand is not adopted): a row
// marked as owed. A claim whose launched session exists settles it (live or
// already finished) unless that launch failed, which parks the stall with the
// failure; a claim with no session recorded is ambiguous and parks. With no
// claim and the old run gone, the replacement is started now (once background
// AI is allowed); with the run still live the normal decision comes again.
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
	claim, err := t.d.DB.WatchmanRestartClaimFor(s.SessionID)
	if err != nil {
		log.Printf("watchman stall: %v", err)
		return true
	}
	if claim != nil && claim.SessionID != 0 {
		exists, failed, err := t.d.DB.WatchmanReplacementState(claim.SessionID)
		if err != nil {
			log.Printf("watchman stall: %v", err)
			return true
		}
		if exists && failed && !claim.OK {
			st.LastDelivery = ""
			t.parkStall(s, st, "The agent stalled and the restart failed: the replacement did not launch", now)
			return true
		}
		t.completeRestart(s, claim.SessionID, now)
		return true
	}
	if hostOK && !live.Exited {
		return false
	}
	if claim != nil { // claimed, no session recorded: did it launch? not knowable
		st.LastDelivery = ""
		t.parkStall(s, st, "The agent stalled and the restart failed: "+unconfirmedStart, now)
		return true
	}
	if !t.aiAllowed() {
		return true
	}
	t.startReplacement(ctx, s, st, now, t.restartReq(ctx, s))
	return true
}

// startReplacement starts the session replacing s (already stopped) and
// settles the restart; a start that did not happen parks s's stall at once,
// so the stopped agent has its card.
func (t *Twin) startReplacement(ctx context.Context, s db.ArmedSession, st *db.WatchmanStallRow, now time.Time, req StartReq) {
	req.Brief = t.restartBrief(ctx, s, req.Dir)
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
	claim, err := t.d.DB.WatchmanRestartClaimFor(s.SessionID)
	if err != nil || claim == nil || claim.SessionID == 0 {
		log.Printf("watchman stall: session %d: the replacement is not linked yet (%v)", s.SessionID, err)
		return // the marker stays: the next tick reconciles by the claim
	}
	t.completeRestart(s, claim.SessionID, now)
}

// completeRestart settles the restart in one transaction (the marker stays
// when it fails, so the next tick retries): the replacement newID linked to
// s and given its worktree, s ended (Take back + end: it leaves the armed
// list, its worktree kept) and the owed marker cleared.
func (t *Twin) completeRestart(s db.ArmedSession, newID int64, now time.Time) {
	if err := t.d.DB.CompleteWatchmanRestart(s.SessionID, newID, "Watchman restarted this session after it stalled.", now); err != nil {
		log.Printf("watchman stall: %v", err)
		return
	}
	log.Printf("watchman stall: session %d restarted as %d", s.SessionID, newID)
}

// restartReq is the start path's request for the session replacing s: in
// the directory its agent works in (restartPlace), of its kind, for its
// workbench folder (no brief: see startReplacement).
func (t *Twin) restartReq(ctx context.Context, s db.ArmedSession) StartReq {
	dir, folderID := t.restartPlace(ctx, s)
	return StartReq{WorkbenchID: s.WorkbenchID, TargetID: s.TargetID, Cause: db.WatchmanStartRestart,
		Replacing: s.SessionID, Dir: dir, Agent: s.Kind, FolderID: folderID,
		CapCause: "stalled session #" + strconv.FormatInt(s.SessionID, 10)}
}

// restartPlace is where the replacement starts: the session's folder, or —
// when its agent moved into another linked worktree of the same repository
// (its recorded working directory) — that worktree; and the workbench folder
// the session was started for. Any read that fails keeps the session's
// folder.
func (t *Twin) restartPlace(ctx context.Context, s db.ArmedSession) (dir string, folderID int64) {
	dir = s.Folder
	if row, err := t.d.DB.GetTerminalSession(s.SessionID); err == nil && row.WorkbenchFolderID.Valid {
		folderID = row.WorkbenchFolderID.Int64
	}
	cwd, err := t.d.DB.TerminalAgentCwd(s.SessionID)
	if err != nil || cwd.Path == "" || cwd.Path == s.Folder {
		return dir, folderID
	}
	git := func(in string, args ...string) string {
		out, err := t.d.Run(ctx, in, "git", args...)
		if err != nil {
			return ""
		}
		return strings.TrimSpace(string(out))
	}
	top := git(cwd.Path, "rev-parse", "--show-toplevel")
	common := git(cwd.Path, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if top != "" && common != "" && common == git(s.Folder, "rev-parse", "--path-format=absolute", "--git-common-dir") {
		dir = top
	}
	return dir, folderID
}

// restartBrief tells the replacement where it stands: the target, the
// branch and worktree dir, the last lines of the stalled session's feed
// (none when the feed cannot be read) and RestartLine.
func (t *Twin) restartBrief(ctx context.Context, s db.ArmedSession, dir string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Target #%d.\n", s.TargetID)
	if out, err := t.d.Run(ctx, dir, "git", "branch", "--show-current"); err == nil {
		if branch := strings.TrimSpace(string(out)); branch != "" {
			fmt.Fprintf(&b, "Branch: %s\n", branch)
		}
	}
	fmt.Fprintf(&b, "Worktree: %s\n", dir)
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
