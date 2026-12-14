package orchestrator

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"watchtower/internal/db"
	"watchtower/internal/tools"
	"watchtower/internal/watchman"
	"watchtower/internal/watchmangoal"
)

// The codes of a typed refusal, and the screen it opens.
const (
	RefusedMergeUnset   = "merge_unset"   // the project has not chosen who merges
	RefusedReviewsUnset = "reviews_unset" // nor who approves the design, the spec and the plan
	RefusedStale        = "stale"         // the row moved between the read and the write

	OpenSetupCard    = "setup_card"    // the chat's setup card: who merges and who approves
	OpenProjectSetup = "project_setup" // Project setup's Watchman section
)

// Refusal is a write the tool refused with a code the chat acts on: the
// failed action row carries it as its result (tools.ResultError), Line as its
// error.
type Refusal struct {
	Code string `json:"refused"`
	Open string `json:"open,omitempty"`
	Line string `json:"line"`
}

func (r *Refusal) Error() string      { return r.Line }
func (r *Refusal) FailureResult() any { return r }

// handOverResult is what hand_over, take_back and set_goal return: Line,
// the feed's sentence; UndoUntil, how long a take-back can be undone.
type handOverResult struct {
	Line      string     `json:"line"`
	SessionID int64      `json:"session_id,omitempty"`
	TargetID  int64      `json:"target_id,omitempty"`
	Revision  int        `json:"revision,omitempty"`
	TakenAt   *time.Time `json:"taken_at,omitempty"`
	UndoUntil *time.Time `json:"undo_until,omitempty"`
}

// handOverReady is D22: a hand-over from the chat needs the project's own
// choice of who merges and who approves each document; a default does not
// count. It returns the saved auto_merge, which the hand-over writes back
// should the row go meanwhile.
func handOverReady(q db.Querier, wb int64) (string, error) {
	s, err := db.WatchmanEffectiveSettings(q, wb)
	if err != nil {
		return "", err //nolint:wrapcheck // names the workbench
	}
	merge := s.Values["auto_merge"]
	mergeUnset := merge.Source != "project"
	for _, key := range []string{"review_design", "review_spec", "review_plan"} {
		if s.Values[key].Source != "project" {
			return "", reviewsRefusal(mergeUnset)
		}
	}
	if mergeUnset {
		return "", &Refusal{Code: RefusedMergeUnset, Open: OpenSetupCard, Line: "Choose who merges first"}
	}
	return merge.Value, nil
}

// handOverReadyFor is handOverReady for a hand-over of session: a session
// armed already (its own row, or through an armed target) is not asked
// (checkpoints C7: saving its goal is no new arming). merge is the saved
// auto_merge, nil when there is none to write back.
func handOverReadyFor(ctx context.Context, q db.Querier, wb, session int64) (merge *string, err error) {
	saved, err := handOverReady(q, wb)
	var r *Refusal
	if !errors.As(err, &r) {
		if err != nil {
			return nil, err
		}
		return &saved, nil
	}
	armings, aerr := db.WatchmanSessionArmings(ctx, q)
	if aerr != nil {
		return nil, aerr //nolint:wrapcheck // wrapped in db
	}
	if _, armed := armings[session]; armed {
		return nil, nil
	}
	return nil, err
}

// reviewsRefusal asks for the review choices: on the setup card while who
// merges is unset too, else in Project setup.
func reviewsRefusal(mergeUnset bool) *Refusal {
	open := OpenProjectSetup
	if mergeUnset {
		open = OpenSetupCard
	}
	return &Refusal{Code: RefusedReviewsUnset, Open: open, Line: db.ErrReviewsUnset.Error()}
}

func staleRefusal(id int64) *Refusal {
	return &Refusal{Code: RefusedStale, Line: fmt.Sprintf("#%d changed meanwhile — say it again", id)}
}

type handOverArgs struct {
	SessionID int64    `json:"session_id" jsonschema:"the project's agent session"`
	Goal      string   `json:"goal,omitempty" jsonschema:"what the session is to reach; empty = its target's goal"`
	Criteria  []string `json:"criteria,omitempty" jsonschema:"how to tell it is reached; empty = its target's criteria"`
	Reason    string   `json:"reason"`
}

