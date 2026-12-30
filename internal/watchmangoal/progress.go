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
	"watchtower/internal/textutil"
	"watchtower/internal/watchmanblock"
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
	// Blocked marks a blocked task (db.TargetHeldSQL: its status, or its step
	// where the board has no Blocked); Stage is then the last one it was in.
	Blocked bool `json:"blocked"`
	// Block is what holds a blocked task. It can hold a stopped command, so
	// the phone's slice does not carry it.
	Block *watchmanblock.Block `json:"block,omitempty"`
	// SnoozedUntil is nil unless the task is snoozed until a readable time.
	SnoozedUntil *time.Time `json:"snoozed_until,omitempty"`
	// Now is what the task's agent does at the moment, "" unless it works or
	// has a call open.
	Now string `json:"now"`
	// NowSince is when the open tool call in Now started, zero without one.
	NowSince time.Time `json:"now_since,omitzero"`
	// Stalled is that Watchman parked a stall of the task's session and it does
	// not work now: the parked row outlives the stall, so a working state or an
	// open call wins over it. A long call is work.
	Stalled bool `json:"stalled,omitempty"`
	// LongCall is that a card asked the owner whether to restart the session
	// for the call in Now.
	LongCall bool `json:"long_call,omitempty"`
	mark     stallMark
	// SinceChange is the time since the last status change, 0 when unknown.
	SinceChange time.Duration `json:"since_change_ns"`
	// SessionID is the task's live agent session that was active last, 0
	// without one.
	SessionID int64 `json:"session_id"`
	// Line is the line Watchman sent to one of the task's sessions that did
	// not arrive, nil without one (progress_lines.go).
	Line   *LineState `json:"line,omitempty"`
	Rounds []Round    `json:"rounds"`
	// Serves is the ids of the goal's criteria the task serves, in the goal's
	// order (progress_changes.go).
	Serves  []int64     `json:"serves,omitempty"`
	Changes TaskChanges `json:"changes"`
	// StalledSince is when the agent of a stalled task stopped; RestartedAt is
	// when its session was started in place of one that had stalled. Zero on a
	// task that is not stalled and where nothing readable is recorded; a
	// restart that failed left the old session, which has none.
	StalledSince time.Time `json:"stalled_since,omitzero"`
	RestartedAt  time.Time `json:"restarted_at,omitzero"`
}

// Round is a span in in_review; End is zero while it runs. SentBack: it went
// straight back to in_progress; a block ends a round without sending it back.
type Round struct {
	Start    time.Time `json:"start"`
	End      time.Time `json:"end,omitzero"`
	SentBack bool      `json:"sent_back"`
}

// TimelineEvent is one thing that happened today. Kind is status, criterion,
// watchman or merge; Ref is target:N, criterion:N or item:N, "" for a decision
// the owner stated in the Watchman chat.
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
	Decisions   int             `json:"decisions"`    // as the journal counts them, without the owner's merges, and the owner's own in the chat; every day
	Corrections int             `json:"corrections"`
	Items       []TaskProgress  `json:"items"`
	Timeline    []TimelineEvent `json:"timeline"`
	// RootSessionID is the live agent session on the target itself that was
	// active last (where TargetID is 0, the session asked about), 0 without
	// one. It is no task: Items, Tasks and the totals leave it out.
	RootSessionID int64 `json:"root_session_id"`
	// Block is what holds the target itself, when it is blocked and has no
	// tasks. Like a task's, it does not go to the phone.
	Block *watchmanblock.Block `json:"block,omitempty"`
	// RootNow is what that session's agent does at the moment, "" unless it
	// works.
	RootNow string `json:"root_now"`
	// Criteria is one entry per criterion, in the goal's order.
	Criteria []CriterionProgress `json:"criteria"`
	// HeldByRewrite: the judge's last run found the plan finished (by the
	// merge mode: with auto-merge off a reviewed PR is enough), no run is due,
	// and every criterion is met but the ones nothing can settle, so only a
	// new text for them lets the goal be reached.
	HeldByRewrite bool `json:"held_by_rewrite"`
	// Elsewhere are the tasks its sessions work on under another target.
	Elsewhere []ElsewhereTarget `json:"elsewhere"`
	// RootLine is the line Watchman sent to a session on the target itself that
	// did not arrive, nil without one.
	RootLine *LineState `json:"root_line,omitempty"`
}

