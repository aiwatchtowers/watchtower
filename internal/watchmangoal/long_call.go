package watchmangoal

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"regexp"
	"time"
)

// LongCallAfter is how long one tool call of a handed-over session runs before
// the owner is asked whether to restart it (spec
// 2026-12-29-watchman-manager-design.md §5.4).
const LongCallAfter = 2 * time.Hour

// stallMark is what the stall watch wrote of one session.
type stallMark struct {
	// stalled is that its stall is parked (watchman_stalls.parked_at).
	stalled bool
	// card is the start of the call the owner was asked about, zero for none.
	card time.Time
}

// longCall is whether the owner was asked about the call a shows.
func (m stallMark) longCall(a Activity) bool { return !a.Since.IsZero() && m.card.Equal(a.Since) }

// stallMarks reads the marks of sessions in one query; a session the stall
// watch wrote nothing of is left out.
func stallMarks(ctx context.Context, tx *sql.Tx, sessions []int64) (map[int64]stallMark, error) {
	ids, err := json.Marshal(sessions)
	if err != nil {
		return nil, fmt.Errorf("reading the stalls: %w", err)
	}
	rows, err := tx.QueryContext(ctx, `SELECT s.value, w.parked_at IS NOT NULL, COALESCE(c.call_started_at, '')
		FROM json_each(?) s
		LEFT JOIN watchman_stalls w ON w.session_id = s.value AND w.parked_at IS NOT NULL
		LEFT JOIN watchman_long_calls c ON c.session_id = s.value AND c.card_at IS NOT NULL
		WHERE w.session_id IS NOT NULL OR c.session_id IS NOT NULL`, string(ids))
	if err != nil {
		return nil, fmt.Errorf("reading the stalls: %w", err)
	}
	defer func() { _ = rows.Close() }()
	marks := map[int64]stallMark{}
	for rows.Next() {
		var id int64
		var m stallMark
		var card string
		if err := rows.Scan(&id, &m.stalled, &card); err != nil {
			return nil, fmt.Errorf("reading the stalls: %w", err)
		}
		if card != "" {
			if m.card, err = time.Parse(time.RFC3339Nano, card); err != nil {
				return nil, fmt.Errorf("the long call of session %d: %w", id, err)
			}
		}
		marks[id] = m
	}
	return marks, rows.Err()
}

// CallMinutes is how many whole minutes the open call of a has run at now: 0
// under a minute and without a call.
func CallMinutes(a Activity, now time.Time) int {
	if a.Since.IsZero() {
		return 0
	}
	return max(0, int(now.Sub(a.Since)/time.Minute))
}

var testRun = regexp.MustCompile(`(?i)\btests?\b`)

// CallLabel names the open call of a in a line for the owner: "tests" for a
// test run, else what a prompt is told. Never the command.
func CallLabel(a Activity) string {
	if testRun.MatchString(a.Text) {
		return "tests"
	}
	return cmp.Or(a.forPrompt(), "a call")
}

// CallDuration is minutes as the owner reads them: "14 min", "2 h 10 min", ""
// for none.
func CallDuration(minutes int) string {
	h, m := minutes/60, minutes%60
	switch {
	case minutes <= 0:
		return ""
	case h == 0:
		return fmt.Sprintf("%d min", m)
	case m == 0:
		return fmt.Sprintf("%d h", h)
	}
	return fmt.Sprintf("%d h %d min", h, m)
}

// LongCallQuestion is the text of a long call's card.
func LongCallQuestion(sessionID int64, a Activity, now time.Time) string {
	label, verb := CallLabel(a), "runs"
	if label == "tests" {
		verb = "run"
	}
	return fmt.Sprintf("#%d: %s %s %s. Restart?", sessionID, label, verb, CallDuration(CallMinutes(a, now)))
}

// CallEnded is why the card of a long call restarts nothing any more; at is
// when the end was seen.
func CallEnded(at time.Time) string {
	return fmt.Sprintf("the call ended at %s, nothing to restart", at.Local().Format("15:04"))
}

// CallSessionGone is CallEnded for a deleted session.
func CallSessionGone(sessionID int64) string {
	return fmt.Sprintf("session #%d is gone, nothing to restart", sessionID)
}
