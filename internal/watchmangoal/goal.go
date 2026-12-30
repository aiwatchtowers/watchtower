// Package watchmangoal is the goal a target is handed to Watchman with, and
// its acceptance criteria (watchman mode spec §§1, 2): reading and writing
// them, the hand-over and the take back of a session, and the goal board.
// It never imports internal/watchmanact (which imports it): the arming
// effects outside the database come in through Deps.
package watchmangoal

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"watchtower/internal/db"
)

const (
	maxGoalRunes      = 500
	maxCriterionRunes = 300
	maxCriteria       = 12
)

// Evidence is one thing the judge saw for a verdict.
type Evidence struct {
	Kind  string `json:"kind"` // commit | test | file | review | target
	Ref   string `json:"ref"`
	Label string `json:"label"`
}

// Criterion is one "Done when" line. Only the judge writes its verdict
// (WATCHMAN-07); an owner's edit of the text makes a new, open criterion.
type Criterion struct {
	ID       int64      `json:"id"`
	Pos      int        `json:"pos"`
	Text     string     `json:"text"`
	Verdict  string     `json:"verdict"` // open | met | not_met
	Why      string     `json:"why"`
	Evidence []Evidence `json:"evidence"`
	JudgedAt *time.Time `json:"judged_at"`
	// Uncheckable: the judge found that nothing could settle the text, so the
	// verdict stays open until it is reworded or removed.
	Uncheckable bool `json:"uncheckable"`
	// rewriteCardRev is the revision a check-in's last card with another text
	// for it was filed at, 0 without one (MarkRewriteCardTx).
	rewriteCardRev int
}

// Goal is a target's goal with its criteria in order.
type Goal struct {
	TargetID      int64       `json:"target_id"`
	Goal          string      `json:"goal"`
	Revision      int         `json:"revision"`
	UpdatedAt     time.Time   `json:"updated_at"`
	UpdatedBy     string      `json:"updated_by"` // owner_ui | owner_chat | owner_phone | orchestrator | watchman_start
	Criteria      []Criterion `json:"criteria"`
	JudgeDueAt    *time.Time  `json:"judge_due_at"`
	JudgedAt      *time.Time  `json:"judged_at"`
	ReachedAt     *time.Time  `json:"reached_at"`
	JudgeFailures int         `json:"judge_failures"`
	JudgeRuns     int         `json:"judge_runs"` // a count only: nothing limits the runs

	judgeRunsDay string // the local date JudgeRuns counts
}

// JudgeDay is now's local date, as judge_runs_day keeps it.
func JudgeDay(now time.Time) string { return now.Local().Format(time.DateOnly) }

// JudgeRunsOn is how many judge runs the goal had on now's local day.
func (g Goal) JudgeRunsOn(now time.Time) int {
	if g.judgeRunsDay != JudgeDay(now) {
		return 0
	}
	return g.JudgeRuns
}

// SetRequest replaces a target's goal and its whole criteria list. Revision
// is the one the caller read; 0 for a target without a goal.
type SetRequest struct {
	TargetID int64
	Goal     string
	Criteria []string
	By       string // Goal.UpdatedBy
	Revision int
	// DraftedFrom is the target whose draft filled the sheet, 0 = typed. A
	// new goal (Revision 0) drafted from its own target notes it on the
	// owner_edit events of its criteria (DraftedFromEvidence); anything else
	// is ignored.
	DraftedFrom int64
	// DraftedCriteria are the criteria the draft wrote (trimmed on use): only
	// those carry the draft mark, not one the owner typed next to them. Nil
	// (a client older than the list) marks every new criterion.
	DraftedCriteria []string
	// StartTurn is the start turn's one rewrite of the goal and its criteria
	// (spec 2026-12-29-watchman-manager D20): the goal and the events of its
	// new criteria are written by startTurnBy, whatever By says, so no reader
	// takes them for the owner's words.
	StartTurn bool
}

// startTurnBy is the writer of the start turn's rewrite, in updated_by and in
// watchman_criterion_events.by.
const startTurnBy = "watchman_start"

func stamp(t time.Time) string { return t.UTC().Format(time.RFC3339) }

