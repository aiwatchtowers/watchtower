package orchestrator

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"time"

	"watchtower/internal/db"
	"watchtower/internal/tools"
	"watchtower/internal/watchman"
	"watchtower/internal/watchmanact"
	"watchtower/internal/watchmangoal"
)

// UndoResult is what an undo did: Applied true when it wrote the before
// state; Text is the line the owner reads either way.
type UndoResult struct {
	Applied bool   `json:"applied"`
	Text    string `json:"text"`
}

// The undo's answers (spec §7 Undo).
const (
	undoDoneText           = "Undone"
	undoAlreadyUndoneText  = "already undone"
	undoAlreadyBackText    = "already back as it was"
	undoAlreadyRemovedText = "already removed"
	undoChangedText        = "changed after — not undone"
	undoSettingChangedText = "Changed since · undo not applied"
	undoTooLateText        = "Too late to undo. Hand the session over again."
)

// RefusedUndo is the undo tool's refusal: the undo was not applied (Line
// says why).
const RefusedUndo = "undo_not_applied"

type undoOutcome int

const (
	undoApplied undoOutcome = iota
	undoAlreadyBack
	undoChanged
)

// errUndoChanged rolls an undo's transaction back once the compare found the
// state changed after the action.
var errUndoChanged = errors.New("changed after the action")

// undoRow reads action's undo row, only when the action is an orchestrator
// chat's of workbench wb; any other is not found.
func undoRow(ctx context.Context, q db.Querier, wb, action int64) (db.OrchestratorUndo, int64, error) {
	var u db.OrchestratorUndo
	var undone sql.NullString
	var conv int64
	err := q.QueryRowContext(ctx, `SELECT u.kind, u.before_json, u.after_json, u.undone_at, a.conversation_id
		FROM orchestrator_undo u JOIN agent_actions a ON a.id = u.action_id
		WHERE u.action_id = ? AND a.context_type = ? AND a.context_id = ?`,
		action, db.OrchestratorContextType, strconv.FormatInt(wb, 10)).Scan(&u.Kind, &u.BeforeJSON, &u.AfterJSON, &undone, &conv)
	if errors.Is(err, sql.ErrNoRows) {
		return u, 0, notFound("undoable action", action)
	}
	if err != nil {
		return u, 0, fmt.Errorf("reading the undo of #%d: %w", action, err)
	}
	u.ActionID, u.UndoneAt = action, undone.String
	return u, conv, nil
}

// Undo puts action's before state back, shared by the undo tool and the
// tower command; the caller holds the conversation's apply lock. A setup
// edit compares, writes and claims (undone_at) in one transaction. A
// hand-over, a take-back, a goal and a limit compare, run their guarded
// function, then claim: a state already equal to before (a crash after our
// own undo, or the owner's own revert — the database cannot tell them
// apart) only claims, Applied false, "already back as it was" ("already
// removed" for a limit). A state changed otherwise writes nothing.
func Undo(ctx context.Context, d *db.DB, deps ToolDeps, wb, action int64) (UndoResult, error) {
	u, _, err := undoRow(ctx, d, wb, action)
	if err != nil {
		return UndoResult{}, err
	}
	if u.UndoneAt != "" {
		return UndoResult{Text: undoAlreadyUndoneText}, nil
	}
	switch u.Kind {
	case "set_watchman_setting", "move_target", "set_instructions", "set_board_columns", "set_project_goal":
		return undoInTx(ctx, d, deps, wb, u)
	}
	var out undoOutcome
	var text string
	if err := fault("undo.before"); err != nil {
		return UndoResult{}, err
	}
	switch u.Kind {
	case "hand_over":
		out, err = undoHandOver(ctx, d, deps, wb, u)
	case "take_back":
		out, text, err = undoTakeBack(ctx, d, deps, wb, u)
	case "set_goal":
		out, text, err = undoGoal(ctx, d, deps, wb, u)
	case "add_hard_limit":
		out, err = undoLimit(ctx, d, deps, u)
	default:
		return UndoResult{}, fmt.Errorf("#%d's undo is of an unknown kind %q", action, u.Kind)
	}
	if err != nil {
		return UndoResult{}, err
	}
	if text != "" { // too late, or no goal to go back to: nothing written
		return UndoResult{Text: text}, nil
	}
	if out == undoChanged {
		return UndoResult{Text: undoChangedText}, nil
	}
	if out == undoApplied {
		if err := fault("undo.after"); err != nil {
			return UndoResult{}, err
		}
	}
	claimed := false
	if err := withTxContext(ctx, d, func(tx *sql.Tx) error {
		var err error
		claimed, err = db.ClaimOrchestratorUndoTx(tx, action, deps.now())
		return err //nolint:wrapcheck // names the action
	}); err != nil {
		return UndoResult{}, err
	}
	switch {
	case !claimed:
		return UndoResult{Text: undoAlreadyUndoneText}, nil
	case out == undoApplied:
		return UndoResult{Applied: true, Text: undoDoneText}, nil
	case u.Kind == "add_hard_limit":
		return UndoResult{Text: undoAlreadyRemovedText}, nil
	}
	return UndoResult{Text: undoAlreadyBackText}, nil
}

