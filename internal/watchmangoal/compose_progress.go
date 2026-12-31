package watchmangoal

import (
	"cmp"
	"context"
	"slices"
	"time"

	"watchtower/internal/db"
	"watchtower/internal/watchman"
)

// What one turn of the chat shows of the progress; a title and an activity
// are cut by line.
const (
	maxChatTasks    = 30
	maxChatToday    = 20
	maxChatActivity = 10              // agents whose transcript is read for Now
	chatActivityFor = 3 * time.Second // all those reads together
)

// progressData is the goal's counters, all its tasks and sessions together.
type progressData struct {
	CriteriaMet   int `json:"criteria_met"`
	CriteriaTotal int `json:"criteria_total"`
	TasksMerged   int `json:"tasks_merged"`
	TasksTotal    int `json:"tasks_total"`
	Running       int `json:"running_sessions"`
	RoundsToday   int `json:"review_rounds_today"`
	Decisions     int `json:"decisions"`
	Corrections   int `json:"corrections"`
}

type taskData struct {
	TargetID           int64      `json:"target_id"`
	Title              string     `json:"title"`
	Stage              string     `json:"stage"`
	Blocked            bool       `json:"blocked,omitempty"`
	SnoozedUntil       *time.Time `json:"snoozed_until,omitempty"`
	Working            bool       `json:"working,omitempty"`
	Now                string     `json:"now,omitempty"`
	MinutesSinceChange int        `json:"minutes_since_change,omitempty"`
	SessionID          int64      `json:"session_id,omitempty"`
	ReviewRounds       int        `json:"review_rounds,omitempty"`
	SentBack           int        `json:"sent_back,omitempty"`
}

// addProgress puts the goal's progress into the block, cut to the caps, with
// today's times in loc.
func (data *goalData) addProgress(p Progress, working map[int64]bool, loc *time.Location) {
	data.Progress = &progressData{CriteriaMet: p.Met, CriteriaTotal: p.Total, TasksMerged: p.Merged, TasksTotal: p.Tasks,
		Running: p.Running, RoundsToday: p.RoundsToday, Decisions: p.Decisions, Corrections: p.Corrections}
	data.allTasks = p.Items
	for _, it := range p.Items {
		data.Tasks = append(data.Tasks, chatTask(it, working[it.SessionID]))
	}
	slices.SortStableFunc(data.Tasks, func(a, b taskData) int { return a.rank() - b.rank() })
	data.TasksNotShown = max(0, len(data.Tasks)-maxChatTasks)
	data.Tasks = data.Tasks[:len(data.Tasks)-data.TasksNotShown]
	data.TasksElsewhere = make([]ElsewhereTarget, 0, len(p.Elsewhere))
	for _, e := range p.Elsewhere {
		e.Title = line(e.Title)
		data.TasksElsewhere = append(data.TasksElsewhere, e)
	}
	data.TodayNotShown = max(0, len(p.Timeline)-maxChatToday)
	for _, ev := range p.Timeline[:len(p.Timeline)-data.TodayNotShown] {
		ev.At = ev.At.In(loc)
		data.Today = append(data.Today, ev)
	}
}

// addNow fills Now of the working sessions and of the parked ones with a call
// open (work wins over the parked row), then of the shown tasks with a working
// agent. One read is a git call and a transcript's tail, so each agent
// is read once, at most maxChatActivity of them and none after
// chatActivityFor. An agent that left its target since the snapshot (onTarget
// is false) works on something else and gets no Now. Only a done ctx is an
// error.
func (data *goalData) addNow(ctx context.Context, activity ActivityFunc, onTarget func(session, target int64) bool) error {
	if activity == nil {
		return ctx.Err()
	}
	reads, cancel := context.WithTimeout(ctx, chatActivityFor)
	defer cancel()
	seen := map[int64]Activity{}
	now := func(session, target int64) Activity {
		a, ok := seen[session]
		if !ok && len(seen) < maxChatActivity && reads.Err() == nil {
			// The check follows the read: what was read before a move is ours.
			if a = activity(reads, session); a.forPrompt() != "" && !onTarget(session, target) {
				a = Activity{}
			}
			seen[session] = a
		}
		return a
	}
	for i := range data.Sessions {
		s := &data.Sessions[i]
		if !s.Working && !s.Stalled {
			continue
		}
		// A parked session with no call open is stalled, and does nothing now.
		if a := now(s.ID, s.target); s.Working || !a.Since.IsZero() {
			// The minutes are of the turn's time and in no digest.
			s.Now, s.NowForMin, s.LongCall, s.Stalled = a.forPrompt(), CallMinutes(a, data.CurrentTime), s.mark.longCall(a), false
		}
	}
	for i := range data.Tasks {
		if t := &data.Tasks[i]; t.Working {
			t.Now = now(t.SessionID, t.TargetID).forPrompt()
		}
	}
	return ctx.Err()
}

// settleStalled leaves Stalled as addNow does, and nothing else, for a digest:
// only a parked session is read, at the same place under the cap. Reads that
// ran out of their time are an error, not a session that turned stalled.
func (data *goalData) settleStalled(ctx context.Context, activity ActivityFunc, onTarget func(session, target int64) bool) error {
	if activity == nil {
		return ctx.Err()
	}
	reads, cancel := context.WithTimeout(ctx, chatActivityFor)
	defer cancel()
	n := 0
	for i := range data.Sessions {
		s := &data.Sessions[i]
		if !s.Working && !s.Stalled {
			continue
		}
		if n++; n > maxChatActivity {
			break
		}
		if s.Stalled {
			s.Stalled = activity(reads, s.ID).Since.IsZero() || !onTarget(s.ID, s.target)
		}
	}
	return reads.Err()
}

// forPrompt is the activity for a model, which can be another provider's than
// the agent's: never Text, and redacted before it is cut, because half a
// secret may not match.
func (a Activity) forPrompt() string {
	if a.Last {
		return "last: " + line(watchman.Redact(a.Tool))
	}
	return cmp.Or(line(watchman.Redact(a.Detail)), line(watchman.Redact(a.Tool)))
}

// Redacted is f for a reader off this Mac (the phone): Text is what a prompt
// gets, never a raw shell command.
func (f ActivityFunc) Redacted() ActivityFunc {
	return func(ctx context.Context, sessionID int64) Activity {
		a := f(ctx, sessionID)
		return Activity{Text: a.forPrompt(), Since: a.Since, Known: a.Known}
	}
}

// isOnTarget says that the session is still there and on target.
func isOnTarget(ctx context.Context, d *db.DB, session, target int64) bool {
	var on bool
	err := d.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM terminal_sessions WHERE id = ? AND target_id = ? AND `+db.NotDeletingSQL+`)`,
		session, target).Scan(&on)
	return err == nil && on
}

func chatTask(it TaskProgress, working bool) taskData {
	t := taskData{TargetID: it.TargetID, Title: line(it.Title), Stage: it.Stage, Blocked: it.Blocked, SnoozedUntil: it.SnoozedUntil,
		Working: working, MinutesSinceChange: int(it.SinceChange.Minutes()), SessionID: it.SessionID, ReviewRounds: len(it.Rounds)}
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
	case t.Working:
		return 0
	case t.Blocked || t.Stage == "code" || t.Stage == "review":
		return 1
	case t.Stage == "plan":
		return 2
	}
	return 3
}