// stages maps a status to its stage; blocked has none of its own.
var stages = map[string]string{"todo": "plan", "snoozed": "plan", "in_progress": "code", "in_review": "review", "done": "merged"}

var statusLabels = map[string]string{"todo": "Plan", "snoozed": "Snoozed", "in_progress": "Code", "in_review": "Review",
	"done": "Merged", "blocked": "Blocked", "dismissed": "Dismissed"}

// Activity is what an agent does now: its open tool call, else the last one
// its turn completed; before the first, Text and Tool are "thinking".
type Activity struct {
	// Text is the call's summary and can be a raw shell command, so no reader
	// is given it: a prompt takes forPrompt, anything else Redacted.
	Text string
	// Tool is the tool's name. Detail is what the call is about, uncut and
	// never a shell command, or "". A prompt gets only these (forPrompt).
	Tool, Detail string
	// Last marks a completed call: Tool is its name, Detail is empty, Text
	// can be a raw shell command.
	Last bool
	// Since is when the open tool call started, zero without one; CallID is its
	// id in the agent's log, "" when that names none.
	Since  time.Time
	CallID string
	// Others are the calls open beside that one: an agent may run several at
	// once, and those of one reply share their start.
	Others []OpenCall
	// TurnAt is, while its turn runs with no call open, the turn's last sign:
	// its start or the end of its last call. Zero in any other case.
	TurnAt time.Time
	// Known is that the agent's log was read: with a zero Since, no call is
	// open. Without it nobody may say that a call ended.
	Known bool
}

// ActivityFunc is what the agent of a session does at the moment, zero when
// that is nothing or cannot be read. What it reads is the agent's log, which
// does not know that the agent died: a reader of the progress passes OfRuns.
type ActivityFunc func(ctx context.Context, sessionID int64) Activity

// LoadProgress reads the progress of session sessionID of workbench
// workbenchID; "today" is now's day in now's location. activity fills Now of
// the tasks whose agent works; nil leaves every Now empty. It writes nothing.
// A session that is not there or is being deleted is
// db.ErrTerminalSessionNotFound.
func LoadProgress(ctx context.Context, d *db.DB, workbenchID, sessionID int64, now time.Time, activity ActivityFunc) (Progress, error) {
	return load(ctx, d, now, activity, func(tx *sql.Tx) (ProgressKey, error) {
		key := ProgressKey{Workbench: workbenchID, Session: sessionID}
		err := tx.QueryRowContext(ctx, `SELECT COALESCE(target_id, 0) FROM terminal_sessions WHERE id = ? AND project_id = ? AND `+db.NotDeletingSQL,
			sessionID, workbenchID).Scan(&key.Target)
		if errors.Is(err, sql.ErrNoRows) {
			return key, db.ErrTerminalSessionNotFound
		}
		if err != nil {
			return key, fmt.Errorf("reading session %d: %w", sessionID, err)
		}
		return key, nil
	})
}

// ProgressKey names a progress that sessions share: the one of Target on
// Workbench, with Session 0; or a session's own, with Target 0.
type ProgressKey struct{ Workbench, Target, Session int64 }

// LoadProgressOf is LoadProgress by key. For a session on a target of its
// workbench both give the same.
func LoadProgressOf(ctx context.Context, d *db.DB, key ProgressKey, now time.Time, activity ActivityFunc) (Progress, error) {
	return load(ctx, d, now, activity, func(*sql.Tx) (ProgressKey, error) { return key, nil })
}