// undoInTx is a setup edit's undo: claim, compare and write in one
// transaction, so a changed state or a failure leaves undone_at NULL.
func undoInTx(ctx context.Context, d *db.DB, deps ToolDeps, wb int64, u db.OrchestratorUndo) (UndoResult, error) {
	var res UndoResult
	err := withTxContext(ctx, d, func(tx *sql.Tx) error {
		claimed, err := db.ClaimOrchestratorUndoTx(tx, u.ActionID, deps.now())
		if err != nil {
			return err //nolint:wrapcheck // names the action
		}
		if !claimed {
			res = UndoResult{Text: undoAlreadyUndoneText}
			return nil
		}
		out, err := undoSetup(ctx, tx, deps, wb, u)
		if err != nil {
			return err
		}
		switch out {
		case undoApplied:
			res = UndoResult{Applied: true, Text: undoDoneText}
		case undoAlreadyBack:
			res = UndoResult{Text: undoAlreadyBackText}
		default:
			res = UndoResult{Text: undoChangedText}
			if u.Kind == "set_watchman_setting" {
				res.Text = undoSettingChangedText
			}
			return errUndoChanged
		}
		return nil
	})
	if errors.Is(err, errUndoChanged) {
		return res, nil
	}
	if err != nil {
		return UndoResult{}, err
	}
	return res, nil
}

func undoSetup(ctx context.Context, tx *sql.Tx, deps ToolDeps, wb int64, u db.OrchestratorUndo) (undoOutcome, error) {
	switch u.Kind {
	case "set_watchman_setting":
		var b, a settingState
		if err := decodeUndo(u, &b, &a); err != nil {
			return 0, err
		}
		cur, err := storedSetting(ctx, tx, wb, a.Key)
		if err != nil {
			return 0, err
		}
		switch cur {
		case a.Value:
			ok, err := db.SetWatchmanProjectSettingIf(tx, wb, a.Key, a.Value, b.Value, deps.now())
			if err != nil || !ok {
				return undoChanged, err //nolint:wrapcheck // names the setting
			}
			return undoApplied, nil
		case b.Value:
			return undoAlreadyBack, nil
		}
		return undoChanged, nil
	case "move_target":
		var b, a place
		if err := decodeUndo(u, &b, &a); err != nil {
			return 0, err
		}
		if err := targetIn(ctx, tx, wb, a.TargetID); err != nil {
			return 0, err
		}
		cur, err := readPlace(ctx, tx, a.TargetID)
		if err != nil {
			return 0, err
		}
		switch {
		case cur.same(a):
			if err := movePlace(tx, b); err != nil {
				return 0, err
			}
			return undoApplied, nil
		case cur.same(b):
			return undoAlreadyBack, nil
		}
		return undoChanged, nil
	case "set_instructions", "set_project_goal":
		var b, a textState
		if err := decodeUndo(u, &b, &a); err != nil {
			return 0, err
		}
		var cur string
		var err error
		if u.Kind == "set_instructions" {
			cur, err = readInstruction(ctx, tx, wb, a.Field)
		} else {
			cur, err = db.WatchmanInstructionText(tx, "workbench", wb)
		}
		if err != nil {
			return 0, err //nolint:wrapcheck // names the workbench
		}
		switch cur {
		case a.Text:
			if u.Kind == "set_instructions" {
				ok, err := db.SwapWorkbenchInstructionTx(tx, wb, db.InstructionField(a.Field), a.Text, b.Text)
				if err != nil || !ok {
					return undoChanged, err //nolint:wrapcheck // as above
				}
			} else if err := db.SetWatchmanInstructionTx(tx, "workbench", wb, b.Text); err != nil {
				return 0, err //nolint:wrapcheck // as above
			}
			return undoApplied, nil
		case b.Text:
			return undoAlreadyBack, nil
		}
		return undoChanged, nil
	case "set_board_columns":
		var b, a boardState
		if err := decodeUndo(u, &b, &a); err != nil {
			return 0, err
		}
		cur, err := db.BoardColumnsTx(tx, wb)
		if err != nil {
			return 0, err //nolint:wrapcheck // as above
		}
		switch {
		case cur.SameAs(a.Columns):
			ok, err := db.ReplaceBoardColumnsIf(tx, wb, a.Columns, b.Columns, b.Cards)
			if err != nil || !ok {
				return undoChanged, err //nolint:wrapcheck // as above
			}
			return undoApplied, nil
		case cur.SameAs(b.Columns):
			return undoAlreadyBack, nil
		}
		return undoChanged, nil
	}
	return 0, fmt.Errorf("#%d's undo is of an unknown kind %q", u.ActionID, u.Kind)
}