func trimCriteria(c []string) []string {
	out := make([]string, 0, len(c))
	for _, s := range c {
		if s = strings.TrimSpace(s); s != "" {
			out = append(out, s)
		}
	}
	return out
}

func handOverTool(deps ToolDeps) *tools.Tool {
	return writeTool("hand_over",
		"Hand a session of this project over to the Watchman with a goal and its criteria; it then decides for the session. The project's first hand-over turns Watchman learning and Agent analytics on. To change the goal of a session the Watchman already has, use set_goal, never hand_over: hand_over arms, so it would hand back a session the owner took back.",
		deps,
		func(a *handOverArgs) error {
			if err := needReason(&a.Reason); err != nil {
				return err
			}
			if a.SessionID <= 0 {
				return errors.New("session_id is required")
			}
			a.Goal, a.Criteria = strings.TrimSpace(a.Goal), trimCriteria(a.Criteria)
			return nil
		},
		func(ctx context.Context, d *db.DB, a handOverArgs, wb int64) error {
			_, err := sessionIn(ctx, d, wb, a.SessionID)
			return err
		},
		func(ctx context.Context, d *db.DB, deps ToolDeps, a handOverArgs, call tools.Call) (any, error) {
			merge, err := handOverReadyFor(ctx, d, call.Binding.WorkbenchID, a.SessionID)
			if err != nil {
				return nil, err
			}
			line, err := handOverSession(ctx, d, deps, call, a.SessionID, a.Goal, a.Criteria, merge)
			if err != nil {
				return nil, err
			}
			return handOverResult{Line: fmt.Sprintf("Handed #%d over to the Watchman", a.SessionID) + line, SessionID: a.SessionID}, nil
		})
}

// handOverSession hands session over: it reads the session's target and its
// stored goal in one read (an omitted goal or criteria are the stored ones),
// calls HandOver once, then writes the undo row and wakes the learner when
// the hand-over turned Watchman on. It returns what to add to the action's
// line: the turn-on, the learning estimate, the arming effects' warnings.
func handOverSession(ctx context.Context, d *db.DB, deps ToolDeps, call tools.Call, session int64,
	goal string, criteria []string, merge *string) (string, error) {
	wb := call.Binding.WorkbenchID
	target, stored, from, err := readHandOver(ctx, d, session)
	if err != nil {
		return "", err
	}
	inherited := false
	if goal == "" {
		goal, inherited = stored.Goal, true
	}
	if len(criteria) == 0 {
		inherited = true
		for _, c := range stored.Criteria {
			criteria = append(criteria, c.Text)
		}
	}
	hd := deps.HandOver
	hd.DB = d
	// Read again under the write lock: the session is still this project's,
	// and the choices are still saved unless the session is armed now (one
	// that lost its coverage since the check is asked as any new arming). A
	// removed auto_merge is written back from merge, when there is one; a
	// goal copied from an ancestor is still that ancestor's, at its revision.
	hd.Check = func(tx *sql.Tx) error {
		if err := sessionInTx(ctx, tx, wb, session); err != nil {
			return err
		}
		if inherited && from.target != 0 {
			if err := sameShownGoal(ctx, tx, target, from); err != nil {
				return err
			}
		}
		_, err := handOverReadyFor(ctx, tx, wb, session)
		var r *Refusal
		if errors.As(err, &r) && r.Code == RefusedMergeUnset && merge != nil {
			return nil
		}
		return err
	}
	res, err := watchmangoal.HandOver(ctx, hd, watchmangoal.HandOverRequest{
		SessionID: session, TargetID: target, Goal: goal, Criteria: criteria,
		AutoMerge: merge, Origin: "orchestrator", Revision: stored.Revision,
	})
	switch {
	case errors.Is(err, watchmangoal.ErrStale):
		return "", staleRefusal(session)
	case errors.Is(err, watchmangoal.ErrReviewsUnset):
		// A choice went between the check and the write: ask again where
		// the check would now.
		if _, again := handOverReady(d, wb); again != nil {
			var r *Refusal
			if errors.As(again, &r) && r.Code == RefusedReviewsUnset {
				return "", r
			}
		}
		return "", reviewsRefusal(false)
	case err != nil:
		return "", err //nolint:wrapcheck // HandOver's errors are worded for the owner
	}
	var line strings.Builder
	if err := writeUndo(d, call.ActionID, "hand_over",
		map[string]any{"session_id": session, "target_id": target, "revision": stored.Revision},
		map[string]any{"session_id": session, "target_id": res.TargetID, "revision": res.Goal.Revision,
			"arming_inserted": res.ArmingInserted, "armed_at": res.ArmedAt.UTC()}); err != nil {
		fmt.Fprintf(&line, ". It cannot be undone from the chat: %v", err)
	}
	if res.TurnedOn.Watchman {
		wake(deps.WakeLearner)
	}
	line.WriteString(turnOnLine(ctx, d, hd.Git, wb, res.TurnedOn))
	line.WriteString(syncLine(res.Sync, session))
	return line.String(), nil
}

