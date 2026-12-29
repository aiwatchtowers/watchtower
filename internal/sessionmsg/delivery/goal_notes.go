package delivery

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"watchtower/internal/db"
	"watchtower/internal/sessionhost"
	"watchtower/internal/sessionline"
	"watchtower/internal/sessionmsg"
	"watchtower/internal/textutil"
	"watchtower/internal/watchmanact"
)

const (
	// goalHoldTold is how long a goal's line waits before its chat is told.
	goalHoldTold = time.Minute
	// goalNoteWindow bounds the lines looked at: past it a line is settled
	// and its chat was told.
	goalNoteWindow = QueuedLifetime + 24*time.Hour
	// maxNoteLineRunes caps the line a note quotes.
	maxNoteLineRunes = 160
	// holdNotRunning is the hold of a line whose session does not run.
	holdNotRunning = "not_running"
)

// goalLine is a goal chat's line (session_messages with a goal) and the chat
// it came from.
type goalLine struct {
	id, to, conv              int64
	state, reason, text       string
	createdAt                 string
	cleared, heldTold, ending bool // ending: its failed, typed or delivered note is there
}

// noteGoalLines tells each goal's chat what became of the lines it queued:
// one that waits longer than goalHoldTold (once, with why), one that failed,
// one left typed without its Return, and one delivered after its wait was
// told. A goal's line has no sending session, so nobody else hears of it
// (#1483). It reads the settled rows rather than hooking each settle, so a
// crash in between loses no note; the note's key keeps it single.
func (d *Deliverer) noteGoalLines(ctx context.Context) {
	lines, err := d.goalLines(ctx)
	if err != nil {
		d.logf("reading the goal chats' lines: %v", err)
		return
	}
	for _, l := range lines {
		stage, text := d.goalNote(l)
		if stage == "" {
			continue
		}
		if quoted := strings.Join(strings.Fields(l.text), " "); quoted != "" {
			text += "\n\n> " + textutil.Truncate(quoted, maxNoteLineRunes, "…")
		}
		if err := d.DB.WithTx(func(tx *sql.Tx) error {
			return watchmanact.InsertChatNote(tx, l.conv, text, db.WatchmanLineChatKey(l.id, stage))
		}); err != nil {
			d.logf("telling the goal's chat about message %d: %v", l.id, err)
		}
	}
}

// goalLines are the recent goal lines that have a chat and no final note. A
// chat younger than the line is another goal's on the same target.
func (d *Deliverer) goalLines(ctx context.Context) ([]goalLine, error) {
	prefix := db.WatchmanChatKeyPrefix + "line:"
	rows, err := d.DB.QueryContext(ctx, `
		SELECT id, session, conv, state, reason, text, created_at, cleared, held, ending FROM (
			SELECT s.id, COALESCE(s.to_session_id, 0) AS session, c.id AS conv, s.state, s.reason, s.text, s.created_at,
				s.prompt_cleared_at IS NOT NULL AS cleared,
				EXISTS (SELECT 1 FROM chat_messages m WHERE m.conversation_id = c.id AND m.client_key LIKE ?1 || s.id || ':held:%') AS held,
				EXISTS (SELECT 1 FROM chat_messages m WHERE m.conversation_id = c.id
					AND m.client_key IN (?1 || s.id || ':failed', ?1 || s.id || ':typed', ?1 || s.id || ':delivered')) AS ending
			FROM session_messages s JOIN chat_conversations c ON c.id = (
				SELECT id FROM chat_conversations WHERE context_type = ?2 AND context_id = CAST(s.goal_target_id AS TEXT)
				ORDER BY updated_at DESC, id DESC LIMIT 1)
			WHERE s.goal_target_id IS NOT NULL AND s.created_at >= ?3
				AND CAST(strftime('%s', s.created_at) AS INTEGER) + 1 > c.created_at)
		WHERE NOT ending ORDER BY id`,
		prefix, db.WatchmanGoalContextType, d.now().Add(-goalNoteWindow).UTC().Format(time.RFC3339))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []goalLine
	for rows.Next() {
		var l goalLine
		if err := rows.Scan(&l.id, &l.to, &l.conv, &l.state, &l.reason, &l.text, &l.createdAt, &l.cleared, &l.heldTold, &l.ending); err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

// goalNote is the note l needs now: its key's stage and its text; "" = none.
func (d *Deliverer) goalNote(l goalLine) (stage, text string) {
	switch l.state {
	case db.SessionMessageFailed:
		return "failed", goalFailedText(l.to, l.reason)
	case db.SessionMessageDelivered:
		switch {
		case l.reason == db.SessionMessageTypedNotSubmitted && !l.cleared:
			return "typed", fmt.Sprintf("**Not sent yet:** the line is typed into session #%d, but Return was not pressed. "+
				"Open the session and press Return, or clear the line.", l.to)
		case l.heldTold && l.reason == "":
			return "delivered", fmt.Sprintf("**Delivered** to session #%d.", l.to)
		}
	case sessionmsg.StateQueued:
		at, err := time.Parse(time.RFC3339, l.createdAt)
		if err != nil || l.heldTold || d.now().Sub(at) < goalHoldTold {
			return "", ""
		}
		hold := d.holdOf(l.id)
		if strings.HasPrefix(l.reason, db.SessionMessageWaitingPrefix) {
			hold = holdNotRunning
		}
		if why := goalHoldText(hold); why != "" {
			return "held:" + hold, fmt.Sprintf("**Not delivered yet:** the line to session #%d is waiting. %s", l.to, why)
		}
	}
	return "", ""
}

// holdOf is why message id was last held; "" = it was not.
func (d *Deliverer) holdOf(id int64) string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.lastHold[id]
}

// goalHoldText is what a held line waits for, in the owner's words; "" for
// no hold.
func goalHoldText(hold string) string {
	switch hold {
	case "":
		return ""
	case sessionhost.HeldPromptHasText:
		return "The session's input holds text that was not sent. Open the session and send or clear that text; the line goes in after it."
	case sessionline.HoldNeedsApproval, sessionhost.HeldDialog:
		return "The session shows a permission prompt. Answer it; the line goes in after it."
	case sessionline.HoldAgentBusy:
		return "The agent is busy; the line goes in when it can take one."
	case holdNotRunning:
		return "The session is not running; the line goes in when it runs again."
	default:
		return "The session cannot take a line right now."
	}
}

// goalFailedText is a failed line's note. Only a reason that leaves the
// paste unknown says the line may have arrived.
func goalFailedText(to int64, reason string) string {
	var why string
	switch reason {
	case sessionmsg.ReasonDeliveryUnknown, sessionmsg.ReasonUnknownAfterRestart:
		return fmt.Sprintf("**Delivery not confirmed:** the line to session #%d may not have arrived. Check the session before sending it again.", to)
	case sessionmsg.ReasonLeftGoal:
		why = "the session left this goal before the line could go in (taken back, closed or moved)"
	case sessionmsg.ReasonNotRunning:
		why = "the session is not running"
	case sessionmsg.ReasonNotFound, sessionmsg.ReasonNotAPeer:
		why = "the session is gone from this project"
	case sessionmsg.ReasonPromptNotCleared:
		why = "the session's input held unsent text the whole time"
	case sessionmsg.ReasonExpired:
		why = "the session could not take it in time"
	case sessionmsg.ReasonFolderGone:
		why = "the session's folder is gone"
	case sessionmsg.ReasonTooLarge:
		why = "the line is too long"
	default:
		why = "the session cannot take typed lines"
	}
	return fmt.Sprintf("**Not delivered:** the line to session #%d did not go in: %s. Nothing was typed.", to, why)
}