func decodeUndo(u db.OrchestratorUndo, before, after any) error {
	if err := json.Unmarshal([]byte(u.BeforeJSON), before); err != nil {
		return fmt.Errorf("reading #%d's undo: %w", u.ActionID, err)
	}
	if err := json.Unmarshal([]byte(u.AfterJSON), after); err != nil {
		return fmt.Errorf("reading #%d's undo: %w", u.ActionID, err)
	}
	return nil
}

// handOverDeps is the arming functions' deps for an undo in wb: the session
// is checked in their own transaction.
func handOverDeps(ctx context.Context, d *db.DB, deps ToolDeps, wb, session int64) watchmangoal.Deps {
	hd := deps.HandOver
	hd.DB = d
	hd.Check = func(tx *sql.Tx) error { return sessionInTx(ctx, tx, wb, session) }
	if hd.Now == nil {
		hd.Now = deps.Now
	}
	return hd
}

type handOverAfter struct {
	SessionID      int64     `json:"session_id"`
	ArmingInserted bool      `json:"arming_inserted"`
	ArmedAt        time.Time `json:"armed_at"`
}

// undoHandOver takes back only the arming the hand-over inserted: TakeBackIf
// compares its armed_at in the take-back's own transaction, so an owner's
// hand-over since (another armed_at) wins.
func undoHandOver(ctx context.Context, d *db.DB, deps ToolDeps, wb int64, u db.OrchestratorUndo) (undoOutcome, error) {
	var a handOverAfter
	if err := json.Unmarshal([]byte(u.AfterJSON), &a); err != nil {
		return 0, fmt.Errorf("reading #%d's undo: %w", u.ActionID, err)
	}
	if !a.ArmingInserted { // it was with the Watchman already
		return undoAlreadyBack, nil
	}
	_, err := watchmangoal.TakeBackIf(ctx, handOverDeps(ctx, d, deps, wb, a.SessionID), a.SessionID, a.ArmedAt, "orchestrator")
	switch {
	case errors.Is(err, watchmangoal.ErrStale):
		return undoChanged, nil
	case errors.Is(err, watchmangoal.ErrNotArmed):
		return undoAlreadyBack, nil
	case err != nil:
		return 0, err //nolint:wrapcheck // worded for the owner
	}
	wake(deps.WakeLearner)
	return undoApplied, nil
}

type takeBackAfter struct {
	SessionID int64     `json:"session_id"`
	TakenAt   time.Time `json:"taken_at"`
}

