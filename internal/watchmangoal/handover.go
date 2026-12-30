package watchmangoal

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"watchtower/internal/agentkind"
	"watchtower/internal/db"
	"watchtower/internal/watchman"
)

// Deps are the database and the arming effects outside it (the sidecar, the
// git hooks, the daemon nudge: watchmanact.ArmedRoots and SyncArming).
type Deps struct {
	DB *db.DB
	// ArmedRoots is read before the write: the worktrees armed until now.
	ArmedRoots func(ctx context.Context) (map[string]bool, error)
	// Sync runs after the commit, and only then. Nil (as a nil ArmedRoots)
	// is ErrNoArmingSync before any write.
	Sync func(ctx context.Context, armedBefore map[string]bool) SyncResult
	// BeforeWrite (nil = none) runs right before the transaction, after the
	// slow preparation; InWrite (nil = none) is the first thing inside it,
	// with the write lock held. An error of either writes nothing, runs no
	// effect and is returned as it is. InWrite must not wait for anything.
	BeforeWrite, InWrite func() error
	// Check (nil = none) is the caller's own condition, read in the write
	// transaction after InWrite and before any write: an error writes
	// nothing, runs no effect and is returned as it is.
	Check func(tx *sql.Tx) error
	// PlanHolds holds the tasks under root on those their plan names
	// (watchmanact.SetPlanHolds). It runs after the commit of every hand-over
	// and its error is only logged; nil = none.
	PlanHolds func(ctx context.Context, root int64) (int, error)
	// Git is the first hand-over's learning estimate (nil = watchman.ExecGit).
	Git watchman.GitRunner
	// Now is the clock of the arming writes, read inside the transaction
	// (nil = time.Now): a take-back's TakenAt and the undo's time limit.
	Now func() time.Time
}

func (deps Deps) now() time.Time {
	if deps.Now == nil {
		return time.Now()
	}
	return deps.Now()
}

// SyncResult is what the arming effects left behind: the rows are written
// whatever it says, and the daemon's upkeep repairs a failure. ArmedUnknown:
// the rows could not be read back, so a nil Armed does not mean "nothing".
// HooksWarning is a line per repository the guard cannot be installed in,
// whichever armed session it belongs to; Hooks tells them apart.
type SyncResult struct {
	Armed                      []watchman.ArmedEntry
	ArmedUnknown               bool
	SidecarError, HooksWarning string
	// Hooks is the armed sessions without the git guard; HooksUnknown: the
	// armed sessions could not be read, so none got it now.
	Hooks        map[int64]HookProblem
	HooksUnknown bool
}

// HookProblem is why an armed session's folder has no git guard.
type HookProblem string

const (
	HooksUnsupported HookProblem = "unsupported" // its repository cannot have the guard
	HooksFailed      HookProblem = "failed"      // the install failed; the upkeep tries again
)

// HandOverRequest hands SessionID to Watchman with a goal. TargetID is the
// session's target as the caller saw it, 0 = none; any other target by now,
// or none, is ErrStale (revisions count per target, so Revision alone does
// not tell two targets apart). A session on no target gets a new one made
// from the goal.
type HandOverRequest struct {
	SessionID, TargetID int64
	Goal                string
	Criteria            []string
	Instruction         *string // nil = keep the stored one
	// AutoMerge is written only while the project has no setting of its own;
	// a new hand-over on a project without one and without AutoMerge is
	// ErrAutoMergeUnset (checked before the review choices).
	AutoMerge *string
	// Reviews is who approves ("me" or "watchman") by document type ("design",
	// "spec", "plan"), any subset: a new hand-over stores the ones the project
	// has no choice for. One still missing is ErrReviewsUnset, one that
	// differs from the stored choice ErrReviewsChanged.
	Reviews  map[string]string
	Origin   string // owner_ui | owner_phone | cli
	Revision int    // of the goal the caller read; 0 = none
	// OnlyArmed: a goal for a session Watchman already has. Without an arming
	// row of its own by the write it is ErrTakenBack, so an edit never arms.
	OnlyArmed bool
	// DraftedFrom is the target whose draft filled the sheet, 0 = typed or
	// drafted from a session without a target (SetRequest.DraftedFrom).
	DraftedFrom int64
	// DraftedCriteria are the criteria the draft wrote (SetRequest.DraftedCriteria).
	DraftedCriteria []string
}

