package db

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
)

// The lines the minute pass writes into the chat of an armed goal (spec
// 2026-12-29-watchman-live-handover §2.3). A line is known by its client_key,
// so the chat itself says what is written already.

const (
	// WatchmanGuardChatKeyPrefix starts the key of a command line; the highest
	// item id it covers follows.
	WatchmanGuardChatKeyPrefix = WatchmanChatKeyPrefix + "guard:"
	watchmanStatusKeyPrefix    = WatchmanChatKeyPrefix + "status:"
	watchmanSessionKeyPrefix   = WatchmanChatKeyPrefix + "session:"

	// watchmanFeedStatusMax caps the status lines of a goal in one pass; the
	// rest come with the next one.
	watchmanFeedStatusMax = 20
	// watchmanFeedNamesMax caps the commands a verdict names.
	watchmanFeedNamesMax = 3
	// watchmanFeedHold is how long after it was queued an open check holds
	// back the count of the commands after it. watchmanFeedLookBack is how old
	// a command the first command line of a goal may count: a goal handed over
	// before the lines existed has days of decisions, and those are not
	// written afterwards. It is longer than the hold, so what a check held
	// back is still counted by the pass after the hold ends.
	watchmanFeedHold     = 10 * time.Minute
	watchmanFeedLookBack = 15 * time.Minute
	// watchmanWaitingAfter is how long a session waits before a line says so:
	// it keeps out the stop between two turns and the wait for the twin.
	watchmanWaitingAfter = 3 * time.Minute
)

// WatchmanFeedLine is one line for a goal's chat and its client_key.
type WatchmanFeedLine struct{ Key, Text string }

// WatchmanFeedGoal is what the chat of one goal lacks.
type WatchmanFeedGoal struct {
	Goal        int64              // the goal's target
	GuardCursor int64              // highest item id a guard line covers; 0 = none
	Lines       []WatchmanFeedLine // oldest first; at most one guard line
}

// feedLine is a line and when what it tells happened.
type feedLine struct {
	WatchmanFeedLine
	at string
}