// undoTakeBack restores the arming the take-back removed, only with its own
// copy and inside WatchmanTakebackKeep of it.
func undoTakeBack(ctx context.Context, d *db.DB, deps ToolDeps, wb int64, u db.OrchestratorUndo) (undoOutcome, string, error) {
	var a takeBackAfter
	if err := json.Unmarshal([]byte(u.AfterJSON), &a); err != nil {
		return 0, "", fmt.Errorf("reading #%d's undo: %w", u.ActionID, err)
	}
	var own int
	err := d.QueryRowContext(ctx, `SELECT COUNT(*) FROM watchman_arming WHERE scope = 'session' AND ref_id = ?`, a.SessionID).Scan(&own)
	if err != nil {
		return 0, "", fmt.Errorf("reading the arming of #%d: %w", a.SessionID, err)
	}
	if own > 0 { // with the Watchman again
		return undoAlreadyBack, "", nil
	}
	_, err = watchmangoal.UndoTakeBack(ctx, handOverDeps(ctx, d, deps, wb, a.SessionID), a.SessionID, a.TakenAt)
	switch {
	case errors.Is(err, watchmangoal.ErrTooLateToUndo):
		return 0, undoTooLateText, nil
	case errors.Is(err, watchmangoal.ErrStale):
		return undoChanged, "", nil
	case errors.Is(err, watchmangoal.ErrAlreadyArmed):
		return undoAlreadyBack, "", nil
	case err != nil:
		return 0, "", err //nolint:wrapcheck // worded for the owner
	}
	wake(deps.WakeLearner)
	return undoApplied, "", nil
}

type goalBefore struct {
	TargetID int64    `json:"target_id"`
	Goal     string   `json:"goal"`
	Criteria []string `json:"criteria"`
	Revision int      `json:"revision"`
}

type goalAfter struct {
	TargetID int64 `json:"target_id"`
	Revision int   `json:"revision"`
}

// undoGoal sets the goal back while it is still at the revision the action
// left (SetTx refuses another as ErrStale); a first goal is taken away, its
// criteria with it (their events are the daemon upkeep's to prune). The
// target is read again under the write lock: still of workbench wb.
func undoGoal(ctx context.Context, d *db.DB, deps ToolDeps, wb int64, u db.OrchestratorUndo) (undoOutcome, string, error) {
	var b goalBefore
	var a goalAfter
	if err := decodeUndo(u, &b, &a); err != nil {
		return 0, "", err
	}
	g, err := watchmangoal.Get(ctx, d, a.TargetID)
	switch {
	case errors.Is(err, sql.ErrNoRows) && b.Goal == "":
		return undoAlreadyBack, "", nil
	case errors.Is(err, sql.ErrNoRows):
		return undoChanged, "", nil
	case err != nil:
		return 0, "", err //nolint:wrapcheck // names the target
	}
	if g.Revision != a.Revision {
		if g.Goal == b.Goal && slices.Equal(criteriaTexts(g), b.Criteria) {
			return undoAlreadyBack, "", nil
		}
		return undoChanged, "", nil
	}
	if deps.HandOver.BeforeWrite != nil {
		if err := deps.HandOver.BeforeWrite(); err != nil {
			return 0, "", err
		}
	}
	var gone []int64
	err = withTxContext(ctx, d, func(tx *sql.Tx) error {
		if err := targetIn(ctx, tx, wb, a.TargetID); err != nil {
			return err
		}
		if deps.HandOver.InWrite != nil {
			if err := deps.HandOver.InWrite(); err != nil {
				return err
			}
		}
		if b.Goal == "" {
			var err error
			gone, err = clearGoalTx(ctx, tx, a.TargetID, a.Revision)
			return err
		}
		_, err := watchmangoal.SetTx(tx, watchmangoal.SetRequest{TargetID: a.TargetID, Goal: b.Goal, Criteria: b.Criteria,
			By: "orchestrator", Revision: a.Revision}, deps.now())
		return err //nolint:wrapcheck // worded for the owner
	})
	if errors.Is(err, watchmangoal.ErrStale) {
		return undoChanged, "", nil
	}
	if armed := (goalArmedError{}); errors.As(err, &armed) {
		if armed.session != 0 {
			return 0, fmt.Sprintf("session #%d is with the Watchman now and needs #%d's goal; take it back first",
				armed.session, a.TargetID), nil
		}
		return 0, fmt.Sprintf("#%d is with the Watchman now and needs its goal; take it back first", a.TargetID), nil
	}
	if err != nil {
		return 0, "", err
	}
	// Committed: the cleared goal's chat files go now. A removal that fails
	// leaves them to the next Watchman turn's orphan sweep, never the undo.
	if len(gone) > 0 && deps.ChatsGone != nil {
		deps.ChatsGone(gone)
	}
	return undoApplied, "", nil
}

// goalArmedError: the target (session 0), or live session #session on it,
// is handed to the Watchman, which runs on the goal a clear would take away.
type goalArmedError struct{ session int64 }

