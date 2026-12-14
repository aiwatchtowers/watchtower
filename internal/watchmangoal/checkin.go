package watchmangoal

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"watchtower/internal/asks"
	"watchtower/internal/db"
)

// NothingChanged is the digest's line when no kind has an entry.
const NothingChanged = "Ничего не изменилось."

// DigestTarget is one status change of a target under the goal.
type DigestTarget struct {
	ID       int64
	Text     string
	From, To string // From is "" for the first status a target got
	At       time.Time
}

// DigestSession is a session bound to a target under the goal that was
// active since the digest's start.
type DigestSession struct {
	ID         int64
	Title      string
	TargetID   int64
	State      string // working | waiting | approval, "" = unknown
	Finished   bool
	Summary    string // the last finish_session summary
	LastActive time.Time
}

// DigestPR is a pull request linked to a target under the goal.
type DigestPR struct {
	TargetID int64
	Text     string
	PR       string // a number or URL, as the target stores it
	Status   string
}

// DigestAsk is an owner ask on a target under the goal: open, or answered
// (or filed) since the digest's start.
type DigestAsk struct {
	ID       int64
	Title    string
	Status   string
	TargetID int64
	Answer   string // the answer as the agent reads it; "" while open
}

// CheckinDigest is what a check-in turn reads about its goal: facts since
// Since, at most limit entries per kind, the rest only counted.
type CheckinDigest struct {
	Since     time.Time
	Targets   []DigestTarget
	Sessions  []DigestSession
	PRs       []DigestPR
	Asks      []DigestAsk
	Decisions []string

	MoreTargets, MoreSessions, MorePRs, MoreAsks, MoreDecisions int
}

const digestStamp = "2006-01-02T15:04:05"

