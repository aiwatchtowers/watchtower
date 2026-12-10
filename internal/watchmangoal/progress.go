package watchmangoal

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"watchtower/internal/agentkind"
	"watchtower/internal/db"
	"watchtower/internal/sessionreport"
	"watchtower/internal/textutil"
)

const (
	maxTimeline     = 50
	maxTimelineText = 200 // runes of a title, a question or a choice
)

// TaskProgress is one task of the plan: a leaf under the session's target.
type TaskProgress struct {
	TargetID int64  `json:"target_id"`
	Title    string `json:"title"`
	Stage    string `json:"stage"` // plan|code|review|merged
	// Blocked marks a blocked task; Stage is then the last one it was in.
	Blocked bool `json:"blocked"`
	// SnoozedUntil is nil unless the task is snoozed until a readable time.
	SnoozedUntil *time.Time `json:"snoozed_until,omitempty"`
	// Now is the session report's line for the task, "" when it has none.
	Now string `json:"now"`
	// SinceChange is the time since the last status change, 0 when unknown.
	SinceChange time.Duration `json:"since_change_ns"`
	// SessionID is the live agent session bound to the task, 0 without one.
	SessionID int64   `json:"session_id"`
	Rounds    []Round `json:"rounds"`
}

// Round is a span in in_review; End is zero while it runs. SentBack: it went
// back to in_progress.
type Round struct {
	Start    time.Time `json:"start"`
	End      time.Time `json:"end,omitzero"`
	SentBack bool      `json:"sent_back"`
}

// TimelineEvent is one thing that happened today. Kind is status, criterion,
// watchman or merge; Ref is target:N, criterion:N or item:N.
type TimelineEvent struct {
	At   time.Time `json:"at"`
	Kind string    `json:"kind"`
	Text string    `json:"text"`
	Ref  string    `json:"ref"`
}

// Progress is how far a session's target is (spec
// 2026-12-09-watchman-mode-design §6). TargetID is 0 for a session without a
// target. Dismissed targets and what is under them are in no part of it.
type Progress struct {
	TargetID    int64           `json:"target_id"`
	Met         int             `json:"met"`
	Total       int             `json:"total"`
	Merged      int             `json:"merged"`
	Tasks       int             `json:"tasks"`
	Running     int             `json:"running"`      // live agent sessions: this one and the subtree's
	RoundsToday int             `json:"rounds_today"` // review rounds that started today
	Decisions   int             `json:"decisions"`    // counted as the journal does, every day
	Corrections int             `json:"corrections"`
	Items       []TaskProgress  `json:"items"`
	Timeline    []TimelineEvent `json:"timeline"`
}

// stages maps a status to its stage; blocked has none of its own.
var stages = map[string]string{"todo": "plan", "snoozed": "plan", "in_progress": "code", "in_review": "review", "done": "merged"}

var statusLabels = map[string]string{"todo": "Plan", "snoozed": "Snoozed", "in_progress": "Code", "in_review": "Review",
	"done": "Merged", "blocked": "Blocked", "dismissed": "Dismissed"}

// LoadProgress reads the progress of session sessionID of workbench
// workbenchID; "today" is now's day in now's location. It writes nothing. A
// session that is not there is db.ErrTerminalSessionNotFound.
func LoadProgress(ctx context.Context, d *db.DB, workbenchID, sessionID int64, now time.Time) (Progress, error) {
	// Before the snapshot, not inside it: the report reads through d, and a
	// handle with one connection would wait for its own transaction.
	items, err := reportNow(ctx, d, workbenchID, sessionID)
	if err != nil {
		return Progress{}, err
	}
	return loadSnapshot(ctx, d, workbenchID, sessionID, items, now)
}

// reportNow is the session report's Now by target; it covers the whole
// subtree, so no task's session needs a report of its own.
func reportNow(ctx context.Context, d *db.DB, workbenchID, sessionID int64) (map[int64]sessionreport.NowItem, error) {
	r, err := sessionreport.Build(ctx, d, workbenchID, sessionID, sessionreport.Options{})
	if err != nil {
		return nil, fmt.Errorf("reading the report of session %d: %w", sessionID, err)
	}
	out := make(map[int64]sessionreport.NowItem, len(r.Now))
	for _, it := range r.Now {
		out[it.ID] = it
	}
	return out, nil
}