// Get reads targetID's goal; sql.ErrNoRows (wrapped) when it has none.
func Get(ctx context.Context, d *db.DB, targetID int64) (Goal, error) {
	// One snapshot: the criteria belong to the revision read with them.
	tx, err := d.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return Goal{}, fmt.Errorf("reading the goal of target %d: %w", targetID, err)
	}
	defer func() { _ = tx.Rollback() }()
	return GetTx(ctx, tx, targetID)
}

// GetTx is Get inside the caller's transaction.
func GetTx(ctx context.Context, tx *sql.Tx, targetID int64) (Goal, error) {
	g, err := readGoal(ctx, tx, targetID)
	if err != nil {
		return Goal{}, fmt.Errorf("reading the goal of target %d: %w", targetID, err)
	}
	return g, nil
}

// ShownGoalTarget is the target whose goal session sessionID on targetID
// works under, as the Mac and the phone show it: the nearest target with a
// goal from targetID up when the session is handed over by its own row or
// with its parent (db.WatchmanSessionRowCovers), an armed target (targetID
// itself or an ancestor) covers it, or that goal is reached (reaching it
// deletes the arming, and its card stays shown); otherwise targetID. A
// session that moved to a task under its goal keeps it, and a session that is
// no parent of it covers it never; sessionID 0 has none. It mirrors shownGoalTarget in
// WatchtowerDesktop/Sources/WatchtowerCore/Database/Queries/WatchmanGoalQueries.swift
// step for step; a parent cycle ends the walk.
func ShownGoalTarget(ctx context.Context, q db.Querier, sessionID, targetID int64) (int64, error) {
	visited := map[int64]bool{}
	var nearest int64
	covered, err := db.WatchmanSessionRowCovers(ctx, q, sessionID)
	if err != nil {
		return 0, err //nolint:wrapcheck // wrapped in db
	}
	for id, ok := targetID, true; ok && !visited[id]; {
		visited[id] = true
		var hasGoal, reached, armed bool
		var parent sql.NullInt64
		err := q.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM watchman_goals WHERE target_id = ?1),
			EXISTS (SELECT 1 FROM watchman_goals WHERE target_id = ?1 AND reached_at IS NOT NULL),
			EXISTS (SELECT 1 FROM watchman_arming WHERE scope = 'target' AND ref_id = ?1),
			(SELECT parent_id FROM targets WHERE id = ?1)`, id).Scan(&hasGoal, &reached, &armed, &parent)
		if err != nil {
			return 0, fmt.Errorf("reading the goal shown for target %d: %w", targetID, err)
		}
		if nearest == 0 && hasGoal {
			nearest = id
			covered = covered || reached
		}
		covered = covered || armed
		id, ok = parent.Int64, parent.Valid
	}
	if covered && nearest != 0 {
		return nearest, nil
	}
	return targetID, nil
}

func readGoal(ctx context.Context, tx *sql.Tx, targetID int64) (Goal, error) {
	g := Goal{TargetID: targetID, Criteria: []Criterion{}}
	var updated string
	var due, judged, reached, day sql.NullString
	err := tx.QueryRowContext(ctx, `SELECT goal, revision, updated_at, updated_by, judge_due_at, judged_at, reached_at, judge_failures, judge_runs, judge_runs_day
		FROM watchman_goals WHERE target_id = ?`, targetID).
		Scan(&g.Goal, &g.Revision, &updated, &g.UpdatedBy, &due, &judged, &reached, &g.JudgeFailures, &g.JudgeRuns, &day)
	if err != nil {
		return Goal{}, err
	}
	if g.UpdatedAt, err = time.Parse(time.RFC3339, updated); err != nil {
		return Goal{}, err
	}
	for _, f := range []struct {
		to   **time.Time
		from sql.NullString
	}{{&g.JudgeDueAt, due}, {&g.JudgedAt, judged}, {&g.ReachedAt, reached}} {
		if *f.to, err = optionalTime(f.from); err != nil {
			return Goal{}, err
		}
	}
	g.judgeRunsDay = day.String
	rows, err := tx.QueryContext(ctx, `SELECT id, pos, text, verdict, why, evidence, judged_at, uncheckable, rewrite_card_rev
		FROM watchman_criteria WHERE target_id = ? ORDER BY pos`, targetID)
	if err != nil {
		return Goal{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var c Criterion
		var evidence string
		var judged sql.NullString
		if err := rows.Scan(&c.ID, &c.Pos, &c.Text, &c.Verdict, &c.Why, &evidence, &judged, &c.Uncheckable, &c.rewriteCardRev); err != nil {
			return Goal{}, err
		}
		if err := json.Unmarshal([]byte(evidence), &c.Evidence); err != nil {
			return Goal{}, fmt.Errorf("evidence of criterion %d: %w", c.ID, err)
		}
		if c.JudgedAt, err = optionalTime(judged); err != nil {
			return Goal{}, err
		}
		g.Criteria = append(g.Criteria, c)
	}
	return g, rows.Err()
}

func optionalTime(s sql.NullString) (*time.Time, error) {
	if !s.Valid {
		return nil, nil
	}
	t, err := time.Parse(time.RFC3339, s.String)
	if err != nil {
		return nil, err
	}
	return &t, nil
}

// normalize trims the goal and the criteria, drops blank criteria and
// refuses what Set refuses without reading the database: ErrEmpty,
// ErrDuplicateCriterion (exact text, case kept), a limit passed or a NUL
// (the Desktop reads a text up to its first NUL).
func normalize(goal string, criteria []string) (string, []string, error) {
	goal = strings.TrimSpace(goal)
	seen := map[string]bool{}
	var kept []string
	for _, c := range criteria {
		c = strings.TrimSpace(c)
		if c == "" {
			continue
		}
		if seen[c] {
			return "", nil, fmt.Errorf("%w: %s", ErrDuplicateCriterion, c)
		}
		if n := utf8.RuneCountInString(c); n > maxCriterionRunes {
			return "", nil, fmt.Errorf("a criterion has %d characters, at most %d are kept", n, maxCriterionRunes)
		}
		seen[c] = true
		kept = append(kept, c)
	}
	if goal == "" || len(kept) == 0 {
		return "", nil, ErrEmpty
	}
	if strings.ContainsRune(goal+strings.Join(kept, ""), 0) {
		return "", nil, errors.New("the goal or a criterion contains a NUL character")
	}
	if n := utf8.RuneCountInString(goal); n > maxGoalRunes {
		return "", nil, fmt.Errorf("the goal has %d characters, at most %d are kept", n, maxGoalRunes)
	}
	if len(kept) > maxCriteria {
		return "", nil, fmt.Errorf("%d criteria, at most %d are kept", len(kept), maxCriteria)
	}
	return goal, kept, nil
}

// Set is SetTx in its own transaction, now.
func Set(ctx context.Context, d *db.DB, r SetRequest) (Goal, error) {
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return Goal{}, fmt.Errorf("setting the goal of target %d: %w", r.TargetID, err)
	}
	defer func() { _ = tx.Rollback() }()
	g, err := SetTx(tx, r, time.Now())
	if err != nil {
		return Goal{}, err
	}
	if err := tx.Commit(); err != nil {
		return Goal{}, fmt.Errorf("setting the goal of target %d: %w", r.TargetID, err)
	}
	return g, nil
}

// SetTx writes the goal and replaces the criteria list inside tx: ErrStale
// when the stored revision is not r.Revision, else the refusals of
// normalize. A criterion whose text is unchanged keeps its row, and with it the
// verdict, the judge's uncheckable mark and the tasks it waits for; any other
// is a new row without them, and starts open with an owner_edit event (watchman_start for the
// start turn's rewrite, which also leaves start_wrote_at, so it is the only one:
// no other write clears that mark). Every write bumps the revision, clears
// reached_at and makes the judge due; the owner's own write gets its run even
// when the day's runs are used up.
func SetTx(tx *sql.Tx, r SetRequest, now time.Time) (Goal, error) {
	goal, criteria, err := normalize(r.Goal, r.Criteria)
	if err != nil {
		return Goal{}, err
	}
	openedBy := "owner_edit"
	if r.StartTurn {
		r.By, openedBy = startTurnBy, startTurnBy
	}
	if err := setGoal(tx, r, goal, now); err != nil {
		return Goal{}, err
	}
	if err := setCriteria(tx, r.TargetID, criteria, openedBy, r.openedEvidence, now); err != nil {
		return Goal{}, fmt.Errorf("setting the criteria of target %d: %w", r.TargetID, err)
	}
	if err := MarkJudgeDue(tx, r.TargetID, now); err != nil {
		return Goal{}, err
	}
	return GetTx(context.Background(), tx, r.TargetID)
}

// openedEvidence is the evidence of a new criterion's owner_edit event: the
// draft mark for a criterion of a new goal drafted from its own target, when
// the draft wrote it.
func (r SetRequest) openedEvidence(text string) string {
	if r.Revision != 0 || r.DraftedFrom == 0 || r.DraftedFrom != r.TargetID {
		return "[]"
	}
	if r.DraftedCriteria != nil && !slices.ContainsFunc(r.DraftedCriteria, func(c string) bool { return strings.TrimSpace(c) == text }) {
		return "[]"
	}
	return draftedFromEvidence(r.TargetID)
}

// atRevision is ErrStale unless targetID's goal is at revision (0 = it has
// none).
func atRevision(q Querier, targetID int64, revision int) error {
	var stored int
	err := q.QueryRow(`SELECT COALESCE(g.revision, 0) FROM targets t LEFT JOIN watchman_goals g ON g.target_id = t.id WHERE t.id = ?`,
		targetID).Scan(&stored)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return fmt.Errorf("target %d does not exist: %w", targetID, err)
	case err != nil:
		return fmt.Errorf("reading the goal of target %d: %w", targetID, err)
	case stored != revision:
		return ErrStale
	}
	return nil
}

// setGoal is the compare-and-set of the goal row on r.Revision.
func setGoal(tx *sql.Tx, r SetRequest, goal string, now time.Time) error {
	if err := atRevision(tx, r.TargetID, r.Revision); err != nil {
		return err
	}
	wrote := ""
	if r.StartTurn {
		wrote = stamp(now)
	}
	// A new row carries on above a cleared goal's revision (ClearTx).
	_, err := tx.Exec(`INSERT INTO watchman_goals (target_id, goal, updated_at, updated_by, start_wrote_at, revision) VALUES (?1, ?2, ?3, ?4, ?5,
			1 + COALESCE((SELECT revision FROM watchman_cleared_goals WHERE target_id = ?1), 0))
		ON CONFLICT(target_id) DO UPDATE SET goal = excluded.goal, updated_at = excluded.updated_at,
			updated_by = excluded.updated_by, revision = revision + 1, reached_at = NULL,
			start_wrote_at = CASE start_wrote_at WHEN '' THEN excluded.start_wrote_at ELSE start_wrote_at END`,
		r.TargetID, goal, stamp(now), r.By, wrote)
	if err != nil {
		return fmt.Errorf("setting the goal of target %d: %w", r.TargetID, err)
	}
	return nil
}

// ClearTx takes the target's goal away (its criteria cascade; the events
// are the daemon upkeep's to prune) while it is at revision and no start turn
// rewrote it, else ErrStale: a rewrite is a change since the hand-over, and its
// mark (start_wrote_at) must not go with the row.
// The revision is kept, so a goal set again starts above it. The goal's chat
// and its queued drafts go too, as trigger targets_watchman_chat_ad drops
// them with the target: one conversation per goal. The goal's chat is one
// opened at or after the goal's last write — its birth for the one caller,
// the orchestrator's undo of a first goal nothing changed since (updated_at
// has whole seconds, so a chat opened in that second just before counts as
// the goal's). An older chat (opened before any goal: watchman_chat_start, a
// session armed without one) is not the goal's and stays whole, with its
// drafts. It answers the ids of the chats it deleted: the caller removes
// their file folders after its commit (#3014 F1; this package cannot reach
// chatstore).
func ClearTx(ctx context.Context, tx *sql.Tx, targetID int64, revision int) (convs []int64, err error) {
	var updated string
	err = tx.QueryRowContext(ctx, `DELETE FROM watchman_goals WHERE target_id = ? AND revision = ? AND start_wrote_at = ''
		RETURNING updated_at`,
		targetID, revision).Scan(&updated)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrStale
	}
	if err != nil {
		return nil, fmt.Errorf("clearing the goal of target %d: %w", targetID, err)
	}
	born, err := time.Parse(time.RFC3339, updated)
	if err != nil {
		return nil, fmt.Errorf("clearing the goal of target %d: %w", targetID, err)
	}
	// Its messages and attachment rows cascade (conversation_id ON DELETE
	// CASCADE); the files stay on disk for the caller.
	if convs, err = deleteGoalChatsTx(ctx, tx, targetID, born); err != nil {
		return nil, err
	}
	// The drafts of every chat but the older ones kept (a draft's key ends
	// in its conversation id).
	if _, err := tx.ExecContext(ctx, `DELETE FROM chat_queued_drafts
		WHERE substr(surface_key, 1, length('watchman_goal.' || ?1 || '.')) = 'watchman_goal.' || ?1 || '.'
		AND substr(surface_key, length('watchman_goal.' || ?1 || '.') + 1) NOT IN (
			SELECT CAST(id AS TEXT) FROM chat_conversations WHERE context_type = ?2 AND context_id = CAST(?1 AS TEXT))`,
		targetID, db.WatchmanGoalContextType); err != nil {
		return nil, fmt.Errorf("ending the chat of target %d's goal: %w", targetID, err)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO watchman_cleared_goals (target_id, revision) VALUES (?, ?)
		ON CONFLICT(target_id) DO UPDATE SET revision = excluded.revision`, targetID, revision); err != nil {
		return nil, fmt.Errorf("keeping the revision of target %d's goal: %w", targetID, err)
	}
	return convs, nil
}