// goalSource is the ancestor a copied goal came from, at the revision read;
// zero = the goal is the target's own, or there is none.
type goalSource struct {
	target   int64
	revision int
}

// readHandOver is the session's target (0 = none) and that target's stored
// goal (zero = none), in one read; a session gone or being deleted is not
// found. Without a goal of its own, a session an armed ancestor covers works
// under the goal the Mac and the phone show (watchmangoal.ShownGoalTarget):
// its text and criteria come back, at revision 0, so the hand-over stores
// them on the session's own target, with the ancestor and revision they came
// from.
func readHandOver(ctx context.Context, d *db.DB, session int64) (int64, watchmangoal.Goal, goalSource, error) {
	tx, err := d.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return 0, watchmangoal.Goal{}, goalSource{}, fmt.Errorf("reading #%d: %w", session, err)
	}
	defer func() { _ = tx.Rollback() }()
	var target sql.NullInt64
	if err := tx.QueryRowContext(ctx, `SELECT target_id FROM terminal_sessions WHERE id = ? AND `+db.NotDeletingSQL, session).Scan(&target); errors.Is(err, sql.ErrNoRows) {
		return 0, watchmangoal.Goal{}, goalSource{}, notFound("session", session) // gone or being deleted since the check
	} else if err != nil {
		return 0, watchmangoal.Goal{}, goalSource{}, fmt.Errorf("reading #%d: %w", session, err)
	}
	if !target.Valid {
		return 0, watchmangoal.Goal{}, goalSource{}, nil
	}
	shown, err := watchmangoal.ShownGoalTarget(ctx, tx, target.Int64)
	if err != nil {
		return 0, watchmangoal.Goal{}, goalSource{}, err //nolint:wrapcheck // names the target
	}
	g, err := watchmangoal.GetTx(ctx, tx, shown)
	if errors.Is(err, sql.ErrNoRows) {
		return target.Int64, watchmangoal.Goal{}, goalSource{}, nil
	}
	if err != nil {
		return 0, watchmangoal.Goal{}, goalSource{}, err //nolint:wrapcheck // names the target
	}
	if shown == target.Int64 {
		return target.Int64, g, goalSource{}, nil
	}
	if g.ReachedAt != nil {
		// Shown because it is reached, not because it covers the session:
		// a finished goal is never the one handed over.
		return target.Int64, watchmangoal.Goal{}, goalSource{}, nil
	}
	// A copy: the own target has none, revision 0.
	return target.Int64, watchmangoal.Goal{Goal: g.Goal, Criteria: g.Criteria}, goalSource{target: shown, revision: g.Revision}, nil
}

// sameShownGoal is watchmangoal.ErrStale unless the goal target shows is
// still from's, at from's revision and not reached, read in tx: a copied
// goal is never one the owner changed, or one reached, meanwhile.
func sameShownGoal(ctx context.Context, tx *sql.Tx, target int64, from goalSource) error {
	shown, err := watchmangoal.ShownGoalTarget(ctx, tx, target)
	if err != nil {
		return err //nolint:wrapcheck // names the target
	}
	if shown != from.target {
		return watchmangoal.ErrStale
	}
	g, err := watchmangoal.GetTx(ctx, tx, shown)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && (g.Revision != from.revision || g.ReachedAt != nil)) {
		return watchmangoal.ErrStale
	}
	return err //nolint:wrapcheck // names the target
}