// snapshot is one read transaction and what its queries share.
type snapshot struct {
	tx                       *sql.Tx
	workbench, session, root int64
	now, dayStart, dayEnd    time.Time
}

func loadSnapshot(ctx context.Context, d *db.DB, workbenchID, sessionID int64, report map[int64]sessionreport.NowItem, now time.Time) (Progress, error) {
	tx, err := d.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return Progress{}, err
	}
	defer func() { _ = tx.Rollback() }()
	y, m, day := now.Date()
	s := snapshot{tx: tx, workbench: workbenchID, session: sessionID, now: now,
		dayStart: time.Date(y, m, day, 0, 0, 0, 0, now.Location()), dayEnd: time.Date(y, m, day+1, 0, 0, 0, 0, now.Location())}
	err = tx.QueryRowContext(ctx, `SELECT COALESCE(target_id, 0) FROM terminal_sessions WHERE id = ? AND project_id = ?`,
		sessionID, workbenchID).Scan(&s.root)
	if errors.Is(err, sql.ErrNoRows) {
		return Progress{}, db.ErrTerminalSessionNotFound
	}
	if err != nil {
		return Progress{}, fmt.Errorf("reading session %d: %w", sessionID, err)
	}
	p := Progress{TargetID: s.root, Items: []TaskProgress{}, Timeline: []TimelineEvent{}}
	for _, read := range []struct {
		what string
		run  func(context.Context, *Progress) error
	}{
		{"tasks", func(ctx context.Context, p *Progress) error { return s.tasks(ctx, p, report) }},
		{"status history", s.history},
		{"sessions", s.sessions},
		{"criteria", s.criteria},
		{"Watchman items", s.items},
	} {
		if err := read.run(ctx, &p); err != nil {
			return Progress{}, fmt.Errorf("reading the %s of session %d's progress: %w", read.what, sessionID, err)
		}
	}
	slices.SortStableFunc(p.Timeline, func(a, b TimelineEvent) int { return b.At.Compare(a.At) })
	p.Timeline = p.Timeline[:min(len(p.Timeline), maxTimeline)]
	return p, nil
}

// subtree is the session's target (?1) and the targets under it, without the
// dismissed ones and what is under those.
const subtree = `WITH RECURSIVE sub(id) AS (
	SELECT id FROM targets WHERE id = ?1
	UNION
	SELECT t.id FROM targets t JOIN sub ON t.parent_id = sub.id WHERE t.status <> 'dismissed'
) `

// isTask picks the tasks among sub's targets t: the leaves below the root, as
// the session report counts them. A parent's status is derived from its
// children and never enters review.
const isTask = `t.id <> ?1 AND NOT EXISTS (SELECT 1 FROM targets c WHERE c.parent_id = t.id)`

func (s snapshot) tasks(ctx context.Context, p *Progress, report map[int64]sessionreport.NowItem) error {
	rows, err := s.tx.QueryContext(ctx, subtree+`SELECT t.id, t.text, t.status, t.snooze_until
		FROM sub JOIN targets t ON t.id = sub.id WHERE `+isTask+` ORDER BY t.id`, s.root)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var status, snooze string
		it := TaskProgress{Rounds: []Round{}}
		if err := rows.Scan(&it.TargetID, &it.Title, &status, &snooze); err != nil {
			return err
		}
		it.Blocked = status == "blocked"
		it.Stage = cmp.Or(stages[status], "plan") // history gives a blocked task its last one
		if status == "snoozed" {
			it.SnoozedUntil = snoozedUntil(snooze, s.now.Location())
		}
		// The report is older than the snapshot: a line about another status
		// is not the task's now.
		if r, ok := report[it.TargetID]; ok && r.Status == status {
			it.Now = r.Text
		}
		if it.Stage == "merged" {
			p.Merged++
		}
		p.Items = append(p.Items, it)
	}
	p.Tasks = len(p.Items)
	return rows.Err()
}

