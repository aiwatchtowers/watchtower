package delivery

import (
	"cmp"
	"context"
	"database/sql"
	"fmt"
	"slices"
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
	// goalNoteWindow bounds the lines looked at, by their age: past it a line
	// has expired and its chat was told, unless no daemon ran meanwhile (such
	// a line is then not told).
	goalNoteWindow = QueuedLifetime + 24*time.Hour
	// maxNoteLineRunes caps the line a note quotes.
	maxNoteLineRunes = 160
	// holdOther is a wait with no hold noted: the host could not be reached.
	holdOther = "other"
)

// goalLine is a goal chat's line (session_messages with a goal) and the chat
// it came from.
type goalLine struct {
	id, to, conv        int64
	state, reason, text string
	createdAt           string
	told                []string // the client_keys of its notes in the chat
}

// has reports whether the chat has l's note of stage.
func (l goalLine) has(stage string) bool {
	return slices.Contains(l.told, db.WatchmanLineChatKey(l.id, stage))
}

// noteGoalLines tells each goal's chat what became of the lines it queued:
// one that waits longer than goalHoldTold (once per reason), one that failed,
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
		if stage == "" || l.has(stage) {
			continue
		}
		if quoted := strings.Join(strings.Fields(strings.TrimPrefix(l.text, sessionmsg.OwnerChatHeader)), " "); quoted != "" {
			text += "\n\n> " + textutil.Truncate(quoted, maxNoteLineRunes, "…")
		}
		if err := d.DB.WithTx(func(tx *sql.Tx) error {
			return watchmanact.InsertChatNote(tx, l.conv, text, db.WatchmanLineChatKey(l.id, stage))
		}); err != nil {
			d.logf("telling the goal's chat about message %d: %v", l.id, err)
		}
	}
}

// goalLines are the recent goal lines that have a chat. A chat younger than
// the line is another goal's on the same target. The notes are read by a
// range of the unique client_key index (';' follows ':'), never by the chat's
// length; the context type is a constant so that the chat is found through
// its partial index.
func (d *Deliverer) goalLines(ctx context.Context) ([]goalLine, error) {
	rows, err := d.DB.QueryContext(ctx, `
		SELECT s.id, COALESCE(s.to_session_id, 0), c.id, s.state, s.reason, s.text, s.created_at,
			COALESCE((SELECT group_concat(m.client_key, ' ') FROM chat_messages m WHERE m.conversation_id = c.id
				AND m.client_key >= ?1 || s.id || ':' AND m.client_key < ?1 || s.id || ';'), '')
		FROM session_messages s JOIN chat_conversations c ON c.id = (
			SELECT id FROM chat_conversations WHERE context_type = '`+db.WatchmanGoalContextType+`' AND context_id = CAST(s.goal_target_id AS TEXT)
			ORDER BY updated_at DESC, id DESC LIMIT 1)
		WHERE s.goal_target_id IS NOT NULL AND s.created_at >= ?2
			AND CAST(strftime('%s', s.created_at) AS INTEGER) + 1 > c.created_at
		ORDER BY s.id`,
		db.WatchmanLineChatKeyPrefix, d.now().Add(-goalNoteWindow).UTC().Format(time.RFC3339))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []goalLine
	for rows.Next() {
		var l goalLine
		var told string
		if err := rows.Scan(&l.id, &l.to, &l.conv, &l.state, &l.reason, &l.text, &l.createdAt, &told); err != nil {
			return nil, err
		}
		l.told = strings.Fields(told)
		out = append(out, l)
	}
	return out, rows.Err()
}

// goalNote is the note l's state asks for: its key's stage and its text; "" =
// none.
func (d *Deliverer) goalNote(l goalLine) (stage, text string) {
	to := "a deleted session"
	if l.to != 0 {
		to = fmt.Sprintf("session #%d", l.to)
	}
	switch l.state {
	case db.SessionMessageFailed:
		return "failed", goalFailedText(to, l.reason)
	case db.SessionMessageDelivered:
		if l.reason == db.SessionMessageTypedNotSubmitted {
			return "typed", fmt.Sprintf("**Typed, not sent:** the line went into the input of %s, but Return was not pressed. "+
				"If it is still there, press Return or clear it.", to)
		}
		if len(l.told) > 0 { // its wait was told
			return "delivered", fmt.Sprintf("**Delivered** to %s.", to)
		}
	case sessionmsg.StateQueued:
		at, err := time.Parse(time.RFC3339, l.createdAt)
		if err != nil || d.now().Sub(at) < goalHoldTold {
			return "", ""
		}
		hold := d.holdOf(l.id)
		if hold == "" && len(l.told) > 0 {
			return "", "" // not looked at since a restart: what was told stands
		}
		hold = cmp.Or(hold, holdOther)
		return "held:" + hold, fmt.Sprintf("**Not delivered yet:** the line to %s is waiting. %s", to, goalHoldText(hold))
	}
	return "", ""
}

// holdOf is why message id was last held; "" = it was not.
func (d *Deliverer) holdOf(id int64) string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.lastHold[id]
}

// goalHoldText is what a held line waits for, in the owner's words. The gate
// answers agent_busy also when the hooks' events were lost.
func goalHoldText(hold string) string {
	switch hold {
	case sessionhost.HeldPromptHasText:
		return "The session's input holds text that was not sent. Open the session and send or clear that text; the line goes in after it."
	case sessionline.HoldNeedsApproval, sessionhost.HeldDialog:
		return "The session shows a permission prompt. Answer it; the line goes in after it."
	case sessionline.HoldAgentBusy:
		return "The agent is busy, or its state is not known; the line goes in when it can take one."
	default:
		return "The session cannot take a line right now."
	}
}

// goalFailedText is a failed line's note. Only a reason that leaves the
// paste unknown says the line may have arrived.
func goalFailedText(to, reason string) string {
	var why string
	switch reason {
	case sessionmsg.ReasonDeliveryUnknown, sessionmsg.ReasonUnknownAfterRestart:
		return fmt.Sprintf("**Delivery not confirmed:** the line to %s may not have arrived. Check the session before sending it again.", to)
	case sessionmsg.ReasonLeftGoal:
		why = "the session left this goal before the line could go in (taken back, closed or moved)"
	case sessionmsg.ReasonNotRunning:
		// Nothing was pasted (a lost Return is delivery_unknown), but a row
		// an older version failed may have been: this promises nothing.
		return fmt.Sprintf("**Not delivered:** the line to %s did not go in: the session is not running. "+
			"If it stopped just now, check it before sending the line again.", to)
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
	return fmt.Sprintf("**Not delivered:** the line to %s did not go in: %s. Nothing was typed.", to, why)
}
