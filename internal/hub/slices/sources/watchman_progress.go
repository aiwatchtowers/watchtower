package sources

import (
	"context"
	"log"
	"slices"
	"time"

	"watchtower/internal/db"
	"watchtower/internal/hub/wire"
	"watchtower/internal/watchmangoal"
)

const (
	// watchmanTasksMax and watchmanRoundsMax cap the progress: merged tasks
	// leave first, the first ones before the others, and the oldest rounds.
	watchmanTasksMax  = 60
	watchmanRoundsMax = 10

	// progressReadEvery is how often a build reads the progress of a target
	// no session of which is armed.
	progressReadEvery = 30 * time.Second

	// The bounds of reading what the agents do: one read is a `git worktree
	// list` and a transcript's tail, and the slice is built on almost every
	// commit of the database.
	nowReadEvery   = 30 * time.Second // per session
	nowReadsMax    = 10               // per build
	nowReadsBudget = time.Second      // per build, all reads together
)

// watchmanProgress is watchmangoal.Progress for the phone. It holds times,
// never spans: an unchanged progress is the same bytes. Tasks is the whole
// count, also of what Items leaves out.
type watchmanProgress struct {
	TargetID    int64           `json:"target_id"`
	Met         int             `json:"met"`
	Total       int             `json:"total"`
	Merged      int             `json:"merged"`
	Tasks       int             `json:"tasks"`
	Running     int             `json:"running"`
	RoundsToday int             `json:"rounds_today"`
	Decisions   int             `json:"decisions"`
	Corrections int             `json:"corrections"`
	Items       []watchmanTask  `json:"items"`
	Timeline    []watchmanEvent `json:"timeline"`
	// Criteria is one per criterion of the goal, in its order.
	Criteria []watchmanCriterionProgress `json:"criteria"`
	// HeldByRewrite: only a criterion that needs a new text holds the goal.
	HeldByRewrite bool `json:"held_by_rewrite,omitempty"`
	// Elsewhere are the groups of tasks the goal's sessions work on under
	// another target; none of the counts has them.
	Elsewhere []watchmanElsewhere `json:"elsewhere"`
	// RootLine is a line to the goal's own agent that did not arrive; absent =
	// none.
	RootLine *watchmanLine `json:"root_line,omitempty"`
}

// watchmanCriterionProgress is watchmangoal.CriterionProgress.
type watchmanCriterionProgress struct {
	ID               int64   `json:"id"`
	Tasks            int     `json:"tasks"` // 0 = none named
	Merged           int     `json:"merged"`
	WaitsFor         []int64 `json:"waits_for"` // its tasks not merged
	Uncheckable      bool    `json:"uncheckable,omitempty"`
	JudgedAfterMerge bool    `json:"judged_after_merge,omitempty"`
	// WaitsForNumbers is the Number of each task in WaitsFor, also of one that
	// Items leaves out.
	WaitsForNumbers []int `json:"waits_for_numbers"`
}

type watchmanElsewhere struct {
	TargetID   int64  `json:"target_id"`
	Title      string `json:"title"`
	OpenLeaves int    `json:"open_leaves"`
	Clean      bool   `json:"clean"`
}

type watchmanTask struct {
	TargetID     int64      `json:"target_id"`
	Title        string     `json:"title"`
	Stage        string     `json:"stage"` // plan|code|review|merged
	Blocked      bool       `json:"blocked"`
	SnoozedUntil *wire.Time `json:"snoozed_until,omitempty"`
	// Now is what the agent does, redacted; "" unless it works. It can be
	// older than nowReadEvery: while nothing builds the slice, and by
	// progressReadEvery for a session that is not armed.
	Now string `json:"now"`
	// NowSince is when the open tool call in Now started, absent without one;
	// the phone counts the minutes.
	NowSince *wire.Time `json:"now_since,omitempty"`
	// Stalled is a parked stall of the task's session; LongCall, that a card
	// asked the owner about the call in Now.
	Stalled  bool `json:"stalled,omitempty"`
	LongCall bool `json:"long_call,omitempty"`
	// ChangedAt is the last status change, absent when unknown.
	ChangedAt *wire.Time      `json:"changed_at,omitempty"`
	SessionID int64           `json:"session_id"` // 0 = none
	Rounds    []watchmanRound `json:"rounds"`     // oldest first
	// Serves is the ids of the goal's criteria the task serves, in the
	// goal's order.
	Serves  []int64         `json:"serves"`
	Changes watchmanChanges `json:"changes"`
	// Line is a line to the task's agent that did not arrive; absent = none.
	Line *watchmanLine `json:"line,omitempty"`
	// StalledSince is when a stalled task's agent stopped, RestartedAt when its
	// session replaced a stalled one; absent = not stalled, or not known.
	StalledSince *wire.Time `json:"stalled_since,omitempty"`
	RestartedAt  *wire.Time `json:"restarted_at,omitempty"`
	// Number is the task's place in the whole plan, from 1, as the Mac counts;
	// its place in Items can be another.
	Number int `json:"number"`
}