type HandOverResult struct {
	TargetID      int64
	TargetCreated bool
	// Adopted: the session's own top-level targets moved under a created
	// target, by id. Take back leaves them there.
	Adopted []int64
	Goal    Goal
	// TurnedOn: the first hand-over of the workbench. The caller wakes the
	// learner when Watchman is set.
	TurnedOn TurnedOn
	// ArmingInserted: this hand-over made the session's own arming row;
	// ArmedAt is that row's armed_at after the write (a re-arm keeps it).
	ArmingInserted bool
	ArmedAt        time.Time
	// New: this call handed the session over: it made the arming row, and no
	// arming covered the session before. Told: the session's message with the
	// goal was queued then.
	New, Told bool
	Sync      SyncResult
}

// TakeBackResult is the arming row that was removed.
type TakeBackResult struct {
	Scope   string
	RefID   int64
	ArmedBy string
	TakenAt time.Time
	// CoveredBy is the armed target that still covers the session after the
	// delete, 0 = none: Watchman keeps working on it.
	CoveredBy int64
	// CoveredBySession is the session that covers it through its parents
	// then, 0 = none; read only without CoveredBy.
	CoveredBySession int64
	// Released are the sessions it had replaced whose rows went with it.
	Released []int64
	// Undoable: UndoTakeBack would take the session as it is now (it
	// refuses a finished one).
	Undoable bool
	Sync     SyncResult
}

// origins maps who asked to watchman_arming.armed_by and
// watchman_goals.updated_by (which has no value for the terminal).
var origins = map[string]struct{ armedBy, updatedBy string }{
	"owner_ui":    {"desktop", "owner_ui"},
	"owner_phone": {"phone", "owner_phone"},
	"cli":         {"cli", "owner_ui"},
}

// write runs fn in one transaction between the read of the armed worktrees
// and the arming effects; a failure anywhere before the commit writes
// nothing and runs no effect.
func (deps Deps) write(ctx context.Context, fn func(tx *sql.Tx) error) (SyncResult, error) {
	if deps.ArmedRoots == nil || deps.Sync == nil {
		return SyncResult{}, ErrNoArmingSync
	}
	before, err := deps.ArmedRoots(ctx)
	if err != nil {
		return SyncResult{}, err
	}
	if deps.BeforeWrite != nil {
		if err := deps.BeforeWrite(); err != nil {
			return SyncResult{}, err
		}
	}
	err = deps.DB.WithTx(func(tx *sql.Tx) error {
		if deps.InWrite != nil {
			if err := deps.InWrite(); err != nil {
				return err
			}
		}
		if deps.Check != nil {
			if err := deps.Check(tx); err != nil {
				return err
			}
		}
		return fn(tx)
	})
	if err != nil {
		return SyncResult{}, err
	}
	// The rows are written: a caller that went away (a closed phone link)
	// must not leave the worktree without its hooks.
	return deps.Sync(context.WithoutCancel(ctx), before), nil
}

// session is the live agent session a hand-over or an undo is for.
type session struct {
	workbench        int64
	target, folderID sql.NullInt64
}

func readSession(tx *sql.Tx, id int64) (session, error) {
	var s session
	var kind string
	var workbench sql.NullInt64
	var finished bool
	err := tx.QueryRow(`SELECT kind, project_id, target_id, finished_at IS NOT NULL,
			(SELECT f.id FROM workbench_folders f WHERE f.id = workbench_folder_id AND f.workbench_id = project_id)
		FROM terminal_sessions WHERE id = ? AND `+db.NotDeletingSQL, id).
		Scan(&kind, &workbench, &s.target, &finished, &s.folderID)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return session{}, fmt.Errorf("session %d does not exist: %w", id, err)
	case err != nil:
		return session{}, fmt.Errorf("reading session %d: %w", id, err)
	case kind == "shell" || !workbench.Valid:
		return session{}, ErrSessionNotAgent
	case finished:
		return session{}, ErrSessionFinished
	case agentkind.Kind(kind).Unguarded():
		return session{}, ErrUnguarded
	}
	s.workbench = workbench.Int64
	return s, nil
}

