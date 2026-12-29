package watchmangoal

import (
	"context"
	"database/sql"
	"fmt"
	"log"
	"strings"
	"time"

	"watchtower/internal/db"
	"watchtower/internal/sessionmsg"
	"watchtower/internal/watchman"
)

// noteTextLimit caps one text a Watchman line quotes, in runes.
const noteTextLimit = 600

// noteText is s as a Watchman line in the goal chat quotes it: redacted, on
// one line, clipped.
func noteText(s string) string {
	return watchman.OneLine(s, noteTextLimit)
}

// HandedOverText tells a session that Watchman has it; goal is its unreached
// goal target, 0 for none. The brief shows it, and the hand-over's message
// starts with it.
func HandedOverText(goal int64) string {
	if goal == 0 {
		return "The owner handed this session to Watchman; asks are answered by his twin; do not wait, keep working."
	}
	return fmt.Sprintf("The owner handed this session to Watchman with goal #%[1]d; asks are answered by his twin; "+
		"do not wait, keep working. Create this goal's tasks under #%[1]d.", goal)
}

// handoverLine is the hand-over's line in the goal chat; title is the
// session's, already through noteText.
func handoverLine(title string, criteria int) string {
	parts := []string{"**Handed over**"}
	if title != "" {
		parts = append(parts, title)
	}
	return strings.Join(append(parts, fmt.Sprintf("%d criteria", criteria)), " · ")
}

// writeHandoverLine puts line into the goal target's chat, which it creates
// when there is none, in the hand-over's transaction.
func writeHandoverLine(tx *sql.Tx, target int64, line string, armedAt time.Time) error {
	conv, err := ConversationFor(tx, target)
	if err != nil {
		return err
	}
	_, err = db.InsertWatchmanChatNoteTx(tx, conv, line, db.WatchmanHandoverChatKey(armedAt))
	return err
}

// tellSession queues the message that gives a session its new goal, and
// reports whether it did. The hand-over is committed by now, so a failure is
// only logged and not retried: the session's next brief says the same. The
// row is tied to the armed goal, so it is not typed into a session taken back
// before the delivery.
func (deps Deps) tellSession(ctx context.Context, workbench, sessionID, goal int64) bool {
	_, err := deps.DB.InsertSessionMessage(ctx, db.SessionMessage{
		WorkbenchID: workbench,
		ToSessionID: sql.NullInt64{Int64: sessionID, Valid: true},
		Kind:        sessionmsg.KindMessage,
		Text: HandedOverText(goal) + fmt.Sprintf(" Break the goal into tasks under #%d (create_targets) and set their statuses as you work.",
			goal),
		GoalTargetID: sql.NullInt64{Int64: goal, Valid: true},
		GoalArmed:    true,
	})
	if err != nil {
		log.Printf("watchman: telling session %d about goal #%d: %v", sessionID, goal, err)
	}
	return err == nil
}