// watchmanLine is watchmangoal.LineState.
type watchmanLine struct {
	MessageID int64     `json:"message_id"`
	SessionID int64     `json:"session_id"`
	State     string    `json:"state"` // queued|delivering|failed
	Reason    string    `json:"reason,omitempty"`
	QueuedAt  wire.Time `json:"queued_at"`
}

// watchmanChanges is watchmangoal.TaskChanges: what the PR cache saw of the
// task's PR or branch, and its review rounds' heads, newest first.
type watchmanChanges struct {
	PR        int64    `json:"pr,omitempty"`
	PRState   string   `json:"pr_state,omitempty"`
	Branch    string   `json:"branch,omitempty"`
	Additions *int64   `json:"additions,omitempty"`
	Deletions *int64   `json:"deletions,omitempty"`
	Commits   []string `json:"commits"`
}

type watchmanRound struct {
	Start    wire.Time  `json:"start"`
	End      *wire.Time `json:"end,omitempty"` // absent while it runs
	SentBack bool       `json:"sent_back"`
}

type watchmanEvent struct {
	At   wire.Time `json:"at"`
	Kind string    `json:"kind"` // status|criterion|watchman|merge
	Text string    `json:"text"`
	Ref  string    `json:"ref"`
}

// loadedProgress is the progress of one key as it was last read; p is nil
// when that read failed.
type loadedProgress struct {
	at time.Time
	p  *watchmanProgress
}

// addProgress fills each record's progress, read once for all sessions of one
// target and by the target the record names, so a session moved since the
// records were read does not get another target's. A key with an armed session
// is read on every build, the others at most once in progressReadEvery. A
// failed read leaves the progress out of its records and is logged when the
// read before it did not fail.
func (s *watchmanSessionSource) addProgress(ctx context.Context, records []watchmanSessionPayload) error {
	now := s.o.Now()
	if s.o.Location != nil {
		now = now.In(s.o.Location)
	}
	var activity watchmangoal.ActivityFunc
	if s.o.Activity != nil && (s.o.Active == nil || s.o.Active()) {
		reads, cancel := context.WithTimeout(ctx, nowReadsBudget)
		defer cancel()
		// The runs are asked outside the cache: one that ended takes its open
		// call with it at once.
		activity = s.now.build(reads, s.d, s.o.Activity.Redacted(), now).OfRuns(liveOf(s.o.Live).Runs)
	}
	armed := map[watchmangoal.ProgressKey]bool{}
	for _, r := range records {
		if r.Armed {
			armed[r.progressKey()] = true
		}
	}
	built := map[watchmangoal.ProgressKey]loadedProgress{}
	for i := range records {
		r := &records[i]
		if r.TargetID == 0 && !r.Armed {
			continue
		}
		key := r.progressKey()
		if _, ok := built[key]; !ok {
			last, seen := s.progress[key]
			if age := now.Sub(last.at); !seen || armed[key] || age < 0 || age >= progressReadEvery {
				failing := seen && last.p == nil
				last = loadedProgress{at: now}
				p, err := s.load(ctx, s.d, key, now, activity)
				switch {
				case ctx.Err() != nil:
					return ctx.Err()
				case err == nil:
					last.p = phoneProgress(p, now)
				case !failing:
					log.Printf("hub slices: watchman_session: the progress of target %d (session %d) was not read (%s)", r.TargetID, r.SessionID, errClass(err))
				}
			}
			built[key] = last
		}
		r.Progress = built[key].p
	}
	s.progress = built
	return s.addJournals(ctx, records, now)
}

