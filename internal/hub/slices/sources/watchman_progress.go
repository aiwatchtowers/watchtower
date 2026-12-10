package sources

import (
	"context"
	"errors"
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
}

type watchmanTask struct {
	TargetID     int64      `json:"target_id"`
	Title        string     `json:"title"`
	Stage        string     `json:"stage"` // plan|code|review|merged
	Blocked      bool       `json:"blocked"`
	SnoozedUntil *wire.Time `json:"snoozed_until,omitempty"`
	// Now is what the agent does, redacted; "" unless it works. It can be
	// older than nowReadEvery while nothing builds the slice.
	Now string `json:"now"`
	// ChangedAt is the last status change, absent when unknown.
	ChangedAt *wire.Time      `json:"changed_at,omitempty"`
	SessionID int64           `json:"session_id"` // 0 = none
	Rounds    []watchmanRound `json:"rounds"`     // oldest first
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

// addProgress fills each record's progress. A session deleted since the
// records were read keeps its record without one: the delete is a commit, and
// the next build drops it.
func (s *watchmanSessionSource) addProgress(ctx context.Context, records []watchmanSessionPayload) error {
	now := s.o.Now()
	if s.o.Location != nil {
		now = now.In(s.o.Location)
	}
	var activity watchmangoal.ActivityFunc
	if s.o.Activity != nil && (s.o.Active == nil || s.o.Active()) {
		reads, cancel := context.WithTimeout(ctx, nowReadsBudget)
		defer cancel()
		activity = s.now.build(reads, s.d, s.o.Activity.Redacted(), now)
	}
	for i := range records {
		r := &records[i]
		if r.TargetID == 0 && !r.Armed {
			continue
		}
		p, err := watchmangoal.LoadProgress(ctx, s.d, r.workbenchID, r.SessionID, now, activity)
		if errors.Is(err, db.ErrTerminalSessionNotFound) {
			continue
		}
		if err != nil {
			return err
		}
		r.Progress = phoneProgress(p, now)
	}
	return nil
}

func phoneProgress(p watchmangoal.Progress, now time.Time) *watchmanProgress {
	out := &watchmanProgress{TargetID: p.TargetID, Met: p.Met, Total: p.Total, Merged: p.Merged, Tasks: p.Tasks, Running: p.Running,
		RoundsToday: p.RoundsToday, Decisions: p.Decisions, Corrections: p.Corrections,
		Items: []watchmanTask{}, Timeline: make([]watchmanEvent, 0, len(p.Timeline))}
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
		t := watchmanTask{TargetID: it.TargetID, Stage: it.Stage, Blocked: it.Blocked, Now: it.Now, SessionID: it.SessionID, Rounds: []watchmanRound{}}
		t.Title, _ = clipText(it.Title, watchmanEvidenceLimit)
		if it.SnoozedUntil != nil {
			t.SnoozedUntil = &wire.Time{Time: *it.SnoozedUntil}
		}
		if it.SinceChange > 0 {
			t.ChangedAt = &wire.Time{Time: now.Add(-it.SinceChange)}
		}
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
	text   string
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
			last.at, last.text = now, read(reads, session).Text
			(*c)[session] = last
		}
		return watchmangoal.Activity{Text: last.text}
	}
}
