package watchmangoal

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"time"
)

// LongCallAfter is how long one tool call of a handed-over session runs before
// the owner is asked whether to restart it (spec
// 2026-12-29-watchman-manager-design.md §5.4).
const LongCallAfter = 2 * time.Hour

// stallMark is what the stall watch wrote of one session.
type stallMark struct {
	// stalled is that its stall is parked (watchman_stalls.parked_at). The row
	// stays when the session works again: a reader lets the work win.
	stalled bool
	// card is the start of the call the owner was asked about, zero for none.
	card time.Time
	// since is when the agent of a parked stall stopped, restarted when its
	// session was started in place of another one; zero = not known, or never.
	since, restarted time.Time
}

// longCall is whether the owner was asked about the call a shows.
func (m stallMark) longCall(a Activity) bool { return !a.Since.IsZero() && m.card.Equal(a.Since) }

// stallMarks reads the marks of sessions in one query; a session the stall
// watch wrote nothing of is left out. The rows are written by the daemon (the
// stall watch, its restarts, and the upkeep prune, which is when a taken-back
// session's row goes), by the transaction that hands a session over (it drops
// the row of a newly armed one, in whichever process arms) and by the session's
// deletion (cascade). This read shares the progress's transaction, so it sees
// the row as it was before such a write or after it, never half of one.
func stallMarks(ctx context.Context, tx *sql.Tx, sessions []int64) (map[int64]stallMark, error) {
	ids, err := json.Marshal(sessions)
	if err != nil {
		return nil, fmt.Errorf("reading the stalls: %w", err)
	}
	rows, err := tx.QueryContext(ctx, `SELECT s.value, w.parked_at IS NOT NULL, COALESCE(c.call_started_at, ''), COALESCE(w.stopped_at, ''),
			COALESCE((SELECT MAX(r.started_at) FROM watchman_starts r
				WHERE w.session_id IS NOT NULL AND r.session_id = s.value AND r.cause = 'restart' AND r.failed = 0), '')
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
		var card, stopped, restarted string
		if err := rows.Scan(&id, &m.stalled, &card, &stopped, &restarted); err != nil {
			return nil, fmt.Errorf("reading the stalls: %w", err)
		}
		m.since, m.restarted = parseStamp(stopped), parseStamp(restarted)
		if card != "" {
			if m.card, err = time.Parse(time.RFC3339Nano, card); err != nil {
				return nil, fmt.Errorf("the long call of session %d: %w", id, err)
			}
		}
		marks[id] = m
	}
	return marks, rows.Err()
}

// OpenCall names one open tool call of an agent.
type OpenCall struct {
	ID    string
	Since time.Time
}

// calls are all open calls of a.
func (a Activity) calls() []OpenCall {
	if a.Since.IsZero() {
		return a.Others
	}
	return append([]OpenCall{{a.CallID, a.Since}}, a.Others...)
}

// HasOpen is whether the call id begun at started is among the open ones. The
// start alone does not name a call: parallel ones share it.
func (a Activity) HasOpen(id string, started time.Time) bool {
	return slices.ContainsFunc(a.calls(), func(c OpenCall) bool { return c.ID == id && c.Since.Equal(started) })
}

// OpenedAt is whether any open call began at started.
func (a Activity) OpenedAt(started time.Time) bool {
	return slices.ContainsFunc(a.calls(), func(c OpenCall) bool { return c.Since.Equal(started) })
}

// OfRun is a without the calls begun before start: the run before left them
// open in the log. A dropped call takes its words with it. A turn whose last
// sign is older is that run's too.
func (a Activity) OfRun(start time.Time) Activity {
	if !a.Since.IsZero() && a.Since.Before(start) {
		a = Activity{Others: a.Others, Known: a.Known}
	}
	if a.TurnAt.Before(start) {
		a.TurnAt = time.Time{}
	}
	a.Others = slices.DeleteFunc(slices.Clone(a.Others), func(c OpenCall) bool { return c.Since.Before(start) })
	return a
}

// OfRuns is f for a reader of the board: an open call counts only in a session
// of runs (the start of each session's live run in the session host), begun in
// that run. The log of an agent that died keeps its call open, and that is no
// work. A session without a run is not read and does nothing. nil runs, as of a
// host that did not answer, say nothing of any session: its words stay, and no
// call counts as open.
func (f ActivityFunc) OfRuns(runs map[int64]time.Time) ActivityFunc {
	if f == nil {
		return nil
	}
	return func(ctx context.Context, sessionID int64) Activity {
		start, ok := runs[sessionID]
		switch {
		case ok:
			return f(ctx, sessionID).OfRun(start)
		case runs != nil:
			return Activity{}
		}
		a := f(ctx, sessionID)
		a.Since, a.CallID, a.Others = time.Time{}, "", nil
		return a
	}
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

// CallTakenBack is CallEnded for a session the owner took back.
func CallTakenBack(sessionID int64) string {
	return fmt.Sprintf("you took session #%d back, Watchman no longer asks about it", sessionID)
}

// CallSessionGone is CallEnded for a deleted session.
func CallSessionGone(sessionID int64) string {
	return fmt.Sprintf("session #%d is gone, nothing to restart", sessionID)
}