// addJournals fills the journal of each record that has a progress, read in
// one query on every build: a list, [] when the session did nothing today. A
// failed read leaves the journals out (the phone says the journal is
// unavailable) and is logged when the read before it did not fail.
func (s *watchmanSessionSource) addJournals(ctx context.Context, records []watchmanSessionPayload, now time.Time) error {
	var ids []int64
	for _, r := range records {
		if r.Progress != nil {
			ids = append(ids, r.SessionID)
		}
	}
	journals, err := s.journals(ctx, s.d, ids, now)
	switch {
	case ctx.Err() != nil:
		return ctx.Err()
	case err != nil:
		if !s.journalFailing {
			log.Printf("hub slices: watchman_session: the journals were not read (%s)", errClass(err))
		}
		s.journalFailing = true
		return nil
	}
	s.journalFailing = false
	for i := range records {
		if records[i].Progress == nil {
			continue
		}
		records[i].Journal = []watchmanEvent{}
		for _, e := range journals[records[i].SessionID] {
			records[i].Journal = append(records[i].Journal, watchmanEvent{At: wire.Time{Time: e.At}, Kind: e.Kind, Text: e.Text, Ref: e.Ref})
		}
	}
	return nil
}

// progressKey is shared by the sessions on one target. It is the target of
// the goal the record shows (watchmangoal.ShownGoalTarget), so a session covered by an
// armed ancestor gets that goal's counters, tasks and timeline.
func (r watchmanSessionPayload) progressKey() watchmangoal.ProgressKey {
	key := watchmangoal.ProgressKey{Workbench: r.workbenchID, Target: r.TargetID}
	if r.Goal != nil {
		key.Target = r.Goal.TargetID
	}
	if key.Target == 0 {
		key.Session = r.SessionID
	}
	return key
}

// phoneTime is t, nil for the zero time.
func phoneTime(t time.Time) *wire.Time {
	if t.IsZero() {
		return nil
	}
	return &wire.Time{Time: t}
}

func phoneLine(l *watchmangoal.LineState) *watchmanLine {
	if l == nil {
		return nil
	}
	return &watchmanLine{MessageID: l.MessageID, SessionID: l.SessionID, State: l.State, Reason: l.Reason, QueuedAt: wire.Time{Time: l.QueuedAt}}
}