// LoadProgressUnder is LoadProgressOf for the goal session sessionID sees on
// target: its own target or an ancestor of it on the workbench. In the same
// read it refuses a session that is gone (db.ErrTerminalSessionNotFound) and a
// target that is neither.
func LoadProgressUnder(ctx context.Context, d *db.DB, workbenchID, sessionID, target int64, now time.Time, activity ActivityFunc) (Progress, error) {
	return load(ctx, d, now, activity, func(tx *sql.Tx) (ProgressKey, error) {
		key := ProgressKey{Workbench: workbenchID, Target: target, Session: sessionID}
		var covered bool
		err := tx.QueryRowContext(ctx, `WITH RECURSIVE up(id) AS (
			SELECT target_id FROM terminal_sessions WHERE id = ?1 AND project_id = ?2 AND `+db.NotDeletingSQL+`
			UNION
			SELECT t.parent_id FROM targets t JOIN up ON t.id = up.id WHERE t.parent_id IS NOT NULL AND +t.project_id = ?2
		)
		SELECT EXISTS (SELECT 1 FROM up JOIN targets t ON t.id = up.id WHERE up.id = ?3 AND t.project_id = ?2)
		FROM terminal_sessions WHERE id = ?1 AND project_id = ?2 AND `+db.NotDeletingSQL,
			sessionID, workbenchID, target).Scan(&covered)
		if errors.Is(err, sql.ErrNoRows) {
			return key, db.ErrTerminalSessionNotFound
		}
		if err != nil {
			return key, fmt.Errorf("reading session %d: %w", sessionID, err)
		}
		if !covered {
			return key, fmt.Errorf("target %d is not the target of session %d or one above it on workbench %d", target, sessionID, workbenchID)
		}
		return key, nil
	})
}

func load(ctx context.Context, d *db.DB, now time.Time, activity ActivityFunc, resolve func(*sql.Tx) (ProgressKey, error)) (Progress, error) {
	p, working, err := loadSnapshot(ctx, d, now, resolve)
	p.Timeline = p.Timeline[:min(len(p.Timeline), maxTimeline)]
	if err != nil || activity == nil {
		return p, err
	}
	// After the snapshot, not inside it: activity reads files, and d too,
	// where a handle with one connection would wait for its own transaction.
	for i := range p.Items {
		it := &p.Items[i]
		if !working[it.SessionID] && !it.Stalled {
			continue
		}
		// A parked session with no call open is stalled, and does nothing now.
		if a := activity(ctx, it.SessionID); working[it.SessionID] || !a.Since.IsZero() {
			it.Now, it.NowSince, it.LongCall, it.Stalled = line(a.Text), a.Since, it.mark.longCall(a), false
			it.StalledSince, it.RestartedAt = time.Time{}, time.Time{}
		}
	}
	if working[p.RootSessionID] {
		p.RootNow = line(activity(ctx, p.RootSessionID).Text)
	}
	return p, nil
}

// snapshot is one read transaction and what its queries share.
type snapshot struct {
	tx                       *sql.Tx
	workbench, session, root int64
	working                  map[int64]bool
	refs                     map[int64]taskRef // by task, from tasks
	// done is when each merged task was merged, zero when unknown; from tasks
	// and history.
	done                  map[int64]time.Time
	now, dayStart, dayEnd time.Time
}

// loadSnapshot reads the progress without Now, and the live sessions whose
// agent works.
func loadSnapshot(ctx context.Context, d *db.DB, now time.Time, resolve func(*sql.Tx) (ProgressKey, error)) (p Progress, working map[int64]bool, err error) {
	tx, err := d.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return Progress{}, nil, err
	}
	defer func() { _ = tx.Rollback() }()
	key, err := resolve(tx)
	if err != nil {
		return Progress{}, nil, err
	}
	p, working, err = readProgress(ctx, tx, key.Workbench, key.Target, key.Session, now)
	if err != nil {
		return Progress{}, nil, fmt.Errorf("reading the progress of target %d, session %d: %w", key.Target, key.Session, err)
	}
	return p, working, nil
}

