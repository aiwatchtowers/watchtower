package watchmanact

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"time"

	"watchtower/internal/db"
	"watchtower/internal/watchman"
	"watchtower/internal/watchmangoal"
)

// CloseRefusal is why a close leaves a session where it is: Why, in the
// owner's words, what would be lost or what holds it.
type CloseRefusal struct{ Why string }

func (r *CloseRefusal) Error() string { return r.Why }

// CloseRequest is one close after a merge. Still, asked right before the stop
// and before the cleanup, says why the session is not the twin's to close any
// more; With is written in the transaction that deletes the row.
type CloseRequest struct {
	WorkbenchID, SessionID int64
	Still                  func(context.Context) error
	With                   func(*sql.Tx) error
}

// errNotClosable is Still's answer for a session that left the list: taken
// back, its leaf reopened, a sub-session or an ask appeared.
var errNotClosable = errors.New("the session is not to be closed any more")

// closeRetryAfter is how long a session whose close did not go through is left
// alone: each try runs git, and what held it seldom goes within a tick.
const closeRetryAfter = 5 * time.Minute

// CloseMerged closes the armed sessions whose work is done and merged (spec
// 2026-12-29-watchman-manager §4.6): the leaf is done, the merge step verified
// its branch, nothing hangs on the session (db.WatchmanClosableSessions), and
// the close's own checks find nothing it would lose. It writes one chat line
// for each one closed, with the delete, and one for each one kept. A host or a
// read that fails, or a process that stops half-way, leaves the session on the
// list for a later pass. Only the daemon's one twin loop calls it.
func (t *Twin) CloseMerged(ctx context.Context) (closed int, err error) {
	if t.d.CloseSession == nil {
		return 0, nil
	}
	tried := map[int64]bool{}
	for again := true; again; {
		again = false
		list, err := t.d.DB.WatchmanClosableSessions(ctx, 0)
		if err != nil {
			return closed, err //nolint:wrapcheck // names the read
		}
		t.forgetCloses(list)
		for _, s := range list {
			if err := ctx.Err(); err != nil {
				return closed, err //nolint:wrapcheck // the daemon is stopping
			}
			if tried[s.SessionID] || t.d.Clock().Before(t.closeAfter[s.SessionID]) {
				continue
			}
			tried[s.SessionID] = true
			if t.closeMerged(ctx, s) {
				closed++
				again = true // its parent may have no sub-session left now
			}
		}
	}
	return closed, nil
}

// forgetCloses drops the waits of sessions that left the list.
func (t *Twin) forgetCloses(list []db.ArmedSession) {
	listed := map[int64]bool{}
	for _, s := range list {
		listed[s.SessionID] = true
	}
	for id := range t.closeAfter {
		if !listed[id] {
			delete(t.closeAfter, id)
		}
	}
}

// closeMerged closes session s, or says once why it stays.
func (t *Twin) closeMerged(ctx context.Context, s db.ArmedSession) bool {
	id := s.SessionID
	if _, err := MergedHeads(ctx, t.d.DB, id); err != nil {
		return false // not merged by the merge step: the owner's to close
	}
	err := t.d.CloseSession(ctx, CloseRequest{WorkbenchID: s.WorkbenchID, SessionID: id,
		Still: func(ctx context.Context) error { return t.stillClosable(ctx, id) },
		With: func(tx *sql.Tx) error {
			return closeNote(ctx, tx, s.TargetID, fmt.Sprintf("closed-%d", id), fmt.Sprintf("**Closed** · session #%d after its merge", id))
		}})
	if err == nil {
		return true
	}
	t.closeAfter[id] = t.d.Clock().Add(closeRetryAfter)
	var kept *CloseRefusal
	switch {
	case errors.As(err, &kept):
		text := fmt.Sprintf("**Kept** · session #%d after its merge: %s", id, watchman.OneLine(kept.Why, decisionLineMax))
		if err := t.d.DB.WithTx(func(tx *sql.Tx) error {
			return closeNote(ctx, tx, s.TargetID, fmt.Sprintf("closekept-%d", id), text)
		}); err != nil {
			log.Printf("watchman twin: the line of kept session #%d was not written (%T)", id, err)
		}
	case !errors.Is(err, errNotClosable) && ctx.Err() == nil:
		log.Printf("watchman twin: closing session #%d after its merge failed (%T); it is tried again later", id, err)
	}
	return false
}

// stillClosable reads again whether session id may be closed.
func (t *Twin) stillClosable(ctx context.Context, id int64) error {
	now, err := t.d.DB.WatchmanClosableSessions(ctx, id)
	if err != nil {
		return err //nolint:wrapcheck // names the read
	}
	if len(now) == 0 {
		return errNotClosable
	}
	return nil
}

// closeNote adds text once (key) to the chat of the goal over target; with no
// goal there is no line.
func closeNote(ctx context.Context, tx *sql.Tx, target int64, key, text string) error {
	goal, err := db.WatchmanGoalFor(ctx, tx, target)
	if err != nil || goal == 0 {
		return err //nolint:wrapcheck // names the read
	}
	conv, err := watchmangoal.ConversationFor(tx, goal)
	if err != nil {
		return err //nolint:wrapcheck // names the target
	}
	_, err = db.InsertWatchmanChatNoteTx(tx, conv, text, db.WatchmanChatKeyPrefix+key)
	return err //nolint:wrapcheck // names the note
}