// snoozedUntil reads targets.snooze_until, which holds what its writer
// typed; nil when that is no time.
func snoozedUntil(v string, loc *time.Location) *time.Time {
	for _, layout := range []string{time.DateOnly, "2006-01-02T15:04", time.RFC3339} {
		if t, err := time.ParseInLocation(layout, v, loc); err == nil {
			return &t
		}
	}
	return nil
}

// history adds the stage of blocked tasks, the review rounds, the time since
// the last change and today's status events.
func (s snapshot) history(ctx context.Context, p *Progress) error {
	byID := make(map[int64]*TaskProgress, len(p.Items))
	for i := range p.Items {
		byID[p.Items[i].TargetID] = &p.Items[i]
	}
	rows, err := s.tx.QueryContext(ctx, subtree+`SELECT h.target_id, COALESCE(h.from_status, ''), h.to_status, h.changed_at
		FROM sub JOIN targets t ON t.id = sub.id JOIN target_status_history h ON h.target_id = t.id
		WHERE `+isTask+` ORDER BY h.id`, s.root)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var id int64
		var from, to, changed string
		if err := rows.Scan(&id, &from, &to, &changed); err != nil {
			return err
		}
		at, err := time.Parse(time.RFC3339, changed)
		if err != nil {
			return err
		}
		it := byID[id]
		if it.Blocked && stages[to] != "" {
			it.Stage = stages[to]
		}
		it.SinceChange = max(0, s.now.Sub(at))
		if n := len(it.Rounds); n > 0 && it.Rounds[n-1].End.IsZero() {
			it.Rounds[n-1].End, it.Rounds[n-1].SentBack = at, to == "in_progress"
		}
		today := !at.Before(s.dayStart) && at.Before(s.dayEnd)
		if to == "in_review" {
			it.Rounds = append(it.Rounds, Round{Start: at})
			if today {
				p.RoundsToday++
			}
		}
		if today {
			move := statusLabels[to]
			if from != "" {
				move = statusLabels[from] + " → " + move
			}
			p.Timeline = append(p.Timeline, TimelineEvent{At: at, Kind: "status", Text: line(it.Title) + ": " + move,
				Ref: fmt.Sprintf("target:%d", id)})
		}
	}
	// Newest first, so events of one second keep that order in the sort.
	slices.Reverse(p.Timeline)
	return rows.Err()
}

// sessions counts the live agent sessions and gives each task its newest.
func (s snapshot) sessions(ctx context.Context, p *Progress) error {
	rows, err := s.tx.QueryContext(ctx, subtree+`SELECT COALESCE(target_id, 0), id FROM terminal_sessions
		WHERE project_id = ?2 AND (id = ?3 OR target_id IN (SELECT id FROM sub))
		  AND finished_at IS NULL AND `+db.NotDeletingSQL+` AND kind IN `+agentkind.SQLKinds()+` ORDER BY id`,
		s.root, s.workbench, s.session)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	live := map[int64]int64{}
	for rows.Next() {
		var target, id int64
		if err := rows.Scan(&target, &id); err != nil {
			return err
		}
		live[target] = id
		p.Running++
	}
	for i := range p.Items {
		p.Items[i].SessionID = live[p.Items[i].TargetID]
	}
	return rows.Err()
}

// criteria adds the goal's counters and today's criterion events.
func (s snapshot) criteria(ctx context.Context, p *Progress) error {
	if err := s.tx.QueryRowContext(ctx, `SELECT COUNT(*), COALESCE(SUM(verdict = 'met'), 0) FROM watchman_criteria WHERE target_id = ?`,
		s.root).Scan(&p.Total, &p.Met); err != nil {
		return err
	}
	// The events outlive a criterion the owner removed.
	return s.events(ctx, p, `SELECT e.criterion_id, e.at AS happened, 'criterion', COALESCE(c.text, 'Removed criterion'), e.verdict, ''
		FROM watchman_criterion_events e LEFT JOIN watchman_criteria c ON c.id = e.criterion_id
		WHERE e.target_id = ?1 AND `+isToday+` ORDER BY happened DESC, e.id DESC LIMIT ?6`,
		func(ev *TimelineEvent, id int64, text, verdict, _ string) {
			ev.Text, ev.Ref = line(text)+": "+strings.ReplaceAll(verdict, "_", " "), fmt.Sprintf("criterion:%d", id)
		})
}