// readProgress reads the progress of target root on workbench, with every
// session on it or under it. session (0 = none) counts too when it has no
// target, where root is 0. The timeline is the whole day's, newest first.
func readProgress(ctx context.Context, tx *sql.Tx, workbench, root, session int64, now time.Time) (p Progress, working map[int64]bool, err error) {
	dayStart, dayEnd := today(now)
	s := snapshot{tx: tx, workbench: workbench, session: session, root: root, working: map[int64]bool{}, refs: map[int64]taskRef{}, done: map[int64]time.Time{}, now: now,
		dayStart: dayStart, dayEnd: dayEnd}
	p = Progress{TargetID: root, Items: []TaskProgress{}, Timeline: []TimelineEvent{}, Criteria: []CriterionProgress{},
		Elsewhere: []ElsewhereTarget{}}
	for _, read := range []struct {
		what string
		run  func(context.Context, *Progress) error
	}{
		{"tasks", s.tasks},
		{"changes", s.changes},
		{"status history", s.history},
		{"sessions", s.sessions},
		{"stalls", s.stalls},
		{"lines", s.lines},
		{"criteria", s.criteria},
		{"Watchman items", s.items},
		{"owner decisions", s.ownerDecisions},
		{"blocks", s.blocks},
		{"tasks elsewhere", s.elsewhere},
	} {
		if err := read.run(ctx, &p); err != nil {
			return Progress{}, nil, fmt.Errorf("%s: %w", read.what, err)
		}
	}
	slices.SortStableFunc(p.Timeline, func(a, b TimelineEvent) int { return b.At.Compare(a.At) })
	return p, s.working, nil
}

// today is the day of now in its location, as [start, end).
func today(now time.Time) (start, end time.Time) {
	y, m, day := now.Date()
	return time.Date(y, m, day, 0, 0, 0, 0, now.Location()), time.Date(y, m, day+1, 0, 0, 0, 0, now.Location())
}

// subtree is the progress's target (?1) and the targets under it on its
// workbench (?2), without the dismissed ones and what is under those. The
// unary + here and in isTask keeps SQLite on the parent_id index: by
// project_id each step would read the whole board.
const subtree = `WITH RECURSIVE sub(id) AS (
	SELECT id FROM targets WHERE id = ?1 AND project_id = ?2
	UNION
	SELECT t.id FROM targets t JOIN sub ON t.parent_id = sub.id WHERE +t.project_id = ?2 AND t.status <> 'dismissed'
) `

// isTask picks the tasks among sub's targets t: the leaves below the root; a
// dismissed sub-target does not count. A parent's status is derived from its children and never enters review.
const isTask = `t.id <> ?1 AND NOT EXISTS (SELECT 1 FROM targets c WHERE c.parent_id = t.id AND +c.project_id = ?2
	AND c.status <> 'dismissed')`

//nolint:gosec // G202: every part is constant SQL of the code
var tasksSQL = subtree + `SELECT t.id, t.text, t.status, ` + db.TargetHeldSQL("t") + `, t.snooze_until, t.pr, t.branch, COALESCE(t.workbench_folder_id, 0)
	FROM sub JOIN targets t ON t.id = sub.id WHERE ` + isTask + ` ORDER BY t.id`

// historySQL is joined in this order (CROSS JOIN), not from a scan of every
// target's history.
const historySQL = subtree + `SELECT h.target_id, COALESCE(h.from_status, ''), h.to_status, h.changed_at
	FROM sub CROSS JOIN targets t ON t.id = sub.id CROSS JOIN target_status_history h ON h.target_id = t.id
	WHERE ` + isTask + ` ORDER BY h.id`

