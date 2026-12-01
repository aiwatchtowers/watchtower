package watchmanact

import (
	"context"
	"fmt"
	"log"
	"strconv"
	"strings"
	"time"

	"watchtower/internal/db"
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
// stop or start parks with StallReason; a start that is not allowed now
// (disarmed, cap, retries) parks with StallReason without stopping anything;
// only then is the session stopped and the replacement started, a failure of
// either parking at once so a stopped agent never goes without a card.
func (t *Twin) restartOrPark(ctx context.Context, s db.ArmedSession, st *db.WatchmanStallRow, now time.Time) {
	if t.d.StopSession == nil || t.d.StartSession == nil || s.TargetID == 0 || st.RestartedFrom != 0 {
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
	req := t.restartReq(s)
	ok, err := t.canStart(ctx, req)
	if err != nil {
		log.Printf("watchman stall: session %d: %v", s.SessionID, err)
		return
	}
	if !ok {
		t.parkStall(s, st, StallReason, now)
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

// resumeRestart finishes a restart the daemon left half done: the session's
// run is gone and its row says the replacement is owed. A live replacement
// on the target already means it was made.
func (t *Twin) resumeRestart(ctx context.Context, s db.ArmedSession) {
	st, err := t.d.DB.WatchmanStall(s.SessionID)
	if err != nil {
		log.Printf("watchman stall: %v", err)
		return
	}
	if st == nil || st.LastDelivery != stallRestarting || t.d.StartSession == nil {
		return
	}
	now := t.d.Clock()
	if t.d.LiveForTarget != nil {
		live, ok, err := t.d.LiveForTarget(ctx, s.TargetID, s.SessionID)
		if err != nil {
			log.Printf("watchman stall: session %d: %v", s.SessionID, err)
			return
		}
		if ok {
			if sid, err := t.d.DB.WatchmanLastRestartSession(s.TargetID); err == nil && sid == live {
				t.seedRestarted(sid, s.SessionID, now)
			}
			st.LastDelivery = ""
			if err := t.d.DB.UpsertWatchmanStall(*st); err != nil {
				log.Printf("watchman stall: %v", err)
			}
			return
		}
	}
	t.startReplacement(ctx, s, st, now)
}

// startReplacement starts the session replacing s (already stopped) and
// seeds its stall row; a failure parks s's stall at once.
func (t *Twin) startReplacement(ctx context.Context, s db.ArmedSession, st *db.WatchmanStallRow, now time.Time) {
	started, err := t.startForTarget(ctx, t.restartReq(s))
	if !started || err != nil {
		why := "it was not started"
		if err != nil {
			why = err.Error()
		}
		st.LastDelivery = ""
		t.parkStall(s, st, "The agent stalled and the restart failed: "+why, now)
		return
	}
	if sid, err := t.d.DB.WatchmanLastRestartSession(s.TargetID); err != nil {
		log.Printf("watchman stall: %v", err)
	} else if sid != 0 {
		t.seedRestarted(sid, s.SessionID, now)
	}
	st.LastDelivery = ""
	if err := t.d.DB.UpsertWatchmanStall(*st); err != nil {
		log.Printf("watchman stall: %v", err)
	}
	log.Printf("watchman stall: session %d restarted", s.SessionID)
}

// seedRestarted writes the replacement's stall row, so it is never restarted
// again (a session started by a restart is also found through
// watchman_starts, should this write fail).
func (t *Twin) seedRestarted(newID, oldID int64, now time.Time) {
	if err := t.d.DB.UpsertWatchmanStall(db.WatchmanStallRow{SessionID: newID, StoppedAt: now, RestartedFrom: oldID}); err != nil {
		log.Printf("watchman stall: %v", err)
	}
}

// restartReq is the start path's request for the session replacing s.
func (t *Twin) restartReq(s db.ArmedSession) StartReq {
	return StartReq{WorkbenchID: s.WorkbenchID, TargetID: s.TargetID, Cause: db.WatchmanStartRestart,
		Replacing: s.SessionID, Brief: t.restartBrief(context.Background(), s),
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
