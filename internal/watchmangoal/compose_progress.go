package watchmangoal

import (
	"context"
	"slices"
	"time"

	"watchtower/internal/db"
)

// What one turn of the chat reads and shows of the progress, all its sessions
// together; a title and an activity are cut by line.
const (
	maxChatProgress = 10 // sessions whose progress is read
	maxChatActivity = 10 // agents whose transcript is read for Now
	maxChatTasks    = 30
	maxChatToday    = 20
)

// progressLists are the tasks and events of all the sessions, each once: the
// subtrees of sessions under one goal overlap.
type progressLists struct {
	Tasks         []taskData      `json:"tasks"` // what moves first, merged last
	TasksNotShown int             `json:"tasks_not_shown,omitempty"`
	Today         []TimelineEvent `json:"today"` // newest first
}

// progressData is a session's counters; its tasks are in progressLists.
type progressData struct {
	TargetID      int64 `json:"target_id"`
	CriteriaMet   int   `json:"criteria_met"`
	CriteriaTotal int   `json:"criteria_total"`
	TasksMerged   int   `json:"tasks_merged"`
	TasksTotal    int   `json:"tasks_total"`
	Running       int   `json:"running_sessions"`
	RoundsToday   int   `json:"review_rounds_today"`
	Decisions     int   `json:"decisions"`
	Corrections   int   `json:"corrections"`
}

type taskData struct {
	TargetID           int64      `json:"target_id"`
	Title              string     `json:"title"`
	Stage              string     `json:"stage"`
	Blocked            bool       `json:"blocked,omitempty"`
	SnoozedUntil       *time.Time `json:"snoozed_until,omitempty"`
	Now                string     `json:"now,omitempty"`
	MinutesSinceChange int        `json:"minutes_since_change,omitempty"`
	SessionID          int64      `json:"session_id,omitempty"`
	ReviewRounds       int        `json:"review_rounds,omitempty"`
	SentBack           int        `json:"sent_back,omitempty"`
}

// addProgress reads the progress of the first maxChatProgress sessions.
// notRead gets a session whose read failed; only a done ctx is an error.
func (data *goalData) addProgress(ctx context.Context, d *db.DB, now time.Time, activity ActivityFunc, notRead func(session int64)) error {
	type eventKey struct {
		at        int64
		kind, ref string
		text      string
	}
	tasks, events := map[int64]bool{}, map[eventKey]bool{}
	activity = oncePerTurn(activity)
	for i := range data.Sessions[:min(len(data.Sessions), maxChatProgress)] {
		s := &data.Sessions[i]
		p, err := LoadProgress(ctx, d, s.workbench, s.ID, now, activity)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			notRead(s.ID)
			continue
		}
		s.Progress = &progressData{TargetID: p.TargetID, CriteriaMet: p.Met, CriteriaTotal: p.Total, TasksMerged: p.Merged, TasksTotal: p.Tasks,
			Running: p.Running, RoundsToday: p.RoundsToday, Decisions: p.Decisions, Corrections: p.Corrections}
		for _, it := range p.Items {
			if !tasks[it.TargetID] {
				tasks[it.TargetID] = true
				data.Tasks = append(data.Tasks, chatTask(it))
			}
		}
		for _, ev := range p.Timeline {
			if k := (eventKey{ev.At.UnixNano(), ev.Kind, ev.Ref, ev.Text}); !events[k] {
				events[k] = true
				data.Today = append(data.Today, ev)
			}
		}
	}
	slices.SortStableFunc(data.Tasks, func(a, b taskData) int { return a.rank() - b.rank() })
	data.TasksNotShown = max(0, len(data.Tasks)-maxChatTasks)
	data.Tasks = data.Tasks[:len(data.Tasks)-data.TasksNotShown]
	slices.SortStableFunc(data.Today, func(a, b TimelineEvent) int { return b.At.Compare(a.At) })
	data.Today = data.Today[:min(len(data.Today), maxChatToday)]
	return nil
}

// oncePerTurn reads each session's activity once, at most maxChatActivity of
// them and none after ctx is done: a read is a git call and a transcript's
// tail.
func oncePerTurn(activity ActivityFunc) ActivityFunc {
	if activity == nil {
		return nil
	}
	seen := map[int64]string{}
	return func(ctx context.Context, session int64) string {
		now, ok := seen[session]
		if !ok && len(seen) < maxChatActivity && ctx.Err() == nil {
			now = activity(ctx, session)
			seen[session] = now
		}
		return now
	}
}

func chatTask(it TaskProgress) taskData {
	t := taskData{TargetID: it.TargetID, Title: line(it.Title), Stage: it.Stage, Blocked: it.Blocked, SnoozedUntil: it.SnoozedUntil,
		Now: it.Now, MinutesSinceChange: int(it.SinceChange.Minutes()), SessionID: it.SessionID, ReviewRounds: len(it.Rounds)}
	for _, r := range it.Rounds {
		if r.SentBack {
			t.SentBack++
		}
	}
	return t
}

// rank orders the tasks for the cap: an agent at work, then code, review and
// blocked, then the plan, then merged.
func (t taskData) rank() int {
	switch {
	case t.Now != "":
		return 0
	case t.Blocked || t.Stage == "code" || t.Stage == "review":
		return 1
	case t.Stage == "plan":
		return 2
	}
	return 3
}