func (e goalArmedError) Error() string { return "handed to the Watchman" }

// clearGoalTx takes a first goal away (watchmangoal.ClearTx). The revision
// is compared first, so a hand-over that rewrote the goal reads as changed;
// then the Watchman must not have the target, or a session on it whose
// arming upkeep keeps (goalArmingQuery: the rule PruneWatchmanArming deletes
// by, read after the stale held hand-overs upkeep closes first — a live
// session, or a finished one whose hand-over or merge is still the twin's):
// arming does not bump the revision. It answers the chats ClearTx deleted.
func clearGoalTx(ctx context.Context, tx *sql.Tx, target int64, revision int) ([]int64, error) {
	var stored int
	err := tx.QueryRowContext(ctx, `SELECT revision FROM watchman_goals WHERE target_id = ?`, target).Scan(&stored)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && stored != revision) {
		return nil, watchmangoal.ErrStale
	}
	if err != nil {
		return nil, fmt.Errorf("reading the goal of #%d: %w", target, err)
	}
	var armedTarget bool
	var session int64
	if err := tx.QueryRowContext(ctx, goalArmingQuery,
		target, target, db.WatchmanStartPending, db.WatchmanStartClaimed).Scan(&armedTarget, &session); err != nil {
		return nil, fmt.Errorf("reading whether #%d is with the Watchman: %w", target, err)
	}
	if armedTarget {
		return nil, goalArmedError{}
	}
	if session != 0 {
		return nil, goalArmedError{session: session}
	}
	return watchmangoal.ClearTx(ctx, tx, target, revision) //nolint:wrapcheck // names the target
}

// goalArmingQuery reads whether target ?1 is armed, and the lowest armed
// session on it whose row upkeep keeps once it has closed the stale held
// hand-overs (db.WatchmanSessionArmingPrunedAfterCloseSQL). The target's
// sessions are read first (idx_terminal_sessions_target), and each one's
// items through idx_watchman_items_session: the write transaction never
// scans the whole watchman_items history. It binds target twice, then
// WatchmanStartPending and WatchmanStartClaimed.
var goalArmingQuery = `SELECT
		EXISTS (SELECT 1 FROM watchman_arming WHERE scope = 'target' AND ref_id = ?),
		COALESCE((SELECT MIN(s.id) FROM terminal_sessions s CROSS JOIN watchman_arming
			ON watchman_arming.scope = 'session' AND watchman_arming.ref_id = s.id
			WHERE s.target_id = ? AND s.` + db.NotDeletingSQL + `
				AND NOT (` + db.WatchmanSessionArmingPrunedAfterCloseSQL + `)), 0)`

func criteriaTexts(g watchmangoal.Goal) []string {
	out := make([]string, 0, len(g.Criteria))
	for _, c := range g.Criteria {
		out = append(out, c.Text)
	}
	return out
}

// undoLimit removes the limit the action added, by its id: one the owner
// removed (and maybe added again, under another id) is already removed.
func undoLimit(ctx context.Context, d *db.DB, deps ToolDeps, u db.OrchestratorUndo) (undoOutcome, error) {
	var a limitState
	if err := json.Unmarshal([]byte(u.AfterJSON), &a); err != nil {
		return 0, fmt.Errorf("reading #%d's undo: %w", u.ActionID, err)
	}
	limits, err := d.WatchmanExtraLimits()
	if err != nil {
		return 0, err //nolint:wrapcheck // names the table
	}
	if !slices.ContainsFunc(limits, func(l db.WatchmanExtraLimit) bool {
		return l.ID == a.ID && l.Kind == a.Kind && l.Pattern == a.Pattern
	}) {
		return undoAlreadyBack, nil
	}
	removed, err := watchmanact.RemoveOwnerLimit(ctx, deps.Workspace, d, a.ID)
	var warn *watchmanact.SidecarWarning
	if err != nil && !errors.As(err, &warn) {
		return 0, err //nolint:wrapcheck // worded for the owner
	}
	if !removed {
		return undoAlreadyBack, nil
	}
	return undoApplied, nil
}

// undoArgs is the undo tool's input.
type undoArgs struct {
	ActionID int64  `json:"action_id" jsonschema:"the action of this chat to undo"`
	Reason   string `json:"reason"`
	// Setting is the setting change the undo makes, filled in by Watchtower
	// (NormalizeBound) so the Confirm hash covers what a phone shows even
	// after the undone row left its record window.
	// Not in the model's schema (undoTool drops it).
	Setting *undoSetting `json:"setting,omitempty"`
}