// ofSessions picks the watchman items of the session (?3), of the subtree's
// sessions, finished ones too, and of its targets (an autofinish item may
// have no session); ?2 is the workbench.
const ofSessions = `workbench_id = ?2 AND (session_id = ?3 OR target_id IN (SELECT id FROM sub)
	OR session_id IN (SELECT id FROM terminal_sessions WHERE project_id = ?2 AND target_id IN (SELECT id FROM sub)))`

// decision is the journal's rule (db.WatchmanJournalSummaryTx) for an item
// the twin decided.
const decision = `state = 'done' AND kind <> 'check' AND outcome NOT IN ('owner_first', 'superseded')
	AND NOT (outcome IN ('parked', 'handed') AND owner_done_at IS NOT NULL) AND NOT (` + db.WatchmanWaitingClause + `)`

// items adds the decision counters and today's finished Watchman items.
func (s snapshot) items(ctx context.Context, p *Progress) error {
	if err := s.tx.QueryRowContext(ctx, subtree+`SELECT COALESCE(SUM(`+decision+`), 0), COALESCE(SUM(feedback = 'corrected'), 0)
		FROM watchman_items WHERE `+ofSessions, s.root, s.workbench, s.session).Scan(&p.Decisions, &p.Corrections); err != nil {
		return err
	}
	return s.events(ctx, p, subtree+`SELECT id, COALESCE(decided_at, created_at) AS happened,
		CASE outcome WHEN 'merged' THEN 'merge' ELSE 'watchman' END, COALESCE(NULLIF(question, ''), kind), choice, outcome
		FROM watchman_items WHERE state = 'done' AND `+isToday+` AND `+ofSessions+` ORDER BY happened DESC, id DESC LIMIT ?6`,
		func(ev *TimelineEvent, id int64, question, choice, outcome string) {
			ev.Ref = fmt.Sprintf("item:%d", id)
			switch {
			case ev.Kind == "merge":
				ev.Text = "Merged " + line(cmp.Or(choice, question))
			case choice != "" && (outcome == "answered" || outcome == "approved" || outcome == "changes"):
				ev.Text = line(question) + " → " + line(choice)
			default:
				ev.Text = line(question) + " (" + strings.ReplaceAll(outcome, "_", " ") + ")"
			}
		})
}

// isToday holds for a row that happened within [?4, ?5). Some writers store
// fractions of a second, so whole seconds are compared.
const isToday = `substr(happened, 1, 19) >= ?4 AND substr(happened, 1, 19) < ?5`

// events appends the rows of query (id, happened, kind and three texts) to
// the timeline; fill sets an event's Text and Ref. query reads the same
// parameters as ofSessions and isToday, and ?6, the limit.
func (s snapshot) events(ctx context.Context, p *Progress, query string, fill func(ev *TimelineEvent, id int64, a, b, c string)) error {
	const seconds = "2006-01-02T15:04:05"
	rows, err := s.tx.QueryContext(ctx, query, s.root, s.workbench, s.session,
		s.dayStart.UTC().Format(seconds), s.dayEnd.UTC().Format(seconds), maxTimeline)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var id int64
		var at, a, b, c string
		var ev TimelineEvent
		if err := rows.Scan(&id, &at, &ev.Kind, &a, &b, &c); err != nil {
			return err
		}
		if ev.At, err = time.Parse(time.RFC3339, at); err != nil {
			return err
		}
		fill(&ev, id, a, b, c)
		p.Timeline = append(p.Timeline, ev)
	}
	return rows.Err()
}

// line is the first line of s, cut to what a timeline row shows.
func line(s string) string {
	s, _, _ = strings.Cut(strings.TrimSpace(s), "\n")
	return textutil.Truncate(s, maxTimelineText, "…")
}
