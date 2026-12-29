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

	"watchtower/internal/db"
)

// errNoProgress is a digest without the goal's progress: a chat turn goes on
// without it, but a digest of a part would look like a change.
var errNoProgress = errors.New("the goal's progress was not read")

// digestSession is one session of the goal's tree in a digest: what the
// tree's line says without the age of its last turn.
type digestSession struct {
	ID     int64  `json:"id"`
	Parent int64  `json:"parent"`
	Target int64  `json:"target"`
	Title  string `json:"title"`
	State  string `json:"state"`
}

// CheckinDigestData is the data block a turn on target's goal reads, for a
// digest (spec 2026-12-29-watchman-manager-design.md §2.3, §5.4), and the ids
// of the goal's armed sessions in the same snapshot. It holds only what
// changes with an event. Left out are the time, minutes since a change, the
// tool an agent runs now, and today's events and rounds: those go at midnight
// with nothing done, and each event shows in a stage, a verdict, an item or a
// counter too. It writes nothing: a goal without a chat gets none.
// ErrNotAGoalChat for a target that is gone.
func CheckinDigestData(ctx context.Context, d *db.DB, target int64, now time.Time) (body []byte, sessions []int64, err error) {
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
	tree := make([]digestSession, 0, len(data.tree))
	for _, s := range data.tree {
		tree = append(tree, digestSession{ID: s.ID, Parent: s.ParentSessionID, Target: s.TargetID, Title: s.Title, State: s.State})
	}
	// The tree is read by the last activity, the tasks by what is at work.
	slices.SortFunc(tree, func(a, b digestSession) int { return cmp.Compare(a.ID, b.ID) })
	slices.SortFunc(data.Tasks, func(a, b taskData) int { return cmp.Compare(a.TargetID, b.TargetID) })
	for i := range data.Tasks {
		data.Tasks[i].MinutesSinceChange = 0
		// Of the task's session active last; the tree says each one's state.
		data.Tasks[i].SessionID, data.Tasks[i].Working = 0, false
	}
	data.CurrentTime, data.Today, data.TodayNotShown, data.Progress.RoundsToday = time.Time{}, nil, 0, 0
	for _, s := range data.Sessions {
		sessions = append(sessions, s.ID)
	}
	body, err = json.Marshal(struct {
		Goal goalData        `json:"goal"`
		Tree []digestSession `json:"tree"`
	}{data, tree})
	if err != nil {
		return nil, nil, fmt.Errorf("encoding the goal of target %d: %w", target, err)
	}
	return body, sessions, nil
}
