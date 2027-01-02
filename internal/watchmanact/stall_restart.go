package watchmanact

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"watchtower/internal/askanswer"
	"watchtower/internal/db"
	"watchtower/internal/logredact"
	"watchtower/internal/sessionfeed"
	"watchtower/internal/sessionmsg"
	"watchtower/internal/sessionstate"
	"watchtower/internal/watchman"
	"watchtower/internal/workbenchgit"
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
	stallRestarting = db.WatchmanStallRestarting
)

// restartOrPark is the decision after StallMaxPings pings, in order: a
// session covered through its parent alone (a restart is a start, spec 4.3a),
// one that is itself a restart, one with no target, or a twin without a
// stop or a placed start parks with StallReason; with background AI paused
// nothing happens (the decision comes again next tick); so it is while
// another session of its chain of restarts is being started, and one that runs
// parks with StallReason (chainRestartBusy); a start that is not
// allowed now parks with StallReason without stopping anything — except at
// the cap, with the retries spent or for an agent Watchman may not start,
// where the start path's own open card stands for the stall and the row is
// only closed; then the stall is re-checked (armed, the same run, still
// stopped since the same stop), and only then is
// the session stopped and the replacement started, a failure of either
// parking at once so a stopped agent never goes without a card.
func (t *Twin) restartOrPark(ctx context.Context, s db.ArmedSession, st *db.WatchmanStallRow, live askanswer.LiveRun, now time.Time) {
	if t.d.StopSession == nil || t.d.StartSessionIn == nil || s.TargetID == 0 || s.Folder == "" || st.RestartedFrom != 0 {
		t.parkStall(s, st, StallReason, now)
		return
	}
	if own, err := t.d.DB.WatchmanSessionOwnArmed(ctx, s.SessionID); err != nil {
		log.Printf("watchman stall: %v", err)
		return
	} else if !own {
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
	// Before the start path, whose retry rule would park on such a claim.
	if busy, err := t.chainRestartBusy(ctx, s.SessionID, 0); err != nil {
		log.Printf("watchman stall: session %d: restart deferred: %v", s.SessionID, err)
		return
	} else if busy {
		t.parkStall(s, st, StallReason, now)
		return
	}
	req := StartReq{WorkbenchID: s.WorkbenchID, TargetID: s.TargetID, Cause: db.WatchmanStartRestart, Replacing: s.SessionID, Agent: s.Kind,
		CapCause: "stalled session #" + strconv.FormatInt(s.SessionID, 10)}
	ok, carded, err := t.canStartCarded(ctx, req)
	if errors.Is(err, errStartStale) { // nothing settled: the next tick decides again
		log.Printf("watchman stall: session %d: restart deferred: %v", s.SessionID, err)
		return
	}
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
	// Where the replacement starts is resolved first (DB reads, git), then the
	// stall is re-checked right before anything is written or stopped.
	place, err := t.restartReq(ctx, s, RestartPlace) // the live run holds both places
	if err != nil {
		log.Printf("watchman stall: session %d: %v", s.SessionID, err)
		return
	}
	afterRestartPlace()
	if !t.stillStalled(ctx, s, st, live) {
		return
	}
	// The owed restart is written before the stop, so a death after it finds
	// it, and so the session's place of parallel_sessions stays the
	// replacement's while the old run is gone and the new one not there: the
	// claim of any other Watchman start counts it (db.watchmanStartRoom).
	owed := *st
	owed.LastDelivery = stallRestarting
	if err := t.d.DB.UpsertWatchmanStall(owed); err != nil {
		log.Printf("watchman stall: %v", err)
		return
	}
	*st = owed
	t.memo(s.SessionID).restartUnclaimed = true
	if err := t.d.StopSession(ctx, s.SessionID, live.Run); err != nil {
		st.LastDelivery = ""
		if errors.Is(err, ErrRunChanged) { // relaunched since the decision: not ours to stop
			if uerr := t.d.DB.ClearWatchmanStallRestarting(*st); uerr != nil {
				log.Printf("watchman stall: %v", uerr)
			}
			return
		}
		t.parkStall(s, st, StallReason+" (stopping it failed: "+err.Error()+")", now)
		return
	}
	t.startReplacement(ctx, s, st, now, place)
}

// afterRestartPlace runs between the placement's resolution and the re-check
// before the stop; tests use it to change the world there.
var afterRestartPlace = func() {}

func (t *Twin) aiAllowed() bool { return t.d.AIAllowed == nil || t.d.AIAllowed() }

// closeStall marks the stall's row parked with no item of its own: a card of
// the start path (cap, spent retries, refused agent) already tells the owner.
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
// the session armed in its own right, its run the one observed and not exited, no new ask, no
// Watchman item pending, no sub-session live, and stopped since the same stop
// (not resumed and stopped again).
func (t *Twin) stillStalled(ctx context.Context, s db.ArmedSession, st *db.WatchmanStallRow, seen askanswer.LiveRun) bool {
	id := s.SessionID
	if armed, err := t.d.DB.WatchmanSessionOwnArmed(ctx, id); err != nil || !armed {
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
	if pending, err := t.d.DB.WatchmanSessionItemsPending(id, now); err != nil || pending {
		return false
	}
	_, row, fresh := askanswer.ReadState(ctx, t.d.DB, id, run, now)
	if !fresh {
		return false
	}
	// As the tick read it: a held handover's open ask is not the owner's wait
	// (spec 2026-12-08-watchman-held-handover §1); a failed read stops.
	if err := t.heldAsksOut(ctx, id, &row); err != nil {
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

// errTargetRemoved is why an owed restart parks once its target is gone.
var errTargetRemoved = errors.New("its target was removed")

// errThroughParent is why an owed restart parks once the session is covered
// through its parent alone.
var errThroughParent = errors.New("Watchman has it through its parent session only") //nolint:staticcheck // the owner reads it: Watchman is a name

// reconcileRestart finishes or settles a restart the daemon left half done,
// by the claim made for this very session (never by time, never by what runs
// on the target — a session the owner started by hand is not adopted): a row
// marked as owed. A claim recorded as failed parks the stall with the
// failure; one recorded as made settles it by its session (live or already
// finished); a claim with no outcome recorded is ambiguous and parks, even
// with a live run (it may be the owner's relaunch) — but one this process knows
// is not its own (a check-in's restart of s) is waited for while it is younger
// than db.WatchmanStartInFlight. With no claim and the old
// run gone, the replacement is started now (once background AI is allowed);
// with the run still live the normal decision comes again. A session whose
// target was removed meanwhile (target_id goes NULL, its claims go with the
// target) gets no replacement, so nothing is owed: the stall parks, or, with
// the run still live, only the marker goes.
// True when it handled the session this tick.
func (t *Twin) reconcileRestart(ctx context.Context, s db.ArmedSession, live askanswer.LiveRun, hostOK bool, now time.Time) bool {
	if t.d.StartSessionIn == nil {
		return false
	}
	st, err := t.d.DB.WatchmanStall(s.SessionID)
	if err != nil {
		log.Printf("watchman stall: %v", err)
		return false
	}
	if st == nil || st.LastDelivery != stallRestarting {
		memo := t.memo(s.SessionID)
		memo.restartFailing, memo.restartUnclaimed = time.Time{}, false
		return false
	}
	claim, err := t.d.DB.WatchmanRestartClaimFor(s.SessionID, st.StoppedAt)
	if err != nil {
		log.Printf("watchman stall: %v", err)
		return true
	}
	switch {
	case claim == nil:
		t.memo(s.SessionID).restartUnclaimed = true
	case claim.Failed: // whether or not its launch left a session row
		st.LastDelivery = ""
		t.parkStall(s, st, "The agent stalled and the restart failed: the replacement did not launch", now)
		return true
	case claim.OK && claim.SessionID != 0:
		t.completeRestart(s, claim.SessionID, now)
		return true
	default: // claimed, no outcome recorded: did it launch? not knowable —
		// parked whatever runs now (a live run may be one the owner relaunched)
		if t.memo(s.SessionID).restartUnclaimed && claim.InFlight(now) { // another writer's: its start may be under way
			return true
		}
		st.LastDelivery = ""
		t.parkStall(s, st, "The agent stalled and the restart failed: "+unconfirmedStart, now)
		return true
	}
	// A session left to its parent's cover meanwhile gets no replacement
	// either: a restart is a start (spec 4.3a).
	own, err := t.d.DB.WatchmanSessionOwnArmed(ctx, s.SessionID)
	if err != nil {
		log.Printf("watchman stall: %v", err)
		return true
	}
	if hostOK && !live.Exited { // no claim: the stop may not have happened
		t.memo(s.SessionID).restartFailing = time.Time{}
		if s.TargetID == 0 || !own {
			if err := t.d.DB.ClearWatchmanStallRestarting(*st); err != nil { // tried again next tick
				log.Printf("watchman stall: %v", err)
				return true
			}
		}
		return false
	}
	if s.TargetID == 0 {
		t.parkRestart(s, st, errTargetRemoved, now)
		return true
	}
	if !own {
		t.parkRestart(s, st, errThroughParent, now)
		return true
	}
	if !t.aiAllowed() { // nothing is tried, so nothing fails (off since checkStall looked, too)
		t.memo(s.SessionID).restartFailing = time.Time{}
		return true
	}
	// The old run is gone, so its own folder may be a fix's by now: only a
	// known place will do.
	place, err := t.restartReq(ctx, s, knownRestartPlace)
	if err != nil {
		t.deferReplacement(s, st, err, now)
		return true
	}
	t.startReplacement(ctx, s, st, now, place)
	return true
}

// startReplacement starts the session replacing s (already stopped) and
// settles the restart; a start that did not happen parks s's stall at once,
// so the stopped agent has its card. Two failures defer without parking,
// the restart marker kept for reconcileRestart's next tick: a failed read
// before the start (of the chain, of the carried asks; only for a time:
// deferReplacement) and errStartStale (another start under way, a target
// moved meanwhile, stillOwed's refusal at the last look).
func (t *Twin) startReplacement(ctx context.Context, s db.ArmedSession, st *db.WatchmanStallRow, now time.Time, req StartReq) {
	busy, err := t.chainRestartBusy(ctx, s.SessionID, 0)
	switch {
	case errors.Is(err, errStartStale): // it ends in db.WatchmanStartInFlight at most
		log.Printf("watchman stall: session %d: replacement deferred: %v", s.SessionID, err)
		return
	case err != nil:
		t.deferReplacement(s, st, err, now)
		return
	case busy:
		t.parkRestart(s, st, errChainRuns, now)
		return
	}
	brief, err := t.restartBrief(ctx, s, req.Dir)
	if err != nil {
		t.deferReplacement(s, st, err, now)
		return
	}
	t.memo(s.SessionID).restartFailing = time.Time{}
	req.Brief = brief
	req.BeforeLaunch = func(ctx context.Context, newID int64) error { return t.stillOwed(ctx, s.SessionID, newID) }
	started, sid, err := t.startForTarget(ctx, req)
	if errors.Is(err, errStartStale) { // the marker stays: reconcileRestart starts it next tick
		log.Printf("watchman stall: session %d: replacement deferred: %v", s.SessionID, err)
		return
	}
	t.memo(s.SessionID).restartUnclaimed = false // a claim from here on may be this start's
	if !started {
		t.parkRestart(s, st, err, now)
		return
	}
	if err != nil { // started, only its record failed: the replacement runs
		log.Printf("watchman stall: session %d: %v", s.SessionID, err)
	}
	if sid == 0 { // the marker stays: the next tick settles by the claim
		log.Printf("watchman stall: session %d: the replacement's session is not known", s.SessionID)
		return
	}
	t.completeRestart(s, sid, now)
}

// errChainRuns is why an owed restart parks while another session of the
// stopped one's chain of restarts runs.
var errChainRuns = errors.New("another session of its chain of restarts runs")

// chainRestartBusy tells what keeps the stall watch from putting a session in
// id's place: another session of id's chain of Watchman's restarts runs, by the
// session host (busy), or a start of the chain may still get its agent
// (errStartStale: it settles, or counts for db.WatchmanStartInFlight at most).
// starting is the session about to replace id (0 = none yet), left out with its
// claim. The claims are read before the host, so a start that ends in between
// is seen as a run.
//
// The other writers of those claims are a check-in's restart and the owner's
// yes. This side looks at claims and runs only, so an owed restart waits for no
// other owed one; a check-in also gives way to an owed restart of the chain
// (orchestrator.chainBusy); the yes waits for a pending claim too
// (db.ClaimWatchmanOwnerRestart), but not for an owed restart: it wins over that.
func (t *Twin) chainRestartBusy(ctx context.Context, id, starting int64) (busy bool, err error) {
	_, pending, err := db.WatchmanChainStartingIn(ctx, t.d.DB, id, starting, t.d.Clock())
	if err != nil {
		return false, err //nolint:wrapcheck // names the session
	}
	if pending {
		return false, fmt.Errorf("%w: another start of its chain of restarts is under way", errStartStale)
	}
	chain, err := db.WatchmanRestartChainIn(ctx, t.d.DB, id)
	if err != nil {
		return false, err //nolint:wrapcheck // names the session
	}
	for _, o := range chain {
		if o == starting {
			continue
		}
		if run, ok, err := t.d.Live(ctx, o); err != nil {
			return false, fmt.Errorf("whether session %d of its chain of restarts runs: %w", o, err)
		} else if ok && !run.Exited {
			return true, nil
		}
	}
	return false, nil
}

// stillOwed is the last look before the agent of newID, which replaces the
// stopped id: id does not run again, nothing of its chain runs or starts, and
// id's restart is still owed: Watchman has id by itself (a Take back since the
// claim wins) and no other restart was handed its work. That is read last, for
// the session host is slow to answer. What comes between that read and the
// launch does not stop the agent: completeRestart ends id all the same, and the
// new session is Watchman's only while its own target or parent is, which every
// decision of his reads anew. Every refusal, a failed read too, is
// errStartStale: the claim and newID go, the marker stays, and the next tick
// decides what became of the restart.
func (t *Twin) stillOwed(ctx context.Context, id, newID int64) error {
	if run, ok, err := t.d.Live(ctx, id); err != nil {
		return fmt.Errorf("%w: whether session %d runs: %w", errStartStale, id, err)
	} else if ok && !run.Exited {
		return fmt.Errorf("%w: session %d runs again", errStartStale, id)
	}
	busy, err := t.chainRestartBusy(ctx, id, newID)
	switch {
	case errors.Is(err, errStartStale):
		return err
	case err != nil:
		return fmt.Errorf("%w: %w", errStartStale, err)
	case busy:
		return fmt.Errorf("%w: %w", errStartStale, errChainRuns)
	}
	owed, err := t.d.DB.WatchmanRestartOwed(ctx, id)
	if err != nil {
		return fmt.Errorf("%w: %w", errStartStale, err)
	}
	if !owed {
		return fmt.Errorf("%w: the restart of session %d is not owed any more", errStartStale, id)
	}
	return nil
}

// deferReplacement keeps the owed restart of the stopped s for the next tick:
// its replacement could not be prepared (err). The marker holds the session's
// place and its checkout, so this does not go on for ever: once every tick of
// db.WatchmanStartInFlight failed so, the stall parks with the reason. Ticks
// that tried nothing are no failures: background AI off starts the time anew,
// an unreadable session host stops it (checkStall). It is kept in memory; a
// daemon restart counts it anew.
func (t *Twin) deferReplacement(s db.ArmedSession, st *db.WatchmanStallRow, err error, now time.Time) {
	memo := t.memo(s.SessionID)
	if memo.restartFailing.IsZero() {
		memo.restartFailing = now
	}
	if now.Sub(memo.restartFailing) >= db.WatchmanStartInFlight {
		t.parkRestart(s, st, err, now)
		return
	}
	log.Printf("watchman stall: session %d: replacement deferred: %v", s.SessionID, err)
}

// parkRestart parks the stall of the stopped s: its replacement did not
// start, for err (nil: the start path refused it). The card keeps the error
// whole; the log line its Error() form, which fingerprints git's words
// (FILES-01).
func (t *Twin) parkRestart(s db.ArmedSession, st *db.WatchmanStallRow, err error, now time.Time) {
	why, logged := "it was not started", "it was not started"
	if err != nil {
		why, logged = logredact.Full(err), err.Error()
	}
	st.LastDelivery = ""
	const failed = "The agent stalled and the restart failed: "
	t.parkStallLogged(s, st, watchman.Clip(failed+why, errorTextLimit), failed+logged, now)
}

// completeRestart settles the restart in one transaction (the marker stays
// when it fails, so the next tick retries): the restart claim marked made by
// newID, the replacement linked to s and given its worktree, s ended (Take
// back + end: it leaves the armed list, its worktree kept) and the owed
// marker cleared.
func (t *Twin) completeRestart(s db.ArmedSession, newID int64, now time.Time) {
	if err := t.d.DB.CompleteWatchmanRestart(s.SessionID, newID, "Watchman restarted this session after it stalled.", now); err != nil {
		log.Printf("watchman stall: %v", err)
		return
	}
	log.Printf("watchman stall: session %d restarted as %d", s.SessionID, newID)
}

// restartReq is the start path's request for the session replacing s: in
// the directory its agent works in (place: RestartPlace or
// knownRestartPlace), of its kind, for its workbench folder and under its
// parent session (no brief: see startReplacement). An error means the place
// could not be read, or the parent is being removed and would refuse the
// start: nothing is stopped then, and the next tick asks again.
func (t *Twin) restartReq(ctx context.Context, s db.ArmedSession,
	place func(context.Context, *db.DB, db.ArmedSession) (string, int64, error),
) (StartReq, error) {
	dir, folderID, err := place(ctx, t.d.DB, s)
	if err != nil {
		return StartReq{}, err
	}
	row, err := t.d.DB.GetTerminalSession(s.SessionID)
	if err != nil {
		return StartReq{}, fmt.Errorf("reading the session's parent: %w", err)
	}
	parent := row.ParentSessionID.Int64 // 0 = none
	if parent != 0 {
		if _, ok, err := sessionmsg.LoadSession(ctx, t.d.DB, parent); err != nil {
			return StartReq{}, err //nolint:wrapcheck // LoadSession names the session
		} else if !ok {
			return StartReq{}, fmt.Errorf("its parent session #%d is being removed", parent)
		}
	}
	inherited, err := db.SessionTargetInherited(ctx, t.d.DB, s.SessionID)
	if err != nil {
		return StartReq{}, err //nolint:wrapcheck // SessionTargetInherited names the session
	}
	return StartReq{WorkbenchID: s.WorkbenchID, TargetID: s.TargetID, Cause: db.WatchmanStartRestart,
		Replacing: s.SessionID, Dir: dir, Agent: s.Kind, FolderID: folderID, ParentSessionID: parent, TargetInherited: inherited,
		CapCause: "stalled session #" + strconv.FormatInt(s.SessionID, 10)}, nil
}

// RestartPlace is where a session replacing s starts (the stall restart and
// the chat's restart_session; one owed since an earlier tick uses
// knownRestartPlace): the session's folder, or — when its agent moved into a linked worktree of the workbench folder's repository (its
// recorded working directory, resolved by workbenchgit like the workbench's
// own folder arguments, so a subdirectory maps to the same subpath of that
// worktree) — that worktree; and the workbench folder the session was
// started for (0 = the home folder, only a NULL column). A row or folder
// that cannot be read is an error; the agent's directory failing to resolve
// keeps the session's folder.
func RestartPlace(ctx context.Context, d *db.DB, s db.ArmedSession) (dir string, folderID int64, err error) {
	bench, folderID, err := restartBench(ctx, d, s)
	if err != nil {
		return "", 0, err
	}
	dir, err = agentWorktree(ctx, d, s, bench)
	if err != nil {
		log.Printf("watchman restart: session %d starts in its own folder: its agent's directory cannot be resolved (%s)", s.SessionID, logredact.Class(err))
		return s.Folder, folderID, nil
	}
	return dir, folderID, nil
}

// knownRestartPlace is RestartPlace without its fallback, for a session
// already stopped: an agent's directory that cannot be resolved now is an
// error, because a later look may resolve it to another checkout.
func knownRestartPlace(ctx context.Context, d *db.DB, s db.ArmedSession) (dir string, folderID int64, err error) {
	bench, folderID, err := restartBench(ctx, d, s)
	if err != nil {
		return "", 0, err
	}
	dir, err = agentWorktree(ctx, d, s, bench)
	return dir, folderID, err
}

// restartBench is the workbench folder the session was started for: its path
// and id (0 = the home folder).
func restartBench(ctx context.Context, d *db.DB, s db.ArmedSession) (bench string, folderID int64, err error) {
	row, err := d.GetTerminalSession(s.SessionID)
	if err != nil {
		return "", 0, fmt.Errorf("reading the session's workbench folder: %w", err)
	}
	if !row.WorkbenchFolderID.Valid {
		return s.WorkbenchFolder, 0, nil
	}
	folderID = row.WorkbenchFolderID.Int64
	f, err := d.WorkbenchFolderByID(ctx, folderID)
	if err != nil {
		return "", 0, fmt.Errorf("reading the session's workbench folder %d: %w", folderID, err)
	}
	return f.FolderPath, folderID, nil
}

// agentWorktree is the linked worktree of bench's repository the session's
// agent works in, else the session's own folder. An error means it is not
// known: the directory or bench was not read, or git gave no verdict. One that
// no longer exists (ScopeMissing) is known: the session's folder.
func agentWorktree(ctx context.Context, d *db.DB, s db.ArmedSession, bench string) (string, error) {
	cwd, err := d.TerminalAgentCwd(s.SessionID)
	if err != nil {
		return "", fmt.Errorf("reading the agent's directory: %w", err)
	}
	if cwd.Path == "" || cwd.Path == s.Folder || bench == "" {
		return s.Folder, nil
	}
	// workbenchgit reads a folder it may not look into as one outside a
	// repository. The .git entry's own read tells (a missing one is an answer).
	if _, err := os.Lstat(filepath.Join(bench, ".git")); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", logredact.Errorf("reading the workbench folder: %s", logredact.Text(err.Error()))
	}
	res, err := workbenchgit.ResolveFolder(ctx, workbenchgit.Options{Folder: bench}, cwd.Path)
	if err != nil {
		return "", logredact.Errorf("resolving the agent's directory: %s", logredact.Text(err.Error())) // git's words, paths
	}
	if res.Scope == workbenchgit.ScopeUnresolved { // no error, no verdict: git is unavailable
		return "", errors.New("resolving the agent's directory: git is unavailable")
	}
	if res.Scope != workbenchgit.ScopeWorktree || res.Root == "" {
		return s.Folder, nil
	}
	return res.Root, nil
}

// restartBrief tells the replacement where it stands: the target, the
// branch and worktree dir, the last lines of the stalled session's feed
// (none when the feed cannot be read), the handover asks it inherits
// (InheritLine) and RestartLine. Only the asks' read failing is an error: a
// brief without them would let the replacement's finish supersede the
// carried items.
func (t *Twin) restartBrief(ctx context.Context, s db.ArmedSession, dir string) (string, error) {
	carried, err := t.d.DB.WatchmanCarriedHandoverAsks(ctx, s.SessionID)
	if err != nil {
		return "", err //nolint:wrapcheck // the db error names the session
	}
	var b strings.Builder
	fmt.Fprintf(&b, sessionfeed.WatchmanPrefix+"Target #%d.\n", s.TargetID) // never read as the owner's words
	if out, err := t.read(ctx, dir, "git", "branch", "--show-current"); err == nil {
		if branch := strings.TrimSpace(string(out)); branch != "" {
			fmt.Fprintf(&b, "Branch: %s\n", branch)
		}
	}
	fmt.Fprintf(&b, "Worktree: %s\n", dir)
	if t.d.Feed != nil {
		if lines, err := t.d.Feed(ctx, s.SessionID, restartFeedLines); err != nil {
			log.Printf("watchman stall: session %d: reading its feed: %v", s.SessionID, hidePaths(err))
		} else if len(lines) > 0 {
			b.WriteString("\nThe last lines of the previous session:\n")
			for _, l := range lines {
				b.WriteString(l + "\n")
			}
		}
	}
	if len(carried) > 0 {
		b.WriteString("\n" + InheritLine(carried) + "\n")
	}
	b.WriteString("\n" + RestartLine)
	return b.String(), nil
}

// InheritLine names the handover asks of the previous session held for its
// finish (WatchmanCarriedHandoverAsks, lowest first), which the restart moves
// to the replacement as it settles, and how the replacement passes one to
// its finish. Read before the start: an ask the owner answers before the
// restart settles stays behind, which the line says.
func InheritLine(ids []int64) string {
	refs := make([]string, len(ids))
	for i, id := range ids {
		refs[i] = "#" + strconv.FormatInt(id, 10)
	}
	first := strconv.FormatInt(ids[0], 10)
	if len(ids) == 1 {
		return "You inherit the previous session's handover ask " + refs[0] +
			", held for its finish: it moves to you as the restart settles, unless the owner answers it first. " +
			"Once the work is done, call finish_session with handover_ask_id " + first + "; " + inheritRefused
	}
	return "You inherit the previous session's handover asks " + strings.Join(refs, ", ") +
		", held for its finish: they move to you as the restart settles, unless the owner answers them first. " +
		"Once the work is done, call finish_session with handover_ask_id set to the one that still says what is left " +
		"(for example handover_ask_id " + first + "); the others stay open for the owner, without a handover. " +
		inheritRefusedMany
}

// inheritRefused is the inherit line's way out when the ask did not move
// (answered first, or the finish came before the restart settled): the
// finish gate then refuses the id as not filed by this session.
const (
	inheritRefused     = "if it refuses that id as not filed by this session, the ask stayed with the previous session: finish without it."
	inheritRefusedMany = "If it refuses the id as not filed by this session, that ask stayed with the previous session: finish without it."
)