func phoneProgress(p watchmangoal.Progress, now time.Time) *watchmanProgress {
	out := &watchmanProgress{TargetID: p.TargetID, Met: p.Met, Total: p.Total, Merged: p.Merged, Tasks: p.Tasks, Running: p.Running,
		RoundsToday: p.RoundsToday, Decisions: p.Decisions, Corrections: p.Corrections,
		Items: []watchmanTask{}, Timeline: make([]watchmanEvent, 0, len(p.Timeline)),
		Criteria: make([]watchmanCriterionProgress, 0, len(p.Criteria)), HeldByRewrite: p.HeldByRewrite,
		Elsewhere: make([]watchmanElsewhere, 0, len(p.Elsewhere)), RootLine: phoneLine(p.RootLine)}
	numbers := make(map[int64]int, len(p.Items)) // before Items is cut
	for i, it := range p.Items {
		numbers[it.TargetID] = i + 1
	}
	for _, c := range p.Criteria {
		waits := []int{}
		for _, id := range c.WaitsFor {
			if n := numbers[id]; n > 0 {
				waits = append(waits, n)
			}
		}
		out.Criteria = append(out.Criteria, watchmanCriterionProgress{ID: c.ID, Tasks: c.Tasks, Merged: c.Merged,
			WaitsFor: append([]int64{}, c.WaitsFor...), Uncheckable: c.Uncheckable, JudgedAfterMerge: c.JudgedAfterMerge, WaitsForNumbers: waits})
	}
	for _, e := range p.Elsewhere {
		title, _ := clipText(e.Title, watchmanEvidenceLimit)
		out.Elsewhere = append(out.Elsewhere, watchmanElsewhere{TargetID: e.TargetID, Title: title, OpenLeaves: e.OpenLeaves, Clean: e.Clean})
	}
	over := len(p.Items) - watchmanTasksMax
	p.Items = slices.DeleteFunc(p.Items, func(it watchmangoal.TaskProgress) bool {
		drop := over > 0 && it.Stage == "merged"
		if drop {
			over--
		}
		return drop
	})
	p.Items, _ = clipList(p.Items, watchmanTasksMax)
	for _, it := range p.Items {
		t := watchmanTask{TargetID: it.TargetID, Stage: it.Stage, Blocked: it.Blocked, Now: it.Now, Stalled: it.Stalled, LongCall: it.LongCall, SessionID: it.SessionID, Number: numbers[it.TargetID], Rounds: []watchmanRound{},
			Serves: append([]int64{}, it.Serves...), Changes: watchmanChanges{PR: it.Changes.PR, PRState: it.Changes.PRState,
				Additions: it.Changes.Additions, Deletions: it.Changes.Deletions, Commits: append([]string{}, it.Changes.Commits...)}}
		t.Title, _ = clipText(it.Title, watchmanEvidenceLimit)
		t.Changes.Branch, _ = clipText(it.Changes.Branch, watchmanEvidenceLimit)
		if it.SnoozedUntil != nil {
			t.SnoozedUntil = &wire.Time{Time: *it.SnoozedUntil}
		}
		t.NowSince, t.StalledSince, t.RestartedAt = phoneTime(it.NowSince), phoneTime(it.StalledSince), phoneTime(it.RestartedAt)
		if it.SinceChange > 0 {
			t.ChangedAt = &wire.Time{Time: now.Add(-it.SinceChange)}
		}
		t.Line = phoneLine(it.Line)
		for _, r := range it.Rounds[max(0, len(it.Rounds)-watchmanRoundsMax):] {
			round := watchmanRound{Start: wire.Time{Time: r.Start}, SentBack: r.SentBack}
			if !r.End.IsZero() {
				round.End = &wire.Time{Time: r.End}
			}
			t.Rounds = append(t.Rounds, round)
		}
		out.Items = append(out.Items, t)
	}
	for _, e := range p.Timeline {
		out.Timeline = append(out.Timeline, watchmanEvent{At: wire.Time{Time: e.At}, Kind: e.Kind, Text: e.Text, Ref: e.Ref})
	}
	return out
}

// nowCache keeps what each agent did when it was last read. The publisher
// builds a kind one at a time, so it has no lock.
type nowCache map[int64]nowRead

type nowRead struct {
	target int64 // the session's target at the read
	at     time.Time
	did    watchmangoal.Activity
}

// build is the ActivityFunc of one build of the slice: it calls read for a
// session not read within nowReadEvery or moved to another target since, at
// most nowReadsMax times and not after reads is done; otherwise it gives what
// the last read found. An empty or failed read counts as a read too.
func (c *nowCache) build(reads context.Context, d *db.DB, read watchmangoal.ActivityFunc, now time.Time) watchmangoal.ActivityFunc {
	if *c == nil {
		*c = nowCache{}
	}
	for id, r := range *c {
		if now.Sub(r.at) > 10*nowReadEvery {
			delete(*c, id)
		}
	}
	n := 0
	return func(ctx context.Context, session int64) watchmangoal.Activity {
		var target int64
		if err := d.QueryRowContext(ctx, `SELECT COALESCE(target_id, 0) FROM terminal_sessions WHERE id = ? AND `+db.NotDeletingSQL, session).
			Scan(&target); err != nil {
			return watchmangoal.Activity{}
		}
		last, ok := (*c)[session]
		if !ok || last.target != target {
			last = nowRead{target: target}
		}
		if now.Sub(last.at) >= nowReadEvery && n < nowReadsMax && reads.Err() == nil {
			n++
			last.at, last.did = now, read(reads, session)
			(*c)[session] = last
		}
		return last.did
	}
}