// ErrInstructionNUL refuses an instruction with a NUL character.
var ErrInstructionNUL = errors.New("the instruction contains a NUL character")

// ValidInstruction refuses what neither HandOver nor SetSessionInstruction
// stores as an instruction, before either reads the database.
func ValidInstruction(text string) error {
	if strings.ContainsRune(text, 0) {
		return ErrInstructionNUL
	}
	return nil
}

// Validate refuses what HandOver refuses without reading the database.
func (r HandOverRequest) Validate() error {
	if _, ok := origins[r.Origin]; !ok {
		return fmt.Errorf("unknown hand-over origin %q", r.Origin)
	}
	if r.Instruction != nil {
		if err := ValidInstruction(*r.Instruction); err != nil {
			return err
		}
	}
	if r.AutoMerge != nil {
		if err := db.ValidWatchmanProjectSetting("auto_merge", *r.AutoMerge); err != nil {
			return err
		}
	}
	if _, err := r.reviewsByKey(); err != nil {
		return err
	}
	if r.DraftedFrom < 0 {
		return fmt.Errorf("drafted_from %d is not a target", r.DraftedFrom)
	}
	_, _, err := normalize(r.Goal, r.Criteria)
	return err
}

// reviewsByKey is Reviews by project setting key.
func (r HandOverRequest) reviewsByKey() (map[string]string, error) {
	byKey := make(map[string]string, len(r.Reviews))
	for doc, value := range r.Reviews {
		key, ok := db.WatchmanReviewKeys[doc]
		if !ok {
			return nil, fmt.Errorf("unknown document type %q: design, spec or plan", doc)
		}
		if err := db.ValidWatchmanProjectSetting(key, value); err != nil {
			return nil, err
		}
		byKey[key] = value
	}
	return byKey, nil
}