// deleteGoalChatsTx deletes target's Watchman chats opened at or after born
// and answers their ids.
func deleteGoalChatsTx(ctx context.Context, tx *sql.Tx, targetID int64, born time.Time) ([]int64, error) {
	rows, err := tx.QueryContext(ctx, `DELETE FROM chat_conversations WHERE context_type = ? AND context_id = CAST(? AS TEXT)
		AND created_at >= ? RETURNING id`, db.WatchmanGoalContextType, targetID, float64(born.Unix()))
	if err != nil {
		return nil, fmt.Errorf("ending the chat of target %d's goal: %w", targetID, err)
	}
	defer func() { _ = rows.Close() }()
	var convs []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("ending the chat of target %d's goal: %w", targetID, err)
		}
		convs = append(convs, id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("ending the chat of target %d's goal: %w", targetID, err)
	}
	if err := rows.Close(); err != nil {
		return nil, fmt.Errorf("ending the chat of target %d's goal: %w", targetID, err)
	}
	return convs, nil
}

// setCriteria replaces the list; a new criterion's event is by's and carries
// the evidence (JSON) opened gives for its text.
func setCriteria(tx *sql.Tx, targetID int64, criteria []string, by string, opened func(text string) string, now time.Time) error {
	// Out of the way of UNIQUE (target_id, pos); what stays negative is gone
	// from the list.
	if _, err := tx.Exec(`UPDATE watchman_criteria SET pos = -1 - pos WHERE target_id = ?`, targetID); err != nil {
		return err
	}
	for pos, text := range criteria {
		res, err := tx.Exec(`UPDATE watchman_criteria SET pos = ? WHERE target_id = ? AND text = ?`, pos, targetID, text)
		if err != nil {
			return err
		}
		kept, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if kept > 0 {
			continue
		}
		// The id is above every id the events know, not only the live rows:
		// a reused one would show a removed criterion's history as this one's.
		var id int64
		if err := tx.QueryRow(`INSERT INTO watchman_criteria (id, target_id, pos, text)
			SELECT 1 + MAX(COALESCE((SELECT MAX(id) FROM watchman_criteria), 0),
				COALESCE((SELECT MAX(criterion_id) FROM watchman_criterion_events), 0)), ?, ?, ?
			RETURNING id`, targetID, pos, text).Scan(&id); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO watchman_criterion_events (target_id, criterion_id, at, verdict, evidence, by)
			VALUES (?, ?, ?, 'open', ?, ?)`, targetID, id, stamp(now), opened(text), by); err != nil {
			return err
		}
	}
	_, err := tx.Exec(`DELETE FROM watchman_criteria WHERE target_id = ? AND pos < 0`, targetID)
	return err
}
