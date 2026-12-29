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
	data.TodayNotShown = max(0, len(p.Timeline)-maxChatToday)
	for _, ev := range p.Timeline[:len(p.Timeline)-data.TodayNotShown] {
		ev.At = ev.At.In(loc)
		data.Today = append(data.Today, ev)
	}
}

// addNow fills Now of the working sessions, then of the shown tasks with a
// working agent. One read is a git call and a transcript's tail, so each agent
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
	seen := map[int64]string{}
	now := func(session, target int64) string {
		text, ok := seen[session]
		if !ok && len(seen) < maxChatActivity && reads.Err() == nil {
			// The check follows the read: what was read before a move is ours.
			if text = activity(reads, session).forPrompt(); text != "" && !onTarget(session, target) {
				text = ""
			}
			seen[session] = text
		}
		return text
	}
	for i := range data.Sessions {
		if s := &data.Sessions[i]; s.Working {
			s.Now = now(s.ID, s.target)
		}
	}
	for i := range data.Tasks {
		if t := &data.Tasks[i]; t.Working {
			t.Now = now(t.SessionID, t.TargetID)
		}
	}
	return ctx.Err()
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
		return Activity{Text: f(ctx, sessionID).forPrompt()}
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