// HandOver writes the goal, the instruction, the project's merge setting,
// its missing review choices and the arming row in one transaction, then
// runs the arming effects. A session no arming covered before also gets a
// line in the goal chat, in the same transaction, and after the commit the
// list of the goal's tasks there (WriteUnderControl) and a message. An armed
// session keeps its arming row and gets the goal; the review choices are
// neither asked for nor stored then. The first hand-over of a workbench turns
// Watchman and Agent analytics on there in the same transaction. The
// preparation may take long: a session that was armed when it began and was
// taken back since is ErrTakenBack, whoever did it; OnlyArmed also refuses one
// taken back before.
func HandOver(ctx context.Context, deps Deps, r HandOverRequest) (HandOverResult, error) {
	if err := r.Validate(); err != nil {
		return HandOverResult{}, err
	}
	reviews, err := r.reviewsByKey()
	if err != nil {
		return HandOverResult{}, err
	}
	armings, err := db.WatchmanSessionArmings(ctx, deps.DB)
	if err != nil {
		return HandOverResult{}, err
	}
	armed, wasArmed := armings[r.SessionID]
	planned, err := deps.planSession(ctx, r.SessionID)
	if err != nil {
		return HandOverResult{}, err
	}
	title := noteText(planned.title)
	by := origins[r.Origin]
	var res HandOverResult
	res.Sync, err = deps.write(ctx, func(tx *sql.Tx) error {
		now := deps.now()
		s, err := readSession(tx, r.SessionID)
		if err != nil {
			return err
		}
		if s.workbench != planned.workbench {
			return ErrStale // moved since the plan
		}
		if r.OnlyArmed {
			if err := ownArming(tx, r.SessionID); err != nil {
				return err
			}
		}
		if wasArmed {
			if err := stillArmed(tx, r.SessionID, armed); err != nil {
				return err
			}
		}
		// A session without a row of its own gets one below, under an armed
		// target as well: Watchman's limits must hold in it.
		if own, err := hasOwnArming(tx, r.SessionID); err != nil {
			return err
		} else if !own {
			if err := Enforced(ctx, tx, r.SessionID); err != nil {
				return err
			}
		}
		if res.TurnedOn, err = planned.turnOn.WriteTx(tx, now); err != nil {
			return err
		}
		if res.TargetID, res.TargetCreated, res.Adopted, err = handOverTarget(deps.DB, tx, s, r); err != nil {
			return err
		}
		if res.Goal, err = SetTx(tx, SetRequest{TargetID: res.TargetID, Goal: r.Goal, Criteria: r.Criteria, By: by.updatedBy,
			Revision: r.Revision, DraftedFrom: r.DraftedFrom, DraftedCriteria: r.DraftedCriteria}, now); err != nil {
			return err
		}
		if r.AutoMerge != nil {
			if err := setAutoMerge(tx, s.workbench, *r.AutoMerge, now); err != nil {
				return err
			}
		}
		// A new hand-over, whoever asks for it, needs the owner's review
		// choices. Covered when it began is not enough: the session's target
		// may have left the armed subtree since, so the coverage is read
		// again here. One armed only since still needs the choices,
		// but Watchman has the session, so it is not New.
		covered, err := stillCovered(ctx, tx, r.SessionID)
		if err != nil {
			return err
		}
		if !(wasArmed && covered) && !r.OnlyArmed {
			// Who merges first: the hand-over sheet asks it first.
			if err := mergeChosen(tx, s.workbench, nil); err != nil {
				return err
			}
			if err := db.StoreWatchmanReviews(tx, s.workbench, reviews, now); err != nil {
				return err
			}
		}
		if res.ArmingInserted, err = db.ArmWatchmanSetTx(tx, []db.WatchmanArming{{Scope: "session", RefID: r.SessionID, ArmedAt: now, ArmedBy: by.armedBy}}, r.Instruction); err != nil {
			return err
		}
		if res.ArmedAt, err = ownArmedAt(tx, r.SessionID); err != nil {
			return err
		}
		if res.New = res.ArmingInserted && !covered; !res.New {
			return nil
		}
		return writeHandoverLine(tx, res.TargetID, handoverLine(title, len(res.Goal.Criteria)), res.ArmedAt)
	})
	if err != nil {
		return HandOverResult{}, err
	}
	if deps.PlanHolds != nil {
		// On every hand-over, not a new one alone: the next one makes up for a
		// process that died here.
		if _, err := deps.PlanHolds(context.WithoutCancel(ctx), res.TargetID); err != nil {
			log.Printf("watchman: holding the tasks under goal #%d on their plan: %v", res.TargetID, err)
		}
	}
	if res.New {
		// As the effects: a caller that went away does not lose these.
		// The hand-over stands without the list of tasks. A process death here
		// loses the line: the check-in that ends the start turn writes it
		// (finishCheckin in cmd), and a goal whose start is done gets none.
		if err := WriteUnderControl(context.WithoutCancel(ctx), deps.DB, res.TargetID); err != nil {
			log.Printf("watchman: listing the tasks under goal #%d: %v", res.TargetID, err)
		}
		res.Told = deps.tellSession(context.WithoutCancel(ctx), planned.workbench, r.SessionID, res.TargetID)
	}
	return res, nil
}

// SetSessionInstruction writes sessionID's own instruction ("" = none) and
// nothing else: the goal, its revision and reached_at stay as they are, and
// the arming is not touched, so no arming effect runs. A finished session is
// ErrSessionFinished, as for HandOver. A session without an
// arming row of its own inside the write is ErrTakenBack: an instruction
// never lands on a session taken back. Last writer wins against the Mac and
// the terminal, as for any instruction.
func SetSessionInstruction(deps Deps, sessionID int64, text string) error {
	if err := ValidInstruction(text); err != nil {
		return err
	}
	if deps.BeforeWrite != nil {
		if err := deps.BeforeWrite(); err != nil {
			return err
		}
	}
	return deps.DB.WithTx(func(tx *sql.Tx) error {
		if deps.InWrite != nil {
			if err := deps.InWrite(); err != nil {
				return err
			}
		}
		// A finished, deleted or shell session is refused as HandOver
		// refuses it.
		if _, err := readSession(tx, sessionID); err != nil {
			return err
		}
		if err := ownArming(tx, sessionID); err != nil {
			return err
		}
		return db.SetWatchmanInstructionTx(tx, "session", sessionID, text)
	})
}