// WatchmanFeed reads, in a read-only transaction, the lines every armed,
// not reached goal lacks. Goals with nothing new are left out. A goal that
// cannot be read is in the error, and the others are returned with it.
// clip is applied to every text taken from a row (title, summary, error).
func (db *DB) WatchmanFeed(ctx context.Context, now time.Time, clip func(string) string) ([]WatchmanFeedGoal, error) {
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, fmt.Errorf("reading the Watchman feed: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	goals, err := openWatchmanGoals(ctx, tx)
	if err != nil {
		return nil, fmt.Errorf("listing the goals of the Watchman feed: %w", err)
	}
	var out []WatchmanFeedGoal
	var errs []error
	for _, goal := range goals {
		g, err := watchmanFeedGoal(ctx, tx, goal, now, clip)
		if err != nil {
			errs = append(errs, fmt.Errorf("reading the feed of goal %d: %w", goal, err))
			continue
		}
		if len(g.Lines) > 0 {
			out = append(out, g)
		}
	}
	return out, errors.Join(errs...)
}

// openWatchmanGoals lists the targets of the goals not reached.
func openWatchmanGoals(ctx context.Context, q Querier) ([]int64, error) {
	rows, err := q.QueryContext(ctx, `SELECT target_id FROM watchman_goals WHERE reached_at IS NULL ORDER BY target_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// watchmanFeedGoal is what the chat of goal lacks; no lines when it is not armed.
func watchmanFeedGoal(ctx context.Context, tx *sql.Tx, goal int64, now time.Time, clip func(string) string) (WatchmanFeedGoal, error) {
	g := WatchmanFeedGoal{Goal: goal}
	since, armed, err := watchmanFeedSince(ctx, tx, goal)
	if err != nil || !armed {
		return g, err
	}
	if g.GuardCursor, err = watchmanGuardCursor(ctx, tx, goal); err != nil {
		return g, err
	}
	// Decisions and status changes are stamped in whole seconds, the hand-over
	// in nanoseconds: its own second counts as after it.
	since = since.Truncate(time.Second)
	from := since
	if lookBack := now.Add(-watchmanFeedLookBack); g.GuardCursor == 0 && lookBack.After(from) {
		from = lookBack
	}
	lines, err := watchmanCommandLine(ctx, tx, goal, g.GuardCursor, from, now.Add(-watchmanFeedHold), clip)
	if err != nil {
		return g, err
	}
	statuses, err := watchmanStatusLines(ctx, tx, goal, since, clip)
	if err != nil {
		return g, err
	}
	lines = append(lines, statuses...)
	sessions, err := watchmanSessionLines(ctx, tx, goal, since, now.Add(-watchmanWaitingAfter), clip)
	if err != nil {
		return g, err
	}
	lines = append(lines, sessions...)
	// Stamps are UTC ISO-8601; some writers keep fractions of a second.
	slices.SortStableFunc(lines, func(a, b feedLine) int { return cmp.Compare(feedSecond(a.at), feedSecond(b.at)) })
	for _, l := range lines {
		g.Lines = append(g.Lines, l.WatchmanFeedLine)
	}
	return g, nil
}

func feedSecond(at string) string { return at[:min(len(at), len("2006-01-02T15:04:05"))] }

// watchmanFeedSince is when the work of goal was handed over: the arming of
// the nearest armed target from it up, else the first of WatchmanGoalArming's
// rows. checkin_armed_at is not asked: this pass runs before the claim that
// moves it to a new hand-over.
func watchmanFeedSince(ctx context.Context, q Querier, goal int64) (since time.Time, armed bool, err error) {
	if since, err = WatchmanArmedAncestorSince(ctx, q, goal); err != nil || !since.IsZero() {
		return since, err == nil, err
	}
	rows, err := WatchmanGoalArming(ctx, q, goal)
	if err != nil || len(rows) == 0 {
		return time.Time{}, false, err
	}
	first := slices.MinFunc(rows, func(a, b WatchmanArming) int { return a.ArmedAt.Compare(b.ArmedAt) })
	return first.ArmedAt, true, nil
}

// watchmanGuardCursor is the highest item id a command line in goal's chats
// covers; 0 = none.
func watchmanGuardCursor(ctx context.Context, q Querier, goal int64) (cursor int64, err error) {
	err = q.QueryRowContext(ctx, `SELECT COALESCE(MAX(CAST(substr(m.client_key, ?3) AS INTEGER)), 0)
		FROM chat_conversations c JOIN chat_messages m ON m.conversation_id = c.id
		WHERE c.context_type = ?1 AND c.context_id = CAST(?2 AS TEXT) AND m.client_key LIKE '`+WatchmanGuardChatKeyPrefix+`%'`,
		WatchmanGoalContextType, goal, len(WatchmanGuardChatKeyPrefix)+1).Scan(&cursor)
	if err != nil {
		return 0, fmt.Errorf("reading the last command line: %w", err)
	}
	return cursor, nil
}

// The verdicts of a command line, in its order. The first three are
// WatchmanShownChoiceSQL's titles without guardTitlePrefix.
const (
	guardTitlePrefix  = "Command "
	verdictLeftForYou = "left for you"
)

var feedVerdicts = []string{"allowed once", "sent back to rewrite", "refused", verdictLeftForYou}

// watchmanGoalItemSQL holds for an item of the goal's tasks, or of a session
// on one of them, unless its session is being deleted (alias-free columns,
// inside watchmanGoalOwnCTE).
const watchmanGoalItemSQL = `((target_id IN (SELECT id FROM own) OR (target_id IS NULL AND session_id IN (
	SELECT id FROM terminal_sessions WHERE target_id IN (SELECT id FROM own))))
	AND COALESCE(session_id, 0) NOT IN (SELECT id FROM terminal_sessions WHERE NOT (` + NotDeletingSQL + `)))`

// watchmanCommandLine is the one line about the commands Watchman decided
// for goal's sessions past cursor and not before from, none when there are
// none. A check the owner's answer closed is none of Watchman's, and a stop
// counts once, when it is parked.
//
// A check has its id from when it was queued and is decided later, so the
// count stops below the lowest open one queued after holdFrom: a line that
// covers a higher id would hide it for good. One at or below the cursor is
// hidden already, so it holds nothing. An older one is stuck, or its session
// was taken back and nobody answers it. A merge check (merge_pr is
// set) waits for CI, up to a day, and does not stop the count. Known limit:
// an older check or a merge check that ends after a line covered a higher id
// is in no line. Nor is a permission prompt sent back to rewrite that late:
// only guard checks hold the count.
func watchmanCommandLine(ctx context.Context, tx *sql.Tx, goal, cursor int64, from, holdFrom time.Time, clip func(string) string) ([]feedLine, error) {
	rows, err := tx.QueryContext(ctx, watchmanGoalOwnCTE+` SELECT id, question, park_reason, outcome, `+WatchmanShownChoiceSQL+`, COALESCE(decided_at, created_at)
		FROM watchman_items
		WHERE id > ?2 AND state = 'done' AND (kind = 'guard' OR `+watchmanSentBackSQL+`) AND outcome IN ('answered', 'parked')
		  AND julianday(COALESCE(decided_at, created_at)) >= julianday(?3)
		  AND `+watchmanGoalItemSQL+`
		  AND id < COALESCE((SELECT MIN(id) FROM watchman_items
			WHERE id > ?2 AND kind = 'guard' AND state != 'done' AND merge_pr = '' AND julianday(created_at) > julianday(?4)
			  AND `+watchmanGoalItemSQL+`), id + 1)
		ORDER BY id`, goal, cursor, wmArmTime(from), wmArmTime(holdFrom))
	if err != nil {
		return nil, fmt.Errorf("reading the commands: %w", err)
	}
	defer rows.Close()
	counts, names := map[string]int{}, map[string][]string{}
	var last int64
	var at string
	for rows.Next() {
		var id int64
		var question, limit, outcome, title, decided string
		if err := rows.Scan(&id, &question, &limit, &outcome, &title, &decided); err != nil {
			return nil, fmt.Errorf("reading the commands: %w", err)
		}
		// Only a question the guard wrote is read, by the limit it starts with.
		tool := ""
		if l, called := GuardCallName(question); l == limit {
			tool = called
		}
		verdict := strings.TrimPrefix(title, guardTitlePrefix)
		switch {
		case outcome == "parked" && tool == "":
			continue // about the session itself (parkSessionItem), no command
		case outcome == "parked" || verdict == "not checked":
			verdict = verdictLeftForYou
		}
		last, at = id, decided
		counts[verdict]++
		if tool != "" && len(names[verdict]) < watchmanFeedNamesMax {
			names[verdict] = append(names[verdict], clip(tool)+" · "+clip(limit))
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reading the commands: %w", err)
	}
	if last == 0 {
		return nil, nil
	}
	parts := []string{"**Commands**"}
	for _, v := range feedVerdicts {
		if counts[v] == 0 {
			continue
		}
		part := fmt.Sprintf("%d %s", counts[v], v)
		// The owner may have to act on these two, so they name the command's
		// tool and limit, never the command.
		if named := names[v]; len(named) > 0 && (v == "refused" || v == verdictLeftForYou) {
			if more := counts[v] - len(named); more > 0 {
				named = append(named, fmt.Sprintf("+%d more", more))
			}
			part += " (" + strings.Join(named, ", ") + ")"
		}
		parts = append(parts, part)
	}
	return []feedLine{{WatchmanFeedLine{Key: fmt.Sprint(WatchmanGuardChatKeyPrefix, last), Text: strings.Join(parts, " · ")}, at}}, nil
}

// guardWord is what a limit and a tool look like.
var guardWord = regexp.MustCompile(`^[\w.-]+$`)

// GuardCallName is the limit and the tool of a guard item's question, which
// the guard hook stores as "<limit> — <tool>: <command>"; "" for what cannot
// be read. The command, which only Redact has cleaned, is never part of it.
func GuardCallName(question string) (limit, tool string) {
	limit, call, _ := strings.Cut(question, " — ")
	if call == "" || !guardWord.MatchString(limit) {
		return "", ""
	}
	tool, _, named := strings.Cut(call, ":")
	if !named || !guardWord.MatchString(tool) {
		return limit, ""
	}
	return limit, tool
}

// feedStatusTitles names a status change by where it went; a status without
// a title has no line.
var feedStatusTitles = map[string]string{
	"todo":        "Back to to-do",
	"in_progress": "In progress",
	"in_review":   "In review",
	"done":        "Done",
	"blocked":     "Blocked",
	"dismissed":   "Dismissed",
}

// watchmanStatusLines are the status changes of the tasks under goal since
// the hand-over that have no line, oldest first. The owner knows what he
// moved, and a parent's status repeats its child's. The actor system is
// Watchman's close, the Jira sync, the end of a snooze or of a block: the row
// does not say which, so neither does the line.
func watchmanStatusLines(ctx context.Context, tx *sql.Tx, goal int64, since time.Time, clip func(string) string) ([]feedLine, error) {
	rows, err := tx.QueryContext(ctx, watchmanGoalOwnCTE+` SELECT h.id, h.target_id, t.text, h.from_status IS NULL, h.to_status, h.actor, h.changed_at
		FROM target_status_history h JOIN targets t ON t.id = h.target_id
		WHERE h.target_id IN (SELECT id FROM own) AND h.target_id != ?1 AND h.actor != ?2
		  AND julianday(h.changed_at) >= julianday(?3)
		  AND NOT EXISTS (SELECT 1 FROM targets c WHERE c.parent_id = t.id)
		  AND NOT EXISTS (SELECT 1 FROM chat_conversations c JOIN chat_messages m ON m.conversation_id = c.id
			WHERE c.context_type = ?4 AND c.context_id = CAST(?1 AS TEXT) AND m.client_key = '`+watchmanStatusKeyPrefix+`' || h.id)
		ORDER BY h.id`, goal, ActorOwner, wmArmTime(since), WatchmanGoalContextType)
	if err != nil {
		return nil, fmt.Errorf("reading the status changes: %w", err)
	}
	defer rows.Close()
	var out []feedLine
	for len(out) < watchmanFeedStatusMax && rows.Next() {
		var id, target int64
		var title, to, actor, at string
		var created bool
		if err := rows.Scan(&id, &target, &title, &created, &to, &actor, &at); err != nil {
			return nil, fmt.Errorf("reading the status changes: %w", err)
		}
		what := feedStatusTitles[to]
		if created {
			what = "New task"
		}
		if what == "" {
			continue
		}
		text := fmt.Sprintf("**%s** · #%d %s", what, target, clip(title))
		if actor == ActorSystem {
			text += " · automatic"
		}
		out = append(out, feedLine{WatchmanFeedLine{Key: fmt.Sprint(watchmanStatusKeyPrefix, id), Text: text}, at})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reading the status changes: %w", err)
	}
	return out, nil
}

// feedSessionTitles names how a session stopped, by the word in the line's key.
var feedSessionTitles = map[string]string{
	"finished": "Session finished",
	"failed":   "Session stopped with an error",
	"waiting":  "Session is waiting",
}

// watchmanSessionLines are the stops since the hand-over that the sessions of
// goal's tasks show now and that have no line. A session that finished and
// then failed has both. A failed turn is stored as waiting too, with one
// stamp for both (SetTerminalAgentState), so it is not told again as a wait;
// neither is a finished session, nor one with agents or shells in flight or
// just ended: their end moves only agent_background_at, and the agent goes on
// by itself a moment later (sessionstate's backgroundGrace).
func watchmanSessionLines(ctx context.Context, tx *sql.Tx, goal int64, since, waitingBy time.Time, clip func(string) string) ([]feedLine, error) {
	rows, err := tx.QueryContext(ctx, watchmanGoalOwnCTE+`,
		sess AS (SELECT * FROM terminal_sessions WHERE target_id IN (SELECT id FROM own) AND `+NotDeletingSQL+`),
		stops(id, title, what, detail, at) AS (
			SELECT id, title, 'finished', finish_summary, finished_at FROM sess
			UNION ALL SELECT id, title, 'failed', agent_error, agent_failed_at FROM sess
			-- a failed turn is stored as waiting with the same stamp: one stop, one line
			UNION ALL SELECT id, title, 'waiting', '', agent_state_at FROM sess
				WHERE agent_state = 'waiting' AND finished_at IS NULL AND agent_failed_at IS NOT agent_state_at
				  AND COALESCE(agent_background, 0) = 0 AND COALESCE(agent_background_shells, 0) = 0
				  AND julianday(agent_state_at) <= julianday(?3)
				  AND (agent_background_at IS NULL OR julianday(agent_background_at) <= julianday(?3)))
		SELECT s.id, s.title, s.what, s.detail, s.at FROM stops s
		WHERE julianday(s.at) >= julianday(?2)
		  AND NOT EXISTS (SELECT 1 FROM chat_conversations c JOIN chat_messages m ON m.conversation_id = c.id
			WHERE c.context_type = ?4 AND c.context_id = CAST(?1 AS TEXT)
			  AND m.client_key = '`+watchmanSessionKeyPrefix+`' || s.id || ':' || s.what || ':' || s.at)
		ORDER BY s.at, s.id`, goal, wmArmTime(since), wmArmTime(waitingBy), WatchmanGoalContextType)
	if err != nil {
		return nil, fmt.Errorf("reading the stopped sessions: %w", err)
	}
	defer rows.Close()
	var out []feedLine
	for rows.Next() {
		var id int64
		var title, what, detail, at string
		if err := rows.Scan(&id, &title, &what, &detail, &at); err != nil {
			return nil, fmt.Errorf("reading the stopped sessions: %w", err)
		}
		detail = strings.TrimSpace(detail)
		if what == "finished" { // the summary's first line only
			detail, _, _ = strings.Cut(detail, "\n")
			detail = strings.TrimSpace(detail)
		}
		text := fmt.Sprintf("**%s** · %s", feedSessionTitles[what], clip(title))
		if detail != "" {
			text += " · " + clip(detail)
		}
		key := fmt.Sprintf("%s%d:%s:%s", watchmanSessionKeyPrefix, id, what, at)
		out = append(out, feedLine{WatchmanFeedLine{Key: key, Text: text}, at})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reading the stopped sessions: %w", err)
	}
	return out, nil
}

// WatchmanFeedStillValidTx says whether the goal is still armed and not
// reached, and whether its guard cursor is still cursor.
func WatchmanFeedStillValidTx(ctx context.Context, tx *sql.Tx, goal, cursor int64) (armed, cursorHolds bool, err error) {
	var open bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM watchman_goals WHERE target_id = ? AND reached_at IS NULL)`, goal).Scan(&open); err != nil {
		return false, false, fmt.Errorf("checking goal %d for the Watchman feed: %w", goal, err)
	}
	if !open {
		return false, false, nil
	}
	if armed, err = WatchmanGoalArmed(ctx, tx, goal); err != nil || !armed {
		return false, false, err
	}
	now, err := watchmanGuardCursor(ctx, tx, goal)
	return true, err == nil && now == cursor, err
}
