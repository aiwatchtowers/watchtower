package watchmangoal

import (
	"context"
	"database/sql"
	"fmt"
	"sort"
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
	Status   string // the target's status
	State    string // the PR's state in the cache (merged)
	MergedAt time.Time
}

// DigestAsk is an owner ask on a target under the goal: open, or answered
// (or filed) since the digest's start.
type DigestAsk struct {
	ID        int64
	Title     string
	Status    string
	TargetID  int64 // 0 = an ask of a session under the goal, without a target
	SessionID int64
	Answer    string // the answer as the agent reads it; "" while open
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

// sessCTE is the sessions of the goal's targets; a row that names no target of
// its own belongs to the goal through its session.
const sessCTE = `sess(id) AS (SELECT id FROM terminal_sessions WHERE target_id IN (SELECT id FROM own) AND ` + db.NotDeletingSQL + `)`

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

// digestRows runs query (bound to goalID and since) and hands the first limit
// rows to scan; it returns how many rows came past limit. The query reads
// every match: the count needs them, the cap is applied here.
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
		WHERE h.target_id IN (SELECT id FROM own) AND substr(h.changed_at, 1, 19) >= ?2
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

// sessionActivity is a session's latest sign of life: its last activity, its
// finish and its agent's last state write (the last two do not move
// last_active_at), each cut to seconds.
const sessionActivity = `max(substr(last_active_at, 1, 19), COALESCE(substr(finished_at, 1, 19), ''), COALESCE(substr(agent_state_at, 1, 19), ''))`

// sessionActivityFull is the same moment to the millisecond, for ordering.
// Each stamp is put in one format first: as raw text '...:00Z' would sort
// above '...:00.900Z'.
const sessionActivityFull = `max(COALESCE(strftime('%Y-%m-%dT%H:%M:%f', last_active_at), ''), COALESCE(strftime('%Y-%m-%dT%H:%M:%f', finished_at), ''),
	COALESCE(strftime('%Y-%m-%dT%H:%M:%f', agent_state_at), ''))`

func digestSessions(ctx context.Context, tx *sql.Tx, goalID int64, since string, limit int) (out []DigestSession, more int, err error) {
	more, err = digestRows(ctx, tx, "sessions", ` SELECT id, title, target_id, COALESCE(agent_state, ''), finished_at IS NOT NULL,
			finish_summary, `+sessionActivity+` AS act
		FROM terminal_sessions
		WHERE target_id IN (SELECT id FROM own) AND `+db.NotDeletingSQL+` AND `+sessionActivity+` >= ?2
		ORDER BY `+sessionActivityFull+` DESC, id DESC`, goalID, since, limit, func(r *sql.Rows) error {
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

// digestPRs lists the pull requests of the goal's targets that merged since.
// The target's pr value keys the workbench_pr_states row (db.PRCacheRef) of
// the target's own folder (the home folder when it has none): two folders may
// both have a PR of one number. The cache is the only place a PR's own change
// is stamped, so an edit of the target alone does not make its PR news.
func digestPRs(ctx context.Context, tx *sql.Tx, goalID int64, since string, limit int) (out []DigestPR, more int, err error) {
	if out, err = goalMergedPRs(ctx, tx, goalID, since); err != nil {
		return nil, 0, err
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].MergedAt.After(out[j].MergedAt) })
	if len(out) > limit {
		more, out = len(out)-limit, out[:limit]
	}
	return out, more, nil
}

// goalMergedPRs is every PR digestPRs has to choose from, by target id; since
// "" is all that ever merged.
func goalMergedPRs(ctx context.Context, tx *sql.Tx, goalID int64, since string) (out []DigestPR, err error) {
	targets, err := goalPRTargets(ctx, tx, goalID)
	if err != nil || len(targets) == 0 {
		return nil, err
	}
	workbench := targets[0].project
	home, err := db.HomeFolderIDOn(ctx, tx, workbench)
	if err != nil {
		return nil, fmt.Errorf("reading the digest's PRs: %w", err)
	}
	merged, err := mergedSince(ctx, tx, workbench, since)
	if err != nil {
		return nil, err
	}
	for _, t := range targets {
		folder := t.folder
		if folder == 0 {
			folder = home
		}
		ref, _ := db.PRCacheRef(t.pr.PR)
		if m, ok := merged[mergeKey{folder, ref}]; ok {
			t.pr.State, t.pr.MergedAt = m.state, m.at
			out = append(out, t.pr)
		}
	}
	return out, nil
}

type mergeKey struct {
	folder int64
	ref    string
}

type prMerge struct {
	state string
	at    time.Time
}

// mergedSince is the PR cache rows of workbench that merged at or after
// since, by folder and ref.
func mergedSince(ctx context.Context, tx *sql.Tx, workbench int64, since string) (map[mergeKey]prMerge, error) {
	rows, err := tx.QueryContext(ctx, `SELECT workbench_folder_id, ref, state, substr(merged_at, 1, 19) FROM workbench_pr_states
		WHERE project_id = ? AND merged_at != '' AND substr(merged_at, 1, 19) >= ?`, workbench, since)
	if err != nil {
		return nil, fmt.Errorf("reading the digest's PRs: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := map[mergeKey]prMerge{}
	for rows.Next() {
		var k mergeKey
		var m prMerge
		var at string
		if err := rows.Scan(&k.folder, &k.ref, &m.state, &at); err != nil {
			return nil, fmt.Errorf("reading the digest's PRs: %w", err)
		}
		m.at = parseStamp(at)
		out[k] = m
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reading the digest's PRs: %w", err)
	}
	return out, nil
}

// prTarget is a goal target with a pr value, and where its repository is.
type prTarget struct {
	pr      DigestPR
	project int64
	folder  int64 // 0 = the home folder
}

// goalPRTargets reads the goal's targets that carry a pr value.
func goalPRTargets(ctx context.Context, tx *sql.Tx, goalID int64) ([]prTarget, error) {
	rows, err := tx.QueryContext(ctx, db.WatchmanGoalOwnCTE+` SELECT id, text, pr, status, project_id, COALESCE(workbench_folder_id, 0) FROM targets
		WHERE id IN (SELECT id FROM own) AND pr != '' AND project_id IS NOT NULL ORDER BY id`, goalID)
	if err != nil {
		return nil, fmt.Errorf("reading the digest's PRs: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var all []prTarget
	for rows.Next() {
		var x prTarget
		if err := rows.Scan(&x.pr.TargetID, &x.pr.Text, &x.pr.PR, &x.pr.Status, &x.project, &x.folder); err != nil {
			return nil, fmt.Errorf("reading the digest's PRs: %w", err)
		}
		all = append(all, x)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reading the digest's PRs: %w", err)
	}
	return all, nil
}

// digestAsks lists the goal's open asks and those asked or answered since,
// the asks answered since first: the answer that brought an early check-in
// forward (#3048) is in its digest whatever opened after it.
func digestAsks(ctx context.Context, tx *sql.Tx, goalID int64, since string, limit int) (out []DigestAsk, more int, err error) {
	more, err = digestRows(ctx, tx, "asks", ` , `+sessCTE+` SELECT id, title, status, COALESCE(target_id, 0), COALESCE(session_id, 0), kind, payload, answer FROM owner_asks
		WHERE (target_id IN (SELECT id FROM own) OR (target_id IS NULL AND session_id IN (SELECT id FROM sess))) AND status != 'withdrawn'
			AND (status = 'open' OR substr(created_at, 1, 19) >= ?2 OR substr(answered_at, 1, 19) >= ?2)
		ORDER BY substr(answered_at, 1, 19) >= ?2 DESC, COALESCE(NULLIF(answered_at, ''), created_at) DESC, id DESC`, goalID, since, limit, func(r *sql.Rows) error {
		var x DigestAsk
		var kind, payload, answer string
		if err := r.Scan(&x.ID, &x.Title, &x.Status, &x.TargetID, &x.SessionID, &kind, &payload, &answer); err != nil {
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

// watchmanChoiceLineSQL is a watchman_items row's line in a check-in's
// Decisions section, and watchmanChoiceShownSQL picks the rows that have one:
// the choices Watchman made on the items of the goal's targets (own,
// db.WatchmanGoalOwnCTE) and sessions (sess, sessCTE).
const (
	watchmanChoiceLineSQL  = `'watchman: ' || COALESCE(NULLIF(question, ''), kind) || ' → ' || choice`
	watchmanChoiceShownSQL = `(target_id IN (SELECT id FROM own) OR (target_id IS NULL AND session_id IN (SELECT id FROM sess))) AND ` +
		db.WatchmanTwinDecisionSQL + ` AND choice != ''`
)

// digestDecisions lists the decision lines written since: the session
// decisions on the goal's targets and sessions, and the choices Watchman made
// on their items.
func digestDecisions(ctx context.Context, tx *sql.Tx, goalID int64, since string, limit int) (out []string, more int, err error) {
	more, err = digestRows(ctx, tx, "decisions", ` , `+sessCTE+` SELECT line FROM (
			SELECT decided_by || ': ' || decision AS line, created_at AS at, id
			FROM session_decisions
			WHERE (target_id IN (SELECT id FROM own) OR (target_id IS NULL AND session_id IN (SELECT id FROM sess))) AND substr(created_at, 1, 19) >= ?2
			UNION ALL
			SELECT `+watchmanChoiceLineSQL+`, decided_at, 1000000000 + id
			FROM watchman_items
			WHERE `+watchmanChoiceShownSQL+`
				AND substr(decided_at, 1, 19) >= ?2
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
		lines = append(lines, fmt.Sprintf("%s %s: target #%d %s (%s)", oneLine(p.PR), orDash(p.State), p.TargetID, oneLine(p.Text), p.Status))
	}
	section("PRs:", lines, c.MorePRs)
	lines = nil
	for _, a := range c.Asks {
		where := fmt.Sprintf("target #%d", a.TargetID)
		if a.TargetID == 0 {
			where = fmt.Sprintf("session #%d", a.SessionID)
		}
		l := fmt.Sprintf("#%d %s (%s, %s)", a.ID, oneLine(a.Title), a.Status, where)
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