// ownArming is ErrTakenBack when sessionID has no arming row of its own; an
// armed target above it does not count.
func ownArming(tx *sql.Tx, sessionID int64) error {
	own, err := hasOwnArming(tx, sessionID)
	if err == nil && !own {
		return ErrTakenBack
	}
	return err
}

func hasOwnArming(tx *sql.Tx, sessionID int64) (own bool, err error) {
	err = tx.QueryRow(`SELECT EXISTS (SELECT 1 FROM watchman_arming WHERE scope = 'session' AND ref_id = ?)`, sessionID).Scan(&own)
	if err != nil {
		return false, fmt.Errorf("reading the arming of session %d: %w", sessionID, err)
	}
	return own, nil
}

// ownArmedAt is the armed_at of sessionID's own arming row, read in tx.
func ownArmedAt(tx *sql.Tx, sessionID int64) (time.Time, error) {
	var at string
	if err := tx.QueryRow(`SELECT armed_at FROM watchman_arming WHERE scope = 'session' AND ref_id = ?`, sessionID).Scan(&at); err != nil {
		return time.Time{}, fmt.Errorf("reading the arming of session %d: %w", sessionID, err)
	}
	t, err := time.Parse(time.RFC3339Nano, at)
	if err != nil {
		return time.Time{}, fmt.Errorf("reading the arming of session %d: %w", sessionID, err)
	}
	return t, nil
}

// stillCovered reports whether an arming covers sessionID now, read in tx.
func stillCovered(ctx context.Context, tx *sql.Tx, sessionID int64) (bool, error) {
	armings, err := db.WatchmanSessionArmings(ctx, tx)
	if err != nil {
		return false, err
	}
	_, ok := armings[sessionID]
	return ok, nil
}

// stillArmed is ErrTakenBack when the arming row a covered sessionID is gone,
// or is another one: it was taken back and armed again.
func stillArmed(tx *sql.Tx, sessionID int64, a db.WatchmanSessionArming) error {
	scope, ref := "session", sessionID
	if a.TargetID != 0 {
		scope, ref = "target", a.TargetID
	} else if a.SessionID != 0 { // the row of the session that covers it
		ref = a.SessionID
	}
	var at string
	err := tx.QueryRow(`SELECT armed_at FROM watchman_arming WHERE scope = ? AND ref_id = ?`, scope, ref).Scan(&at)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrTakenBack
	}
	if err != nil {
		return fmt.Errorf("reading the arming of session %d: %w", sessionID, err)
	}
	if now, err := time.Parse(time.RFC3339Nano, at); err != nil || !now.Equal(a.ArmedAt) {
		return ErrTakenBack
	}
	return nil
}

// handOverTarget is the target the goal goes on; the session is bound to it.
// One made here takes the session's own top-level targets under it (adopted),
// so the goal shows the work the session already has.
func handOverTarget(d *db.DB, tx *sql.Tx, s session, r HandOverRequest) (id int64, created bool, adopted []int64, err error) {
	if r.TargetID != s.target.Int64 { // an unbound session reads as 0
		return 0, false, nil, ErrStale
	}
	if s.target.Valid {
		return s.target.Int64, false, nil, nil
	}
	// Read before the new target exists: the binding below links it to the
	// session with a status, which would make it one of its own.
	adopted, err = db.SessionAdoptableTargetsTx(tx, r.SessionID, s.workbench)
	if err != nil {
		return 0, false, nil, err
	}
	ids, err := d.CreateWorkbenchTargetsTx(tx, s.workbench, db.ActorOwner, []db.WorkbenchTargetInput{{Title: strings.TrimSpace(r.Goal), FolderID: s.folderID}})
	if err != nil {
		return 0, false, nil, fmt.Errorf("making a target from the goal: %w", err)
	}
	goal := sql.NullInt64{Int64: ids[0], Valid: true}
	if err := db.SetSessionTargetTx(tx, r.SessionID, goal); err != nil {
		return 0, false, nil, err
	}
	for _, own := range adopted {
		if err := d.MoveWorkbenchTargetTx(tx, s.workbench, own, goal); err != nil {
			return 0, false, nil, fmt.Errorf("moving target %d under the goal: %w", own, err)
		}
	}
	return ids[0], true, adopted, nil
}