// turnOnLine says what the first hand-over turned on, with the learning
// estimate when it can be read.
func turnOnLine(ctx context.Context, d *db.DB, git watchman.GitRunner, wb int64, on watchmangoal.TurnedOn) string {
	var s string
	switch {
	case on.Watchman && on.Analytics:
		s = ". Watchman learning and Agent analytics are on for this project"
	case on.Watchman:
		s = ". Watchman learning is on for this project"
	case on.Analytics:
		s = ". Agent analytics is on for this project"
	default:
		return ""
	}
	if !on.Watchman {
		return s
	}
	if git == nil {
		git = watchman.ExecGit
	}
	if est, err := watchman.Estimate(ctx, d, git, wb); err == nil {
		s += fmt.Sprintf("; ~%d decisions to learn from first", est.Decisions)
	}
	return s
}

// syncLine is what the arming effects could not do; the hand-over stands.
// armed is the session just handed over (0 = none): its folder without the
// git guard, or the guard's state unread, is said too.
func syncLine(r watchmangoal.SyncResult, armed int64) string {
	var s string
	for _, w := range []string{r.SidecarError, r.HooksWarning} {
		if w = strings.TrimSpace(w); w != "" {
			s += ". " + w
		}
	}
	if armed != 0 && (r.HooksUnknown || r.Hooks[armed] == watchmangoal.HooksFailed) {
		s += fmt.Sprintf(". Watchman's git guard is not set up in #%d's folder yet — the daemon tries again at its next cycle", armed)
	}
	return s
}