// ReadCheckinDigest reads the digest of goalID (the goal's target id) since
// `since`, in one read-only transaction. A limit under 1 means no entries.
func ReadCheckinDigest(ctx context.Context, d *db.DB, goalID int64, since time.Time, limit int) (CheckinDigest, error) {
	out := CheckinDigest{Since: since}
	if limit < 0 {
		limit = 0
	}
	tx, err := d.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return out, fmt.Errorf("reading the check-in digest: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	s := since.UTC().Format(digestStamp)
	// Every time column here is UTC ISO-8601; the first 19 characters compare as a time.
	if out.Targets, out.MoreTargets, err = digestTargets(ctx, tx, goalID, s, limit); err != nil {
		return out, err
	}
	if out.Sessions, out.MoreSessions, err = digestSessions(ctx, tx, goalID, s, limit); err != nil {
		return out, err
	}
	if out.PRs, out.MorePRs, err = digestPRs(ctx, tx, goalID, s, limit); err != nil {
		return out, err
	}
	if out.Asks, out.MoreAsks, err = digestAsks(ctx, tx, goalID, s, limit); err != nil {
		return out, err
	}
	if out.Decisions, out.MoreDecisions, err = digestDecisions(ctx, tx, goalID, s, limit); err != nil {
		return out, err
	}
	return out, nil
}

// digestRows runs query (bound to goalID, since, limit+1) and hands each row
// to scan; it returns how many rows were left past limit.
func digestRows(ctx context.Context, tx *sql.Tx, what, query string, goalID int64, since string, limit int, scan func(*sql.Rows) error) (more int, err error) {
	rows, err := tx.QueryContext(ctx, db.WatchmanGoalOwnCTE+query, goalID, since)
	if err != nil {
		return 0, fmt.Errorf("reading the digest's %s: %w", what, err)
	}
	defer func() { _ = rows.Close() }()
	n := 0
	for rows.Next() {
		n++
		if n > limit {
			continue // counted, not kept
		}
		if err := scan(rows); err != nil {
			return 0, fmt.Errorf("reading the digest's %s: %w", what, err)
		}
	}
	if err := rows.Err(); err != nil {
		return 0, fmt.Errorf("reading the digest's %s: %w", what, err)
	}
	return max(n-limit, 0), nil
}

func parseStamp(s string) time.Time {
	for _, layout := range []string{time.RFC3339Nano, digestStamp} {
		if t, err := time.Parse(layout, s); err == nil {
			return t
		}
	}
	return time.Time{}
}

func digestTargets(ctx context.Context, tx *sql.Tx, goalID int64, since string, limit int) (out []DigestTarget, more int, err error) {
	more, err = digestRows(ctx, tx, "targets", ` SELECT t.id, t.text, COALESCE(h.from_status, ''), h.to_status, h.changed_at
		FROM target_status_history h JOIN targets t ON t.id = h.target_id
		WHERE h.target_id IN (SELECT id FROM own) AND substr(h.changed_at, 1, 19) > ?2
		ORDER BY h.changed_at DESC, h.id DESC`, goalID, since, limit, func(r *sql.Rows) error {
		var x DigestTarget
		var at string
		if err := r.Scan(&x.ID, &x.Text, &x.From, &x.To, &at); err != nil {
			return err
		}
		x.At = parseStamp(at)
		out = append(out, x)
		return nil
	})
	return out, more, err
}

func digestSessions(ctx context.Context, tx *sql.Tx, goalID int64, since string, limit int) (out []DigestSession, more int, err error) {
	more, err = digestRows(ctx, tx, "sessions", ` SELECT id, title, target_id, COALESCE(agent_state, ''), finished_at IS NOT NULL,
			finish_summary, last_active_at
		FROM terminal_sessions
		WHERE target_id IN (SELECT id FROM own) AND substr(last_active_at, 1, 19) > ?2
		ORDER BY last_active_at DESC, id DESC`, goalID, since, limit, func(r *sql.Rows) error {
		var x DigestSession
		var at string
		if err := r.Scan(&x.ID, &x.Title, &x.TargetID, &x.State, &x.Finished, &x.Summary, &at); err != nil {
			return err
		}
		x.LastActive = parseStamp(at)
		out = append(out, x)
		return nil
	})
	return out, more, err
}

func digestPRs(ctx context.Context, tx *sql.Tx, goalID int64, since string, limit int) (out []DigestPR, more int, err error) {
	more, err = digestRows(ctx, tx, "PRs", ` SELECT id, text, pr, status FROM targets
		WHERE id IN (SELECT id FROM own) AND pr != '' AND substr(updated_at, 1, 19) > ?2
		ORDER BY updated_at DESC, id DESC`, goalID, since, limit, func(r *sql.Rows) error {
		var x DigestPR
		if err := r.Scan(&x.TargetID, &x.Text, &x.PR, &x.Status); err != nil {
			return err
		}
		out = append(out, x)
		return nil
	})
	return out, more, err
}

func digestAsks(ctx context.Context, tx *sql.Tx, goalID int64, since string, limit int) (out []DigestAsk, more int, err error) {
	more, err = digestRows(ctx, tx, "asks", ` SELECT id, title, status, target_id, kind, payload, answer FROM owner_asks
		WHERE target_id IN (SELECT id FROM own) AND status != 'withdrawn'
			AND (status = 'open' OR substr(created_at, 1, 19) > ?2 OR substr(answered_at, 1, 19) > ?2)
		ORDER BY COALESCE(NULLIF(answered_at, ''), created_at) DESC, id DESC`, goalID, since, limit, func(r *sql.Rows) error {
		var x DigestAsk
		var kind, payload, answer string
		if err := r.Scan(&x.ID, &x.Title, &x.Status, &x.TargetID, &kind, &payload, &answer); err != nil {
			return err
		}
		if answer != "" {
			// A stored answer that does not render still shows that it is there.
			if text, _, err := asks.RenderStored(kind, "", payload, answer); err == nil {
				x.Answer = text
			} else {
				x.Answer = "(answered; the answer could not be read)"
			}
		}
		out = append(out, x)
		return nil
	})
	return out, more, err
}

// digestDecisions lists the decision lines written since: the session
// decisions on the goal's targets and sessions, and the choices Watchman made
// on the items of those sessions.
func digestDecisions(ctx context.Context, tx *sql.Tx, goalID int64, since string, limit int) (out []string, more int, err error) {
	more, err = digestRows(ctx, tx, "decisions", ` , sess(id) AS (SELECT id FROM terminal_sessions WHERE target_id IN (SELECT id FROM own))
		SELECT line FROM (
			SELECT decided_by || ': ' || decision AS line, created_at AS at, id
			FROM session_decisions
			WHERE (target_id IN (SELECT id FROM own) OR session_id IN (SELECT id FROM sess)) AND substr(created_at, 1, 19) > ?2
			UNION ALL
			SELECT 'watchman: ' || COALESCE(NULLIF(question, ''), kind) || ' → ' || choice, decided_at, 1000000000 + id
			FROM watchman_items
			WHERE (target_id IN (SELECT id FROM own) OR session_id IN (SELECT id FROM sess)) AND state = 'done' AND choice != ''
				AND substr(decided_at, 1, 19) > ?2
		) ORDER BY at DESC, id DESC`, goalID, since, limit, func(r *sql.Rows) error {
		var line string
		if err := r.Scan(&line); err != nil {
			return err
		}
		out = append(out, line)
		return nil
	})
	return out, more, err
}

// Render is the digest as plain text for the compose prompt: the headings
// Targets, Sessions, PRs, Asks and Decisions, an empty kind left out, and
// NothingChanged when all are.
func (c CheckinDigest) Render() string {
	var b strings.Builder
	section := func(head string, lines []string, more int) {
		if len(lines) == 0 && more == 0 {
			return
		}
		b.WriteString(head + "\n")
		for _, l := range lines {
			b.WriteString("- " + l + "\n")
		}
		if more > 0 {
			fmt.Fprintf(&b, "… and %d more\n", more)
		}
	}
	var lines []string
	for _, t := range c.Targets {
		from := t.From
		if from == "" {
			from = "new"
		}
		lines = append(lines, fmt.Sprintf("#%d %s: %s → %s", t.ID, oneLine(t.Text), from, t.To))
	}
	section("Targets:", lines, c.MoreTargets)
	lines = nil
	for _, s := range c.Sessions {
		state := s.State
		if s.Finished {
			state = "finished"
		}
		l := fmt.Sprintf("#%d %s (target #%d, %s)", s.ID, oneLine(s.Title), s.TargetID, orDash(state))
		if s.Summary != "" {
			l += ": " + oneLine(s.Summary)
		}
		lines = append(lines, l)
	}
	section("Sessions:", lines, c.MoreSessions)
	lines = nil
	for _, p := range c.PRs {
		lines = append(lines, fmt.Sprintf("%s: target #%d %s (%s)", oneLine(p.PR), p.TargetID, oneLine(p.Text), p.Status))
	}
	section("PRs:", lines, c.MorePRs)
	lines = nil
	for _, a := range c.Asks {
		l := fmt.Sprintf("#%d %s (%s, target #%d)", a.ID, oneLine(a.Title), a.Status, a.TargetID)
		if a.Answer != "" {
			l += ": " + oneLine(a.Answer)
		}
		lines = append(lines, l)
	}
	section("Asks:", lines, c.MoreAsks)
	section("Decisions:", oneLines(c.Decisions), c.MoreDecisions)
	if b.Len() == 0 {
		return NothingChanged
	}
	return strings.TrimRight(b.String(), "\n")
}

func oneLines(in []string) []string {
	out := make([]string, len(in))
	for i, s := range in {
		out[i] = oneLine(s)
	}
	return out
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}