// Querier is a *db.DB or a *sql.Tx.
type Querier interface {
	QueryRow(query string, args ...any) *sql.Row
}

// WithoutGoal is the ids of the arming rows that have no goal: a target
// without one, a session on such a target, on none, or gone.
func WithoutGoal(q Querier, rows []db.WatchmanArming) ([]int64, error) {
	var ids []int64
	for _, r := range rows {
		query := `SELECT EXISTS (SELECT 1 FROM watchman_goals WHERE target_id = ?)`
		if r.Scope == "session" {
			query = `SELECT EXISTS (SELECT 1 FROM watchman_goals WHERE target_id =
				(SELECT target_id FROM terminal_sessions WHERE id = ? AND ` + db.NotDeletingSQL + `))`
		}
		var has bool
		if err := q.QueryRow(query, r.RefID).Scan(&has); err != nil {
			return nil, fmt.Errorf("reading the goal of %s %d: %w", r.Scope, r.RefID, err)
		}
		if !has {
			ids = append(ids, r.RefID)
		}
	}
	return ids, nil
}

// WithoutReviews is the ids of the arming rows that would be new hand-overs
// on a workbench without all three review choices. What Watchman already has
// (the row itself, or a session under an armed target) asks for none.
func WithoutReviews(ctx context.Context, q db.Querier, rows []db.WatchmanArming) ([]int64, error) {
	return newHandOversWhere(ctx, q, rows, func(workbench int64) (bool, error) {
		missing, err := db.MissingWatchmanReviews(q, workbench)
		return len(missing) > 0, err
	})
}

