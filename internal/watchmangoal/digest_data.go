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

// errLiveSlackChat is a chat with Live Slack answers: what it holds feeds no
// stored digest (LIVE-01).
var errLiveSlackChat = errors.New("the Watchman chat has Live Slack answers")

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
// its tasks and asks, its agents' states and finish summaries, the newest
// session decision, Watchman's choices, the tasks' merged PRs (as the PR cache
// has them), the newest channel post and the ids of tasks_elsewhere, for a digest (spec 2026-12-29-watchman-manager-design.md §2.3, §5.4), and the ids
// of the goal's armed sessions in the same snapshot. It holds only what changes
// with an event; a parked stall is one. Left out are the time, minutes since a
// change, the tool an agent runs now with its minutes, a long call and its
// card, and today's events and rounds: those go at midnight with nothing done,
// and each event shows in a stage, a verdict, an item or a counter too. It writes nothing: a goal without a chat gets none.
// activity is the turn's own, for that stall alone: an open call wins over the
// parked row, so its end is an event with no row written. nil = the row says it.
// live is the sessions the session host runs, as in Compose: a process that
// died writes no row. Without its answer there is no digest.
// lines reads what the owner wrote in each armed session, after the snapshot; a
// session it cannot read has one fixed mark (addOwnerLines).
// ErrNotAGoalChat for a target that is gone.
func CheckinDigestData(ctx context.Context, d *db.DB, target int64, now time.Time, activity ActivityFunc,
	live func(context.Context) (map[int64]bool, error), lines OwnerLinesFunc) (body []byte, sessions []int64, err error) {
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
	// m is the chat's newest message: past the Live Slack mark, the chat is not
	// read at all.
	var conv int64
	notLive := true
	err = tx.QueryRowContext(ctx, `SELECT c.id, COALESCE(`+db.ChatNotLiveSlack+`, 0) FROM chat_conversations c
		LEFT JOIN chat_messages m ON m.id = (SELECT MAX(id) FROM chat_messages WHERE conversation_id = c.id)
		WHERE c.context_type = ? AND c.context_id = ?
		ORDER BY c.updated_at DESC, c.id DESC LIMIT 1`, db.WatchmanGoalContextType, strconv.FormatInt(target, 10)).Scan(&conv, &notLive)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, nil, fmt.Errorf("finding the Watchman chat of target %d: %w", target, err)
	}
	if !notLive {
		return nil, nil, fmt.Errorf("target %d: %w", target, errLiveSlackChat)
	}
	if conv != 0 {
		// A long call's card is Go's own question to the owner: filed or closed,
		// it is nothing for the model to act on.
		if data.Proposals, data.ProposalsNotShown, err = latestProposals(ctx, tx, conv, "AND "+db.NotLongCallCardSQL); err != nil {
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
	marks, err := digestSessionMarks(ctx, tx, target, data.tree)
	if err != nil {
		return nil, nil, err
	}
	newestDecision, err := newestGoalDecision(ctx, tx, target)
	if err != nil {
		return nil, nil, err
	}
	choices, err := digestChoices(ctx, tx, target)
	if err != nil {
		return nil, nil, err
	}
	// Every merge, not those since the last report: that cutoff moves with
	// each report and would change the digest by itself.
	merged, err := goalMergedPRs(ctx, tx, target)
	if err != nil {
		return nil, nil, err
	}
	merges := make([]digestMergeMark, 0, len(merged))
	for _, p := range merged {
		merges = append(merges, digestMergeMark{Target: p.TargetID, PR: p.PR, State: p.State, MergedAt: p.MergedAt})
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
	if err := data.settleStalled(ctx, activity, func(session, target int64) bool { return isOnTarget(ctx, d, session, target) }); err != nil {
		return nil, nil, fmt.Errorf("reading what the parked sessions of target %d do: %w", target, err)
	}
	if _, err := data.addOwnerLines(ctx, d, lines, nil); err != nil {
		return nil, nil, fmt.Errorf("reading what the owner wrote in the sessions of target %d: %w", target, err)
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
	// The turn lists them in the board's order, which a priority alone changes.
	for _, c := range data.Criteria {
		slices.Sort(c.Tasks)
	}
	// Ids alone, by id: a task done under another target is no event here.
	elsewhere := make([]int64, 0, len(data.TasksElsewhere))
	for _, e := range data.TasksElsewhere {
		elsewhere = append(elsewhere, e.TargetID)
	}
	slices.Sort(elsewhere)
	data.TasksElsewhere = nil
	for _, s := range data.Sessions {
		sessions = append(sessions, s.ID)
	}
	body, err = json.Marshal(struct {
		Goal           goalData            `json:"goal"`
		Tree           []digestSession     `json:"tree"`
		SessionMarks   []digestSessionMark `json:"session_marks"`
		Asks           []digestAskMark     `json:"asks"`
		NewestDecision int64               `json:"newest_decision"`
		Choices        []digestChoice      `json:"choices"`
		MergedPRs      []digestMergeMark   `json:"merged_prs"`
		NewestPost     int64               `json:"newest_post"`
		Elsewhere      []int64             `json:"elsewhere"`
	}{data, tree, marks, allAsks, newestDecision, choices, merges, newestPost, elsewhere})
	if err != nil {
		return nil, nil, fmt.Errorf("encoding the goal of target %d: %w", target, err)
	}
	return body, sessions, nil
}

// digestMergeMark is a goal task's merged PR, as the turn's PRs section names it.
type digestMergeMark struct {
	Target   int64     `json:"target"`
	PR       string    `json:"pr"`
	State    string    `json:"state"`
	MergedAt time.Time `json:"merged_at"`
}

// digestSessionMark is what the turn's Sessions section says of one session
// and the tree may not: its title and target (a shell is in no tree), the
// agent's own state (the tree has one word for working, waiting and approval;
// empty once finished, as the section then says only that) and the summary it
// finished with.
type digestSessionMark struct {
	ID       int64  `json:"id"`
	Title    string `json:"title"`
	Target   int64  `json:"target"`
	State    string `json:"state"`
	Finished bool   `json:"finished"`
	Summary  string `json:"summary"`
}

// digestSessionMarks is the mark of each session in tree and of each other one
// the section can show (digestSessions; a shell is in no tree), by id.
func digestSessionMarks(ctx context.Context, tx *sql.Tx, goal int64, tree []db.GoalTreeSession) ([]digestSessionMark, error) {
	ids := make([]int64, 0, len(tree))
	for _, s := range tree {
		ids = append(ids, s.ID)
	}
	inTree, err := json.Marshal(ids)
	if err != nil {
		return nil, fmt.Errorf("reading the sessions of target %d: %w", goal, err)
	}
	rows, err := tx.QueryContext(ctx, db.WatchmanGoalOwnCTE+`, `+sessCTE+` SELECT id, title, COALESCE(target_id, 0),
			CASE WHEN finished_at IS NULL THEN COALESCE(agent_state, '') ELSE '' END, finished_at IS NOT NULL, finish_summary
		FROM terminal_sessions
		WHERE (id IN (SELECT id FROM sess) OR id IN (SELECT value FROM json_each(?2))) AND `+db.NotDeletingSQL+`
		ORDER BY id`, goal, string(inTree))
	if err != nil {
		return nil, fmt.Errorf("reading the sessions of target %d: %w", goal, err)
	}
	defer func() { _ = rows.Close() }()
	out := []digestSessionMark{}
	for rows.Next() {
		var m digestSessionMark
		if err := rows.Scan(&m.ID, &m.Title, &m.Target, &m.State, &m.Finished, &m.Summary); err != nil {
			return nil, fmt.Errorf("reading the sessions of target %d: %w", goal, err)
		}
		out = append(out, m)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reading the sessions of target %d: %w", goal, err)
	}
	return out, nil
}

// newestGoalDecision is the newest session decision digestDecisions can show,
// 0 for none: the journal is only appended to.
func newestGoalDecision(ctx context.Context, tx *sql.Tx, goal int64) (id int64, err error) {
	err = tx.QueryRowContext(ctx, db.WatchmanGoalOwnCTE+`, `+sessCTE+` SELECT COALESCE(MAX(id), 0) FROM session_decisions
		WHERE target_id IN (SELECT id FROM own) OR (target_id IS NULL AND session_id IN (SELECT id FROM sess))`, goal).Scan(&id)
	if err != nil {
		return 0, fmt.Errorf("reading the decisions of target %d: %w", goal, err)
	}
	return id, nil
}

// digestChoice is one choice of Watchman's in a digest: its line in the
// Decisions section.
type digestChoice struct {
	Item int64  `json:"item"`
	Line string `json:"line"`
}

// digestChoices is every choice digestDecisions can show, by item id. All, not
// the newest: an older item can be decided last, or queued and decided again.
func digestChoices(ctx context.Context, tx *sql.Tx, goal int64) ([]digestChoice, error) {
	// #nosec G202 -- constant expressions; every value is a bound parameter.
	rows, err := tx.QueryContext(ctx, db.WatchmanGoalOwnCTE+`, `+sessCTE+` SELECT id, `+watchmanChoiceLineSQL+`
		FROM watchman_items WHERE `+watchmanChoiceShownSQL+` ORDER BY id`, goal)
	if err != nil {
		return nil, fmt.Errorf("reading Watchman's choices of target %d: %w", goal, err)
	}
	defer func() { _ = rows.Close() }()
	out := []digestChoice{}
	for rows.Next() {
		var c digestChoice
		if err := rows.Scan(&c.Item, &c.Line); err != nil {
			return nil, fmt.Errorf("reading Watchman's choices of target %d: %w", goal, err)
		}
		out = append(out, c)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reading Watchman's choices of target %d: %w", goal, err)
	}
	return out, nil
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
