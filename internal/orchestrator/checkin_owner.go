package orchestrator

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"watchtower/internal/db"
	"watchtower/internal/logredact"
	"watchtower/internal/ownerlines"
	"watchtower/internal/watchmangoal"
)

// CheckinOwner is what a check-in's gate knows of the owner's own lines (spec
// 2026-12-31-watchman-sub-sessions-view, Part 4 "The check-in").
type CheckinOwner struct {
	// Since is when the turn began to read the lines its prompt shows; zero =
	// not known, which refuses every act on a session.
	Since time.Time
	// Wrote reports whether the session holds an owner's line that the turn's
	// prompt does not show, read at the moment of the call. An error = not
	// known now, or not when the prompt was composed; an ownerlines.ErrNotCovered
	// = the session was taken back; an ownerlines.ErrGone comes with the answer
	// for the conversations that are left.
	Wrote func(ctx context.Context, sessionID int64, since time.Time) (bool, error)
}

var (
	errOwnerUnread = refusedf("could not read what the owner wrote in this session; report it")
	errOwnerWrote  = refusedf("the owner wrote in this session since this check-in began; leave it")
)

// allows refuses an act on a session the owner wrote in since the check-in
// began, or whose lines are not known. Any other tool passes, and so does a
// call that names no session: the tool refuses that itself.
func (o CheckinOwner) allows(ctx context.Context, d *db.DB, tool string, args json.RawMessage) error {
	session, err := actedSession(ctx, d, tool, args)
	if err != nil {
		log.Printf("orchestrator: %s in a check-in: its session was not read (%s)", tool, logredact.Class(err))
		return errOwnerUnread
	}
	if session == 0 {
		return nil
	}
	return o.allowsOn(ctx, d, tool, session)
}

// SessionGate is a check-in turn's Binding.SessionGate: allows for a tool on a
// session it already has.
func (o CheckinOwner) SessionGate(d *db.DB) func(ctx context.Context, tool string, sessionID int64) error {
	return func(ctx context.Context, tool string, sessionID int64) error {
		return o.allowsOn(ctx, d, tool, sessionID)
	}
}

func (o CheckinOwner) allowsOn(ctx context.Context, d *db.DB, tool string, session int64) error {
	if o.Since.IsZero() || o.Wrote == nil {
		return errOwnerUnread
	}
	wrote, err := o.Wrote(ctx, session, o.Since)
	if errors.Is(err, ownerlines.ErrNotCovered) { // taken back: in checkinSession's words
		return errNotHanded(session)
	}
	if errors.Is(err, ownerlines.ErrGone) && tool == "close_session" {
		// A transcript that is gone already does not hold the close of a
		// finished session: the lines that are left decide.
		var finished bool
		if finished, err = sessionFinished(ctx, d, session); err == nil && !finished {
			err = ownerlines.ErrGone
		}
	}
	if err != nil {
		log.Printf("orchestrator: %s in a check-in: what the owner wrote in session %d is not known (%s)", tool, session, logredact.Class(err))
		return errOwnerUnread
	}
	if wrote {
		return errOwnerWrote
	}
	return nil
}

// sessionFinished fails for a session being deleted: a check-in may not act on
// one (closeScope), so nothing is said of it here.
func sessionFinished(ctx context.Context, d *db.DB, session int64) (finished bool, err error) {
	err = d.QueryRowContext(ctx, `SELECT finished_at IS NOT NULL FROM terminal_sessions WHERE id = ? AND `+db.NotDeletingSQL, session).Scan(&finished)
	if err != nil {
		return false, fmt.Errorf("reading whether session #%d finished: %w", session, err)
	}
	return finished, nil
}

// actedSession is the session a check-in's call acts on, an ask's for
// answer_ask; 0 = none.
func actedSession(ctx context.Context, d *db.DB, tool string, args json.RawMessage) (int64, error) {
	var a struct {
		SessionID int64 `json:"session_id"`
		AskID     int64 `json:"ask_id"`
	}
	_ = json.Unmarshal(args, &a) // what does not decode is the tool's to refuse
	switch tool {
	case "message_session", "watchman_agent_line", "restart_session", "stop_session", "close_session":
		return a.SessionID, nil
	case "answer_ask":
		var session int64
		err := d.QueryRowContext(ctx, `SELECT COALESCE(session_id, 0) FROM owner_asks WHERE id = ?`, a.AskID).Scan(&session)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return 0, fmt.Errorf("reading ask #%d: %w", a.AskID, err)
		}
		return session, nil
	}
	return 0, nil
}

// shownGrant opens a check-in's stored grants: what its prompt shows of the
// owner's lines. A check-in has no other grants (ParseAccess).
const shownGrant = "owner_lines:"

// unreadLines stands there for the number of a session marked as not read.
const unreadLines = "unread"

// CheckinGrants is shown (watchmangoal.CheckinOwnerLines.Shown), as the turn's key keeps it
// (db.OrchestratorTurnAccess.Grants) for every MCP child of the turn:
// "owner_lines:7=3,12=0,15=unread".
func CheckinGrants(shown map[int64]int) string {
	if len(shown) == 0 {
		return ""
	}
	pairs := make([]string, 0, len(shown))
	for _, id := range slices.Sorted(maps.Keys(shown)) {
		lines := unreadLines
		if shown[id] != watchmangoal.LinesUnread {
			lines = strconv.Itoa(shown[id])
		}
		pairs = append(pairs, fmt.Sprintf("%d=%s", id, lines))
	}
	return shownGrant + strings.Join(pairs, ",")
}

// CheckinShown reads CheckinGrants back; "" = the prompt had no session. Anything
// else is an error.
func CheckinShown(grants string) (map[int64]int, error) {
	if grants == "" {
		return nil, nil
	}
	list, ok := strings.CutPrefix(grants, shownGrant)
	if !ok {
		return nil, errors.New("the check-in's stored grants are not a list of sessions")
	}
	shown := map[int64]int{}
	for pair := range strings.SplitSeq(list, ",") {
		id, lines, _ := strings.Cut(pair, "=")
		session, err := strconv.ParseInt(id, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("the check-in's sessions: %w", err)
		}
		if _, twice := shown[session]; twice {
			return nil, fmt.Errorf("the check-in's stored grants name session %d twice", session)
		}
		if lines == unreadLines {
			shown[session] = watchmangoal.LinesUnread
			continue
		}
		n, err := strconv.ParseUint(lines, 10, 31)
		if err != nil {
			return nil, fmt.Errorf("the check-in's lines of session %d: %w", session, err)
		}
		shown[session] = int(n)
	}
	return shown, nil
}