func (s snapshot) tasks(ctx context.Context, p *Progress) error {
	rows, err := s.tx.QueryContext(ctx, tasksSQL, s.root, s.workbench)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var status, snooze string
		var ref taskRef
		it := TaskProgress{Rounds: []Round{}}
		if err := rows.Scan(&it.TargetID, &it.Title, &status, &it.Blocked, &snooze, &ref.pr, &ref.branch, &ref.folder); err != nil {
			return err
		}
		s.refs[it.TargetID] = ref
		it.Stage = cmp.Or(stages[status], "plan") // history gives a blocked task its last one
		if status == "snoozed" {
			it.SnoozedUntil = snoozedUntil(snooze, s.now.Location())
		}
		if it.Stage == "merged" {
			p.Merged++
			s.done[it.TargetID] = time.Time{}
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
	rows, err := s.tx.QueryContext(ctx, historySQL, s.root, s.workbench)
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
		if _, done := s.done[id]; done && to == "done" {
			s.done[id] = at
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

// blocks adds what holds the blocked tasks, or the target itself while it has
// no tasks.
func (s snapshot) blocks(ctx context.Context, p *Progress) error {
	var held []int64
	for _, it := range p.Items {
		if it.Blocked {
			held = append(held, it.TargetID)
		}
	}
	if len(p.Items) == 0 && s.root != 0 {
		held = append(held, s.root)
	}
	blocks, err := watchmanblock.Load(ctx, s.tx, held, s.now)
	if err != nil {
		return err
	}
	for i := range p.Items {
		if b, ok := blocks[p.Items[i].TargetID]; ok {
			p.Items[i].Block = &b
		}
	}
	if b, ok := blocks[s.root]; ok {
		p.Block = &b
	}
	return nil
}

// sessions counts the live agent sessions, notes the working ones and gives
// each task the one that was active last (the last row of a target), a helper
// that inherited the target only when no other works on it, as sessionstart's
// latestTargetSession does.
func (s snapshot) sessions(ctx context.Context, p *Progress) error {
	rows, err := s.tx.QueryContext(ctx, subtree+`SELECT COALESCE(target_id, 0), id, COALESCE(agent_state, '') FROM terminal_sessions
		WHERE project_id = ?2 AND (id = ?3 OR target_id IN (SELECT id FROM sub))
		  AND finished_at IS NULL AND `+db.NotDeletingSQL+` AND kind IN `+agentkind.SQLKinds()+` ORDER BY target_inherited = 1 DESC, last_active_at, id`,
		s.root, s.workbench, s.session)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	live := map[int64]int64{}
	for rows.Next() {
		var target, id int64
		var state string
		if err := rows.Scan(&target, &id, &state); err != nil {
			return err
		}
		live[target] = id
		s.working[id] = state == "working"
		p.Running++
	}
	for i := range p.Items {
		p.Items[i].SessionID = live[p.Items[i].TargetID]
	}
	p.RootSessionID = live[s.root]
	return rows.Err()
}

// stalls says which tasks' sessions the stall watch gave up on and are not at
// work again, and keeps the calls the owner was asked about for load, which
// reads what runs now.
func (s snapshot) stalls(ctx context.Context, p *Progress) error {
	ids := make([]int64, 0, len(p.Items))
	for _, it := range p.Items {
		if it.SessionID != 0 {
			ids = append(ids, it.SessionID)
		}
	}
	marks, err := stallMarks(ctx, s.tx, ids)
	if err != nil {
		return err
	}
	for i := range p.Items {
		it := &p.Items[i]
		it.mark = marks[it.SessionID]
		if it.mark.stalled && !s.working[it.SessionID] {
			it.Stalled, it.StalledSince, it.RestartedAt = true, it.mark.since, it.mark.restarted
		}
	}
	return nil
}

// criteria adds the goal's counters, its criteria and today's criterion events.
func (s snapshot) criteria(ctx context.Context, p *Progress) error {
	if err := s.criterionProgress(ctx, p); err != nil {
		return err
	}
	// The events outlive a criterion the owner removed.
	return s.events(ctx, p, `SELECT e.criterion_id, e.at AS happened, 'criterion', COALESCE(c.text, 'Removed criterion'), e.verdict, ''
		FROM watchman_criterion_events e LEFT JOIN watchman_criteria c ON c.id = e.criterion_id
		WHERE e.target_id = ?1 AND `+isToday+` ORDER BY happened DESC, e.id DESC`,
		func(ev *TimelineEvent, id int64, text, verdict, _ string) {
			ev.Text, ev.Ref = line(text)+": "+strings.ReplaceAll(verdict, "_", " "), fmt.Sprintf("criterion:%d", id)
		})
}

// ofProgress picks the watchman items of the progress: an item that names a
// target by that target, whichever session it came from, and one without a
// target by its session: this one (?3) or one of the subtree's, finished ones
// too but none being deleted. A session without a target has all its own
// items. ?2 is the workbench.
const ofProgress = `workbench_id = ?2 AND CASE
	WHEN ?1 = 0 THEN session_id = ?3
	WHEN target_id IS NOT NULL THEN target_id IN (SELECT id FROM sub)
	ELSE session_id = ?3 OR session_id IN (SELECT id FROM terminal_sessions
		WHERE project_id = ?2 AND target_id IN (SELECT id FROM sub) AND ` + db.NotDeletingSQL + `) END`

// items adds the decision counters and today's finished Watchman items. A
// merge the owner made is an event but no decision.
func (s snapshot) items(ctx context.Context, p *Progress) error {
	if err := s.tx.QueryRowContext(ctx, subtree+`SELECT COALESCE(SUM(`+db.WatchmanDecidedClause+` AND NOT (`+db.WatchmanOwnerMergeClause+`)), 0),
		COALESCE(SUM(feedback = 'corrected'), 0)
		FROM watchman_items WHERE `+ofProgress, s.root, s.workbench, s.session).Scan(&p.Decisions, &p.Corrections); err != nil {
		return err
	}
	return s.events(ctx, p, subtree+`SELECT id, COALESCE(decided_at, created_at) AS happened,
		CASE WHEN kind = 'guard' THEN 'guard' WHEN outcome = 'merged' THEN 'merge' ELSE 'watchman' END, COALESCE(NULLIF(question, ''), kind),
		`+db.WatchmanShownChoiceSQL+`, outcome
		FROM watchman_items WHERE state = 'done' AND `+isToday+` AND `+ofProgress+` ORDER BY happened DESC, id DESC`,
		itemEvent)
}

// ofOwnerChat picks the decisions the owner stated in the Watchman chat of the
// progress's target or of one under it.
const ofOwnerChat = `workbench_id = ?2 AND target_id IN (SELECT id FROM sub) AND ` + db.OwnerChatDecisionSQL

// ownerDecisions counts the decisions the owner stated in the chat and adds
// today's.
func (s snapshot) ownerDecisions(ctx context.Context, p *Progress) error {
	var n int
	if err := s.tx.QueryRowContext(ctx, subtree+`SELECT COUNT(*) FROM session_decisions WHERE `+ofOwnerChat, s.root, s.workbench).Scan(&n); err != nil {
		return err
	}
	p.Decisions += n
	return s.events(ctx, p, subtree+`SELECT id, created_at AS happened, 'watchman', decision, '', '' FROM session_decisions
		WHERE `+ofOwnerChat+` AND `+isToday+` ORDER BY happened DESC, id DESC`,
		func(ev *TimelineEvent, _ int64, decision, _, _ string) { ev.Text = "You: " + line(decision) })
}

// itemEvent sets the Ref and Text of a finished Watchman item's event; Kind
// comes in as guard, merge or watchman, and a guard leaves as watchman. choice
// is the shown one (db.WatchmanShownChoiceSQL): a guard's title.
func itemEvent(ev *TimelineEvent, id int64, question, choice, outcome string) {
	ev.Ref = fmt.Sprintf("item:%d", id)
	if ev.Kind == "guard" {
		ev.Kind, question = "watchman", GuardText(question)
	}
	switch {
	case ev.Kind == "merge":
		ev.Text = "Merged " + line(cmp.Or(choice, question))
	case choice != "" && (outcome == "answered" || outcome == "approved" || outcome == "changes"):
		ev.Text = line(question) + " → " + line(choice)
	default:
		ev.Text = line(question) + " (" + strings.ReplaceAll(outcome, "_", " ") + ")"
	}
}

// GuardText is the limit and the tool of a guard item's question
// (db.GuardCallName); the command goes neither to the phone nor into a prompt.
func GuardText(question string) string {
	limit, tool := db.GuardCallName(question)
	switch {
	case limit == "":
		return "guard"
	case tool == "":
		return limit
	}
	return limit + " — " + tool
}

// isToday holds for a row that happened within [?4, ?5). Some writers store
// fractions of a second, so whole seconds are compared.
const isToday = `substr(happened, 1, 19) >= ?4 AND substr(happened, 1, 19) < ?5`

// dayStamp is how isToday's bounds are written.
const dayStamp = "2006-01-02T15:04:05"

// events appends the rows of query (id, happened, kind and three texts) to
// the timeline; fill sets an event's Text and Ref. query reads the same
// parameters as ofProgress and isToday.
func (s snapshot) events(ctx context.Context, p *Progress, query string, fill func(ev *TimelineEvent, id int64, a, b, c string)) error {
	rows, err := s.tx.QueryContext(ctx, query, s.root, s.workbench, s.session,
		s.dayStart.UTC().Format(dayStamp), s.dayEnd.UTC().Format(dayStamp))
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