// withTxContext runs fn in one write transaction opened with ctx: a ctx
// cancelled before the commit rolls it back.
func withTxContext(ctx context.Context, d *db.DB, fn func(tx *sql.Tx) error) error {
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("beginning transaction: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit() //nolint:wrapcheck // the commit's own error
}

// writeUndo stores the action's undo row right after its self-committing
// write.
func writeUndo(d *db.DB, action int64, kind string, before, after any) error {
	b, err := json.Marshal(before)
	if err != nil {
		return err //nolint:wrapcheck // a map of ids and strings always marshals
	}
	a, err := json.Marshal(after)
	if err != nil {
		return err //nolint:wrapcheck // as above
	}
	return db.InsertOrchestratorUndo(d, db.OrchestratorUndo{ActionID: action, Kind: kind, BeforeJSON: string(b), AfterJSON: string(a)})
}

func takeBackTool(deps ToolDeps) *tools.Tool {
	return writeTool("take_back",
		"Take a session of this project back from the Watchman. It can be undone for a short while.",
		deps, checkSessionArgs, scopeSession,
		func(ctx context.Context, d *db.DB, deps ToolDeps, a sessionArgs, call tools.Call) (any, error) {
			hd := deps.HandOver
			hd.DB = d
			wb := call.Binding.WorkbenchID
			hd.Check = func(tx *sql.Tx) error { return sessionInTx(ctx, tx, wb, a.SessionID) }
			res, err := watchmangoal.TakeBack(ctx, hd, a.SessionID, "orchestrator")
			// Only a session's own row is this tool's to take back.
			var covered *watchmangoal.CoveredError
			if errors.As(err, &covered) {
				return nil, fmt.Errorf("#%d is handed to the Watchman through target #%d — take the target back on its panel",
					a.SessionID, covered.Target)
			}
			if err != nil {
				return nil, err //nolint:wrapcheck // TakeBack names the session
			}
			taken := res.TakenAt.UTC()
			line := fmt.Sprintf("Took #%d back from the Watchman", a.SessionID)
			if res.CoveredBy != 0 {
				line = fmt.Sprintf("Took #%d's own hand-over back; target #%d still hands it to the Watchman — take the target back on its panel",
					a.SessionID, res.CoveredBy)
			}
			out := handOverResult{SessionID: a.SessionID, TakenAt: &taken}
			// A finished session cannot be armed again: no undo then.
			if res.Undoable {
				if err := writeUndo(d, call.ActionID, "take_back",
					map[string]any{"session_id": a.SessionID, "scope": res.Scope, "ref_id": res.RefID, "armed_by": res.ArmedBy},
					map[string]any{"session_id": a.SessionID, "taken_at": taken}); err != nil {
					line += fmt.Sprintf(". It cannot be undone from the chat: %v", err)
				} else {
					until := taken.Add(db.WatchmanTakebackKeep)
					out.UndoUntil = &until
				}
			}
			out.Line = line + syncLine(res.Sync, 0)
			return out, nil
		})
}

type setGoalArgs struct {
	TargetID int64    `json:"target_id" jsonschema:"the project's target"`
	Goal     string   `json:"goal" jsonschema:"what the target is to reach"`
	Criteria []string `json:"criteria" jsonschema:"how to tell it is reached"`
	Reason   string   `json:"reason"`
}

func setGoalTool(deps ToolDeps) *tools.Tool {
	return writeTool("set_goal",
		"Set the Watchman goal and criteria of a target of this project.",
		deps,
		func(a *setGoalArgs) error {
			if err := needReason(&a.Reason); err != nil {
				return err
			}
			if a.TargetID <= 0 {
				return errors.New("target_id is required")
			}
			a.Goal, a.Criteria = strings.TrimSpace(a.Goal), trimCriteria(a.Criteria)
			return nil
		},
		func(ctx context.Context, d *db.DB, a setGoalArgs, wb int64) error {
			return targetIn(ctx, d, wb, a.TargetID)
		},
		runSetGoal)
}

// runSetGoal writes the goal over the revision it read; a goal changed in
// between is read again and written once more, then the owner is asked.
func runSetGoal(ctx context.Context, d *db.DB, deps ToolDeps, a setGoalArgs, call tools.Call) (any, error) {
	for attempt := 0; ; attempt++ {
		before, err := watchmangoal.Get(ctx, d, a.TargetID)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, err //nolint:wrapcheck // names the target
		}
		if deps.HandOver.BeforeWrite != nil {
			if err := deps.HandOver.BeforeWrite(); err != nil {
				return nil, err
			}
		}
		var g watchmangoal.Goal
		// The request's ctx: cancelled before the commit, nothing is written.
		err = withTxContext(ctx, d, func(tx *sql.Tx) error {
			// Read again under the write lock: still this project's target.
			if err := targetIn(ctx, tx, call.Binding.WorkbenchID, a.TargetID); err != nil {
				return err
			}
			if deps.HandOver.InWrite != nil { // a test's seam, as in HandOver
				if err := deps.HandOver.InWrite(); err != nil {
					return err
				}
			}
			var err error
			g, err = watchmangoal.SetTx(tx, watchmangoal.SetRequest{TargetID: a.TargetID, Goal: a.Goal, Criteria: a.Criteria,
				By: "orchestrator", Revision: before.Revision}, time.Now())
			return err
		})
		if errors.Is(err, watchmangoal.ErrStale) {
			if attempt == 0 {
				continue
			}
			return nil, staleRefusal(a.TargetID)
		}
		if err != nil {
			return nil, err //nolint:wrapcheck // Set's errors are worded for the owner
		}
		texts := make([]string, 0, len(before.Criteria))
		for _, c := range before.Criteria {
			texts = append(texts, c.Text)
		}
		line := fmt.Sprintf("Set the goal of #%d", a.TargetID)
		if err := writeUndo(d, call.ActionID, "set_goal",
			map[string]any{"target_id": a.TargetID, "goal": before.Goal, "criteria": texts, "revision": before.Revision},
			map[string]any{"target_id": a.TargetID, "revision": g.Revision}); err != nil {
			line += fmt.Sprintf(". It cannot be undone from the chat: %v", err)
		}
		return handOverResult{Line: line, TargetID: a.TargetID, Revision: g.Revision}, nil
	}
}
