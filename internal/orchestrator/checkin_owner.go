package orchestrator

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strconv"
	"strings"
	"time"

	"watchtower/internal/db"
	"watchtower/internal/logredact"
)

// CheckinOwner is what a check-in's gate knows of the owner's own lines (spec
// 2026-12-31-watchman-sub-sessions-view, Part 4 "The check-in").
type CheckinOwner struct {
	// Since is when the turn began to read the lines its prompt shows; zero =
	// not known, which refuses every act on a session.
	Since time.Time
	// Wrote reports whether the owner wrote in the session since then, read at
	// the moment of the call. An error = not known: that the lines cannot be
	// read now, or that the turn's prompt could not show them.
	Wrote func(ctx context.Context, sessionID int64, since time.Time) (bool, error)
}

var (
	errOwnerUnread = errors.New("could not read what the owner wrote in this session; report it")
	errOwnerWrote  = errors.New("the owner wrote in this session since this check-in began; leave it")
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
	if o.Since.IsZero() || o.Wrote == nil {
		return errOwnerUnread
	}
	wrote, err := o.Wrote(ctx, session, o.Since)
	if err != nil {
		log.Printf("orchestrator: %s in a check-in: what the owner wrote in session %d is not known (%s)", tool, session, logredact.Class(err))
		return errOwnerUnread
	}
	if wrote {
		return errOwnerWrote
	}
	return nil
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

// unreadGrant opens a check-in's stored grants: the sessions whose lines its
// prompt could not show. A check-in has no other grants (ParseAccess).
const unreadGrant = "owner_lines_unread:"

// CheckinGrants is unread as the turn's key keeps it
// (db.OrchestratorTurnAccess.Grants), for every MCP child of the turn.
func CheckinGrants(unread []int64) string {
	if len(unread) == 0 {
		return ""
	}
	ids := make([]string, 0, len(unread))
	for _, id := range unread {
		ids = append(ids, strconv.FormatInt(id, 10))
	}
	return unreadGrant + strings.Join(ids, ",")
}

// CheckinUnread reads CheckinGrants back. Anything else is an error, never "all
// were read".
func CheckinUnread(grants string) ([]int64, error) {
	if grants == "" {
		return nil, nil
	}
	list, ok := strings.CutPrefix(grants, unreadGrant)
	if !ok {
		return nil, errors.New("the check-in's stored grants are not a list of unread sessions")
	}
	var unread []int64
	for s := range strings.SplitSeq(list, ",") {
		id, err := strconv.ParseInt(s, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("the check-in's unread sessions: %w", err)
		}
		unread = append(unread, id)
	}
	return unread, nil
}
