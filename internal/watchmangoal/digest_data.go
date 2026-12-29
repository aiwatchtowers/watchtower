package watchmangoal

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"time"

	"watchtower/internal/agentbus"
	"watchtower/internal/db"
)

// errNoProgress is a digest without the goal's progress: a chat turn goes on
// without it, but a digest of a part would look like a change.
var errNoProgress = errors.New("the goal's progress was not read")

// errNoSessionHost is a read without a session host reader.
var errNoSessionHost = errors.New("no session host")

// digestSession is one session of the goal's tree in a digest: what the
// tree's line says without the age of its last turn.
type digestSession struct {
	ID     int64  `json:"id"`
	Parent int64  `json:"parent"`
	Target int64  `json:"target"`
	Title  string `json:"title"`
	State  string `json:"state"`
}

// CheckinDigestData is the data block a turn on target's goal reads, with all
// its tasks and asks and the newest channel post, for a digest (spec
// 2026-12-29-watchman-manager-design.md §2.3, §5.4), and the ids
// of the goal's armed sessions in the same snapshot. It holds only what
// changes with an event. Left out are the time, minutes since a change, the
// tool an agent runs now, and today's events and rounds: those go at midnight
// with nothing done, and each event shows in a stage, a verdict, an item or a
// counter too. It writes nothing: a goal without a chat gets none.
// live is the sessions the session host runs, as in Compose: a process that
// died writes no row. Without its answer there is no digest.
// ErrNotAGoalChat for a target that is gone.
func CheckinDigestData(ctx context.Context, d *db.DB, target int64, now time.Time,
	live func(context.Context) (map[int64]bool, error)) (body []byte, sessions []int64, err error) {
	tx, err := d.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, nil, fmt.Errorf("reading the goal of target %d: %w", target, err)
	}
	defer func() { _ = tx.Rollback() }()
	data, err := loadData(ctx, tx, target, now)
	if err != nil {
		return nil, nil, err
	}
	if data.Progress == nil {
		return nil, nil, fmt.Errorf("target %d: %w", target, errNoProgress)
	}
	data.Proposals, data.Lines = []proposalData{}, []lineData{}
	var conv int64
	err = tx.QueryRowContext(ctx, `SELECT id FROM chat_conversations WHERE context_type = ? AND context_id = ?
		ORDER BY updated_at DESC, id DESC LIMIT 1`, db.WatchmanGoalContextType, strconv.FormatInt(target, 10)).Scan(&conv)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, nil, fmt.Errorf("finding the Watchman chat of target %d: %w", target, err)
	}
	if conv != 0 {
		if data.Proposals, data.ProposalsNotShown, err = latestProposals(ctx, tx, conv); err != nil {
			return nil, nil, fmt.Errorf("reading the Watchman chat's proposals: %w", err)
		}
		if data.Lines, err = latestLines(ctx, tx, conv, target); err != nil {
			return nil, nil, fmt.Errorf("reading the Watchman chat's lines: %w", err)
		}
	}
	allAsks, err := digestAsksAll(ctx, tx, target)
	if err != nil {
		return nil, nil, err
	}
	// The unread count alone is the same after one post is read and another
	// one comes.
	var newestPost int64
	if data.workbench != 0 {
		if newestPost, err = agentbus.NewestForGoal(ctx, tx, data.workbench, target); err != nil {
			return nil, nil, err
		}
	}
	// The host is asked after the snapshot, as in composeTurn.
	_ = tx.Rollback()
	if live == nil {
		return nil, nil, fmt.Errorf("target %d: %w", target, errNoSessionHost)
	}
	running, err := live(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("reading which sessions of target %d run: %w", target, err)
	}
	tree := make([]digestSession, 0, len(data.tree))
	for _, s := range data.tree {
		tree = append(tree, digestSession{ID: s.ID, Parent: s.ParentSessionID, Target: s.TargetID, Title: s.Title, State: liveState(s, running)})
	}
	// The tree is read by the last activity.
	slices.SortFunc(tree, func(a, b digestSession) int { return cmp.Compare(a.ID, b.ID) })
	// Every task, not the prompt's cut: what is at work decides the cut, and a
	// task past it moves too.
	data.Tasks, data.TasksNotShown = make([]taskData, 0, len(data.allTasks)), 0
	for _, it := range data.allTasks {
		// The session is the task's one active last; the tree says each
		// one's state.
		t := chatTask(it, false)
		t.MinutesSinceChange, t.SessionID = 0, 0
		data.Tasks = append(data.Tasks, t)
	}
	slices.SortFunc(data.Tasks, func(a, b taskData) int { return cmp.Compare(a.TargetID, b.TargetID) })
	data.CurrentTime, data.Today, data.TodayNotShown, data.Progress.RoundsToday = time.Time{}, nil, 0, 0
	for _, s := range data.Sessions {
		sessions = append(sessions, s.ID)
	}
	body, err = json.Marshal(struct {
		Goal       goalData        `json:"goal"`
		Tree       []digestSession `json:"tree"`
		Asks       []digestAskMark `json:"asks"`
		NewestPost int64           `json:"newest_post"`
	}{data, tree, allAsks, newestPost})
	if err != nil {
		return nil, nil, fmt.Errorf("encoding the goal of target %d: %w", target, err)
	}
	return body, sessions, nil
}

// digestAskMark is one owner ask in a digest: what changes when the owner
// answers it.
type digestAskMark struct {
	ID         int64  `json:"id"`
	Status     string `json:"status"`
	AnsweredAt string `json:"answered_at"`
}

// digestAsksAll is every ask of the goal that a check-in can show
// (digestAsks), by id. The turn shows those since the last report; that window
// moves with each slot, so a digest of the shown ones would change by itself.
func digestAsksAll(ctx context.Context, tx *sql.Tx, goal int64) ([]digestAskMark, error) {
	rows, err := tx.QueryContext(ctx, db.WatchmanGoalOwnCTE+`, `+sessCTE+` SELECT id, status, answered_at FROM owner_asks
		WHERE (target_id IN (SELECT id FROM own) OR (target_id IS NULL AND session_id IN (SELECT id FROM sess))) AND status != 'withdrawn'
		ORDER BY id`, goal)
	if err != nil {
		return nil, fmt.Errorf("reading the asks of target %d: %w", goal, err)
	}
	defer func() { _ = rows.Close() }()
	out := []digestAskMark{}
	for rows.Next() {
		var a digestAskMark
		if err := rows.Scan(&a.ID, &a.Status, &a.AnsweredAt); err != nil {
			return nil, fmt.Errorf("reading the asks of target %d: %w", goal, err)
		}
		out = append(out, a)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reading the asks of target %d: %w", goal, err)
	}
	return out, nil
}
