package watchmanact

import (
	"context"
	"crypto/sha256"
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
// owner's words, what would be lost or what holds it; Stopped, that this close
// had stopped the session's agent by then.
type CloseRefusal struct {
	Why     string
	Stopped bool
}

func (r *CloseRefusal) Error() string { return r.Why }

// CloseRequest is one close after a merge. Still says why the session is not
// the twin's to close any more; it is asked right before the stop and the
// cleanup, in the transaction that marks the row, before each removal and in
// the transaction that deletes the row (there with the close's own mark
// lifted). Marked is written with the mark (its stamp; whether this close
// stopped the agent), With with the delete.
type CloseRequest struct {
	WorkbenchID, SessionID int64
	Still                  func(ctx context.Context, tx *sql.Tx) error
	Marked                 func(tx *sql.Tx, stamp string, stopped bool) error
	With                   func(*sql.Tx) error
}

// ErrNotClosable is Still's answer for a session that left the list: taken
// back, its leaf reopened, a sub-session or an ask appeared.
var ErrNotClosable = errors.New("the session is not to be closed any more")

// closeRetryAfter is how long a session whose close did not go through is left
// alone: each try runs git, and what held it seldom goes within a tick.
const closeRetryAfter = 5 * time.Minute

// CloseMerged closes the armed sessions whose work is done and merged (spec
// 2026-12-29-watchman-manager §4.6): the leaf is done, the merge step verified
// its branch, nothing hangs on the session (db.WatchmanClosableSessions), and
// the close's own checks find nothing it would lose. It writes one chat line
// for each one closed, with the delete, and one for each reason one was kept.
// A host or a read that fails, or a process that stops half-way, leaves the
// session on the list for a later pass. Only the daemon's one twin loop calls
// it.
func (t *Twin) CloseMerged(ctx context.Context) (closed int, err error) {
	if t.d.CloseSession == nil {
		return 0, nil
	}
	t.SettleCloses(ctx)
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

// SettleCloses ends the closes that began and neither deleted their session
// nor took their mark back (the process died in between): a session still
// marked by one is shown again, for CloseMerged to close anew, and one the
// app's launch requeue deleted first gets its "Closed" line, once
// (db.SettleWatchmanClose says who wins). It calls no model, so it runs while
// background AI is paused too: a session never waits hidden for that. Only the
// twin loop calls it, so no close of this process is under way.
func (t *Twin) SettleCloses(ctx context.Context) {
	intents, err := t.d.DB.WatchmanCloseIntents(ctx)
	if err != nil {
		if ctx.Err() == nil {
			log.Printf("watchman twin: reading the closes to settle failed (%T)", err)
		}
		return
	}
	for _, i := range intents {
		_, err := t.d.DB.SettleWatchmanClose(ctx, i, func(tx *sql.Tx) error {
			return closedNote(ctx, tx, i.TargetID, i.SessionID)
		})
		if err != nil {
			if ctx.Err() == nil {
				log.Printf("watchman twin: settling the close of session #%d failed (%T); it is tried again later", i.SessionID, err)
			}
			continue
		}
		if i.Stopped {
			t.closeStopped[i.SessionID] = true
		}
	}
}

// forgetCloses drops what is kept of sessions that left the list.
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
	for id := range t.closeStopped {
		if !listed[id] {
			delete(t.closeStopped, id)
		}
	}
}

// closeMerged closes session s, or says why it stays, once for each reason.
func (t *Twin) closeMerged(ctx context.Context, s db.ArmedSession) bool {
	id := s.SessionID
	if _, err := MergedHeads(ctx, t.d.DB, id); err != nil {
		return false // not merged by the merge step: the owner's to close
	}
	if t.closeStopped[id] && t.d.Live != nil {
		if _, live, err := t.d.Live(ctx, id); err == nil && live {
			delete(t.closeStopped, id) // somebody started it again
		}
	}
	err := t.d.CloseSession(ctx, CloseRequest{WorkbenchID: s.WorkbenchID, SessionID: id,
		Still: func(ctx context.Context, tx *sql.Tx) error { return stillClosable(ctx, tx, id) },
		Marked: func(tx *sql.Tx, stamp string, stopped bool) error {
			return t.d.DB.SetWatchmanCloseIntent(tx, db.WatchmanCloseIntent{WorkbenchID: s.WorkbenchID, SessionID: id,
				TargetID: s.TargetID, Stamp: stamp, Stopped: stopped || t.closeStopped[id]})
		},
		With: func(tx *sql.Tx) error {
			if _, err := db.DropWatchmanCloseIntent(ctx, tx, id); err != nil {
				return err //nolint:wrapcheck // names the write
			}
			return closedNote(ctx, tx, s.TargetID, id)
		}})
	// A mark that could not be taken back, or a row the app deleted first.
	t.SettleCloses(ctx)
	if err == nil {
		return true
	}
	t.closeAfter[id] = t.d.Clock().Add(closeRetryAfter)
	var kept *CloseRefusal
	switch {
	case ctx.Err() != nil: // the daemon is stopping
	case errors.As(err, &kept):
		if kept.Stopped {
			t.closeStopped[id] = true
		}
		if err := t.d.DB.WithTx(func(tx *sql.Tx) error {
			return keptNote(ctx, tx, s.TargetID, id, watchman.OneLine(kept.Why, decisionLineMax), t.closeStopped[id])
		}); err != nil {
			log.Printf("watchman twin: the line of kept session #%d was not written (%T)", id, err)
		}
	case !errors.Is(err, ErrNotClosable):
		log.Printf("watchman twin: closing session #%d after its merge failed (%T); it is tried again later", id, err)
	}
	return false
}

// stillClosable reads again whether session id may be closed.
func stillClosable(ctx context.Context, tx *sql.Tx, id int64) error {
	now, err := db.WatchmanClosableSessionsOn(ctx, tx, id)
	if err != nil {
		return err //nolint:wrapcheck // names the read
	}
	if len(now) == 0 {
		return ErrNotClosable
	}
	return nil
}

// closedNote says once that session id was closed.
func closedNote(ctx context.Context, tx *sql.Tx, target, id int64) error {
	return closeNote(ctx, tx, target, fmt.Sprintf("closed-%d", id), "", fmt.Sprintf("**Closed** · session #%d after its merge", id))
}

// keptNote says once for each reason why session id stays, and, when its close
// stopped the agent, that it did. A reason said with the stop is not said again
// without it: after a restart the twin no longer knows who stopped the agent.
func keptNote(ctx context.Context, tx *sql.Tx, target, id int64, why string, stopped bool) error {
	hash := sha256.Sum256([]byte(why))
	key := fmt.Sprintf("closekept-%d-%x", id, hash[:8])
	withStop := key + "-stopped"
	if stopped {
		return closeNote(ctx, tx, target, withStop, "", fmt.Sprintf("**Kept** · session #%d after its merge, its agent stopped: %s", id, why))
	}
	return closeNote(ctx, tx, target, key, withStop, fmt.Sprintf("**Kept** · session #%d after its merge: %s", id, why))
}

// closeNote adds text once (key) to the chat of the goal over target, unless
// that chat has the note unless ("" = none); with no goal there is no line.
func closeNote(ctx context.Context, tx *sql.Tx, target int64, key, unless, text string) error {
	goal, err := db.WatchmanGoalFor(ctx, tx, target)
	if err != nil || goal == 0 {
		return err //nolint:wrapcheck // names the read
	}
	conv, err := watchmangoal.ConversationFor(tx, goal)
	if err != nil {
		return err //nolint:wrapcheck // names the target
	}
	if unless != "" {
		var said bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM chat_messages WHERE conversation_id = ? AND client_key = ?)`,
			conv, db.WatchmanChatKeyPrefix+unless).Scan(&said); err != nil {
			return fmt.Errorf("reading what was said in the goal's chat: %w", err)
		}
		if said {
			return nil
		}
	}
	_, err = db.InsertWatchmanChatNoteTx(tx, conv, text, db.WatchmanChatKeyPrefix+key)
	return err //nolint:wrapcheck // names the note
}