// undoSetting is a setting undo's change: From the value it leaves, Value the
// one it restores ("" = no row, the default).
type undoSetting struct {
	Key   string `json:"key"`
	From  string `json:"from"`
	Value string `json:"value"`
}

func undoTool(deps ToolDeps) *tools.Tool {
	t := writeTool("undo",
		"Undo an action of this chat that can be undone (its row offers Undo). A change that gives the Watchman more freedom waits for the owner's Confirm.",
		deps,
		func(a *undoArgs) error {
			if err := needReason(&a.Reason); err != nil {
				return err
			}
			if a.ActionID <= 0 {
				return errors.New("action_id is required")
			}
			return nil
		},
		func(ctx context.Context, d *db.DB, a undoArgs, wb int64) error {
			_, _, err := undoRow(ctx, d, wb, a.ActionID)
			return err
		},
		func(ctx context.Context, d *db.DB, deps ToolDeps, a undoArgs, call tools.Call) (any, error) {
			if err := undoOfConversation(ctx, d, call.Binding, a.ActionID); err != nil {
				return nil, err
			}
			res, err := Undo(ctx, d, deps, call.Binding.WorkbenchID, a.ActionID)
			if err != nil {
				return nil, err
			}
			if !res.Applied {
				return nil, &Refusal{Code: RefusedUndo, Line: res.Text}
			}
			return setupResult{Line: fmt.Sprintf("Undid #%d", a.ActionID)}, nil
		})
	scope := t.Scope
	// Only this conversation's actions: another chat's is not found.
	t.Scope = func(ctx context.Context, d *db.DB, raw json.RawMessage, b tools.Binding) error {
		if err := scope(ctx, d, raw, b); err != nil {
			return err
		}
		var a undoArgs
		if err := json.Unmarshal(raw, &a); err != nil {
			return &tools.ValidationError{Msg: err.Error()}
		}
		return undoOfConversation(ctx, d, b, a.ActionID)
	}
	// The setting is the tower's to fill in: the model never sees it.
	delete(t.InputSchema.Properties, "setting")
	t.NormalizeBound = func(ctx context.Context, d *db.DB, raw json.RawMessage, b tools.Binding) (json.RawMessage, error) {
		var a undoArgs
		if err := json.Unmarshal(raw, &a); err != nil {
			return nil, err //nolint:wrapcheck // Normalize wrote it
		}
		a.Setting = nil // a setting the model sent is not taken
		// An unread row refuses the proposal: a loosening undo is never saved
		// without the change a phone shows.
		u, _, err := undoRow(ctx, d, b.WorkbenchID, a.ActionID)
		if err != nil {
			return nil, err
		}
		if u.Kind == "set_watchman_setting" {
			var before, after settingState
			if err := decodeUndo(u, &before, &after); err != nil {
				return nil, err
			}
			a.Setting = &undoSetting{Key: after.Key, From: after.Value, Value: before.Value}
		}
		return json.Marshal(a)
	}
	t.AskFirst = func(ctx context.Context, d *db.DB, raw json.RawMessage, b tools.Binding) (bool, error) {
		var a undoArgs
		if err := json.Unmarshal(raw, &a); err != nil {
			return true, err //nolint:wrapcheck // an unreadable call waits for the owner
		}
		u, _, err := undoRow(ctx, d, b.WorkbenchID, a.ActionID)
		if err != nil || u.Kind != "set_watchman_setting" {
			return false, nil //nolint:nilerr // Scope refuses a missing row
		}
		var before, after settingState
		if err := decodeUndo(u, &before, &after); err != nil {
			return true, err
		}
		// Undoing a tightening loosens: the owner confirms it as any other.
		return watchman.IsLoosening(after.Key, after.Value, before.Value), nil
	}
	return t
}

// undoOfConversation refuses an action of another conversation as not found.
func undoOfConversation(ctx context.Context, d *db.DB, b tools.Binding, action int64) error {
	_, conv, err := undoRow(ctx, d, b.WorkbenchID, action)
	if err != nil {
		return err
	}
	if conv != b.ConversationID {
		return notFound("undoable action", action)
	}
	return nil
}