// WithoutMergeChoice is the ids of the arming rows that would be new
// hand-overs on a workbench that has not chosen who merges (no auto_merge row
// of its own), as WithoutReviews.
func WithoutMergeChoice(ctx context.Context, q db.Querier, rows []db.WatchmanArming) ([]int64, error) {
	return newHandOversWhere(ctx, q, rows, func(workbench int64) (bool, error) {
		if workbench == 0 {
			return true, nil // without a workbench nobody chose
		}
		// The one row, by its primary key: a row of its own is the
		// project's choice (Source "project" in WatchmanEffectiveSettings).
		var chosen bool
		if err := q.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM watchman_project_settings
			WHERE workbench_id = ? AND key = 'auto_merge')`, workbench).Scan(&chosen); err != nil {
			return false, fmt.Errorf("reading who merges on workbench %d: %w", workbench, err)
		}
		return !chosen, nil
	})
}

// newHandOversWhere is the ids of the rows that would be new hand-overs on a
// workbench (0 = none) lacking says lacks a choice. lacking runs once per
// workbench in one pass: a batch of sessions of one project reads its
// settings once, under the caller's transaction.
func newHandOversWhere(ctx context.Context, q db.Querier, rows []db.WatchmanArming, lacking func(workbench int64) (bool, error)) ([]int64, error) {
	armed, err := db.WatchmanSessionArmings(ctx, q)
	if err != nil {
		return nil, err
	}
	seen := map[int64]bool{} // workbench → lacks
	var ids []int64
	for _, r := range rows {
		if _, ok := armed[r.RefID]; ok && r.Scope == "session" {
			continue
		}
		query := `SELECT project_id, EXISTS (SELECT 1 FROM watchman_arming WHERE scope = 'target' AND ref_id = targets.id) FROM targets WHERE id = ?`
		if r.Scope == "session" {
			query = `SELECT project_id, 0 FROM terminal_sessions WHERE id = ? AND ` + db.NotDeletingSQL
		}
		var workbench sql.NullInt64 // without one nobody chose
		var has bool
		if err := q.QueryRowContext(ctx, query, r.RefID).Scan(&workbench, &has); err != nil {
			return nil, fmt.Errorf("reading the workbench of %s %d: %w", r.Scope, r.RefID, err)
		}
		if has {
			continue
		}
		lacks, ok := seen[workbench.Int64]
		if !ok {
			if lacks, err = lacking(workbench.Int64); err != nil {
				return nil, err
			}
			seen[workbench.Int64] = lacks
		}
		if lacks {
			ids = append(ids, r.RefID)
		}
	}
	return ids, nil
}

func setAutoMerge(tx *sql.Tx, workbench int64, value string, now time.Time) error {
	stored, err := mergeStored(tx, workbench)
	if err != nil || stored {
		return err
	}
	_, err = db.SetWatchmanProjectSetting(tx, workbench, "auto_merge", value, now)
	return err
}

// mergeStored reports whether workbench has an auto_merge row of its own.
func mergeStored(q db.Querier, workbench int64) (bool, error) {
	settings, err := db.WatchmanEffectiveSettings(q, workbench)
	if err != nil {
		return false, err
	}
	return settings.Values["auto_merge"].Source == "project", nil
}

// mergeChosen is ErrAutoMergeUnset when workbench has no auto_merge row of its
// own and given is nil: a new hand-over never arms on the default. HandOver
// reads it in its transaction after the request's AutoMerge was written, so it
// gives none; a row removed after the caller read it counts as missing.
func mergeChosen(q db.Querier, workbench int64, given *string) error {
	stored, err := mergeStored(q, workbench)
	if err != nil {
		return err
	}
	if !stored && given == nil {
		return ErrAutoMergeUnset
	}
	return nil
}

// ReleasedLine names the sessions a Take back released with the one the owner
// named, RestoredLine the ones its Undo gave back; "" = none.
func ReleasedLine(ids []int64) string { return sessionsLine("Released with it: ", ids) }

func RestoredLine(ids []int64) string { return sessionsLine("Back with Watchman too: ", ids) }

func sessionsLine(lead string, ids []int64) string {
	if len(ids) == 0 {
		return ""
	}
	names := make([]string, len(ids))
	for i, id := range ids {
		names[i] = fmt.Sprintf("session %d", id)
	}
	return lead + strings.Join(names, ", ")
}

// TakeBack removes sessionID's arming row, with the rows of the sessions it
// replaced, and keeps a copy for UndoTakeBack in the same transaction, then
// runs the arming effects. An approved branch of theirs that a deleted parent
// left gets no card after it (db.ReleaseHeldMergesTx), and a close of one of
// them that the twin began and did not settle ends there too. A session without
// a row of its own that replaced one with a row is not refused. The goal, the
// criteria and the instruction stay.
func TakeBack(ctx context.Context, deps Deps, sessionID int64, origin string) (TakeBackResult, error) {
	if _, ok := origins[origin]; !ok {
		return TakeBackResult{}, fmt.Errorf("unknown take back origin %q", origin)
	}
	var res TakeBackResult
	sync, err := deps.write(ctx, func(tx *sql.Tx) error {
		a, err := db.DeleteWatchmanArmingTx(tx, "session", sessionID)
		if err != nil {
			return err
		}
		replaced, err := db.ReleaseReplacedSessionsTx(tx, []int64{sessionID})
		if err != nil {
			return err
		}
		if err := db.LiftUncoveredCloses(ctx, tx); err != nil {
			return err
		}
		target, by, err := coveredBy(ctx, tx, sessionID)
		if err != nil {
			return err
		}
		if a == nil {
			switch {
			case len(replaced) > 0:
				a = &db.WatchmanArming{Scope: "session", RefID: sessionID}
			case target != 0 || by != 0:
				return &CoveredError{Session: sessionID, Target: target, By: by}
			default:
				return fmt.Errorf("session %d %w", sessionID, ErrNotArmed)
			}
		}
		res = TakeBackResult{Scope: a.Scope, RefID: a.RefID, ArmedBy: a.ArmedBy, TakenAt: deps.now(),
			CoveredBy: target, CoveredBySession: by, Released: db.ReplacedSessionIDs(replaced)}
		if _, err := readSession(tx, sessionID); err == nil {
			res.Undoable = true
		} else if !errors.Is(err, ErrSessionFinished) && !errors.Is(err, ErrSessionNotAgent) && !errors.Is(err, ErrUnguarded) && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if err := db.ReleaseHeldMergesTx(ctx, tx, append([]int64{sessionID}, res.Released...)); err != nil {
			return err //nolint:wrapcheck // wrapped in db
		}
		return db.SaveWatchmanTakebackTx(tx, sessionID, db.WatchmanTakeback{Scope: a.Scope, RefID: a.RefID, ArmedBy: a.ArmedBy,
			TakenAt: res.TakenAt, ReplacedBy: a.ReplacedBy, Replaced: replaced})
	})
	if err != nil {
		return TakeBackResult{}, err
	}
	res.Sync = sync
	return res, nil
}

// coveredBy is what still lets Watchman act for sessionID, read after the
// session's own row is deleted: the oldest-armed target
// (db.WatchmanCoveringTargetTx, which runs the twin's own lease, live-session
// and start rules over each armed target alone), else the session that covers
// it through its parents. 0, 0 = nothing.
func coveredBy(ctx context.Context, tx *sql.Tx, sessionID int64) (target, session int64, err error) {
	if target, err = db.WatchmanCoveringTargetTx(ctx, tx, sessionID); err != nil || target != 0 {
		return target, 0, err //nolint:wrapcheck // wrapped in db
	}
	session, err = db.WatchmanCoveringSessionTx(ctx, tx, sessionID)
	return 0, session, err //nolint:wrapcheck // wrapped in db
}

// UndoResult is what an Undo of a Take back put back.
type UndoResult struct {
	SyncResult
	// Restored are the replaced sessions Watchman has again with it.
	Restored []int64
}

// UndoTakeBack puts the arming row of the session's last Take back back,
// with a new armed_at and its own armed_by, and with it the rows of the
// replaced sessions whose reason still holds (db.RestoreReplacedSessionsTx),
// then runs the arming effects. It is a restore, not a hand-over: a session
// armed without a goal before goals existed comes back as it was. takenAt is
// the Take back the caller means (TakeBackResult.TakenAt): a newer one is
// ErrStale; zero = the last one.
func UndoTakeBack(ctx context.Context, deps Deps, sessionID int64, takenAt time.Time) (UndoResult, error) {
	var res UndoResult
	sync, err := deps.write(ctx, func(tx *sql.Tx) error {
		if _, err := readSession(tx, sessionID); err != nil {
			return err
		}
		if err := Enforced(ctx, tx, sessionID); err != nil {
			return err
		}
		b, err := db.TakeWatchmanTakebackTx(tx, sessionID)
		if err != nil {
			return err
		}
		if b != nil && !takenAt.IsZero() && !b.TakenAt.Equal(takenAt) {
			return ErrStale
		}
		now := deps.now()
		if b == nil || now.Sub(b.TakenAt) > db.WatchmanTakebackKeep {
			return ErrTooLateToUndo
		}
		if b.ArmedBy != "" { // "" = it had no row of its own
			inserted, err := db.ArmWatchmanSetTx(tx, []db.WatchmanArming{{Scope: b.Scope, RefID: b.RefID, ArmedAt: now, ArmedBy: b.ArmedBy,
				ReplacedBy: b.ReplacedBy}}, nil)
			if err != nil {
				return err
			}
			if !inserted {
				return ErrAlreadyArmed
			}
		}
		if res.Restored, err = db.RestoreReplacedSessionsTx(tx, b.Replaced, now); err != nil {
			return err //nolint:wrapcheck // wrapped in db
		}
		if b.ArmedBy == "" && len(res.Restored) == 0 {
			return ErrTooLateToUndo // no row came back: nothing to call armed again
		}
		return nil
	})
	if err != nil {
		return UndoResult{}, err
	}
	res.SyncResult = sync
	return res, nil
}
