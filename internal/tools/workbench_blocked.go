package tools

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/jsonschema-go/jsonschema"

	"watchtower/internal/db"
)

// The step an agent must name (PROJ-19, #1397): update_target's blocked
// field. An agent that sets a task to `blocked` says who can unblock it and by
// which step, so the owner's panel can show it. The owner's writers (CLI,
// Desktop) and the system writers need no step.

const (
	blockedStepMax  = 120
	blockedWhyMax   = 300
	blockedUntilMax = 7 * 24 * time.Hour
)

// blockedShape is what every refusal of the field ends with, so the agent can
// fix the call at once.
const blockedShape = `Send blocked: {"who": "owner" | "task" | "outside", "target_id": <the awaited target, with who task>, ` +
	`"step": "<an action the reader can take, at most 120 characters>", "why": "<at most 300 characters>", ` +
	`"until": "<RFC 3339 time, at most 7 days ahead; optional, with who outside>"}`

type blockedArg struct {
	Who      string `json:"who" jsonschema:"required: who can unblock it: owner | task (another target) | outside"`
	TargetID int64  `json:"target_id,omitempty" jsonschema:"required with who task: the target of this workbench it waits for"`
	Step     string `json:"step" jsonschema:"required: the action that unblocks it, at most 120 characters"`
	Why      string `json:"why" jsonschema:"required: why it is needed, at most 300 characters"`
	Until    string `json:"until,omitempty" jsonschema:"with who outside: when to look again, RFC 3339, at most 7 days ahead"`
}

// updateTargetSchema is update_target's schema with no required property inside
// blocked: the registry's schema check answers a missing one before the tool
// runs, without the shape parseBlock's refusal gives.
func updateTargetSchema() *jsonschema.Schema {
	s := mustSchema[updateTargetArgs]("update_target")
	s.Properties["blocked"].Required = nil
	return s
}

// blockedView is a stored step in the shape of the field, nil for none.
func blockedView(b *db.TargetBlock) *blockedArg {
	if b == nil {
		return nil
	}
	v := &blockedArg{Who: b.Who, TargetID: b.On, Step: b.Step, Why: b.Why}
	if b.Until != nil {
		v.Until = b.Until.UTC().Format(time.RFC3339)
	}
	return v
}

// clearsBlock reports whether the call raw, decoded as a, empties the stored
// step: it passes blocked: null alone, or beside a status or column. A null
// beside other fields only is a client's filler for a field it does not use.
func clearsBlock(raw json.RawMessage, a updateTargetArgs) bool {
	return blockedIsNull(raw) && (a.Status != "" || a.Column != nil || nothingToUpdate(a))
}

// blockedIsNull reports whether raw passes blocked: null; a decoded pointer
// cannot tell it from an absent field.
func blockedIsNull(raw json.RawMessage) bool {
	var probe struct {
		Blocked json.RawMessage `json:"blocked"`
	}
	return json.Unmarshal(raw, &probe) == nil && string(probe.Blocked) == "null"
}

func blockedRefusal(problem string) error {
	return &ValidationError{Msg: "blocked: " + problem + ". " + blockedShape}
}

// hiddenMoveRefusal is hiddenStatusRefusal for update_target: a call that
// names the step along with a turned-off `blocked` is told where the step
// goes instead.
func hiddenMoveRefusal(status string, a updateTargetArgs) error {
	err := hiddenStatusRefusal(status)
	if status != "blocked" || a.Blocked == nil {
		return err
	}
	return &ValidationError{Msg: err.Error() + ". To keep the step, send the same `blocked` field with the target's current status (leave `status` and `column` out)"}
}

// checkStepTarget repeats, on the state tx sees, what a step needs of target
// t: it has the status the call was checked against, and no live sub-target
// (as db.TargetHeldSQL counts them).
func checkStepTarget(tx *sql.Tx, t *db.Target) error {
	var status string
	var parent bool
	if err := tx.QueryRow(`SELECT status, EXISTS (SELECT 1 FROM targets c WHERE c.parent_id = targets.id AND c.status != 'dismissed')
		FROM targets WHERE id = ?`, t.ID).Scan(&status, &parent); err != nil {
		return fmt.Errorf("reading target %d: %w", t.ID, err)
	}
	if status != t.Status {
		return blockedRefusal(fmt.Sprintf("target %d is %s now, not %s: someone moved it during this call; read it again", t.ID, status, t.Status))
	}
	if parent {
		return blockedRefusal(fmt.Sprintf("target %d has sub-targets and takes its state from them; name the step on the sub-target that is held", t.ID))
	}
	return nil
}

// parseBlock checks the field by itself and returns the block to store on
// target targetID, made at now.
func parseBlock(targetID int64, a *blockedArg, now time.Time) (*db.TargetBlock, error) {
	b := db.TargetBlock{Who: strings.TrimSpace(a.Who), On: a.TargetID, Step: strings.Join(strings.Fields(a.Step), " "),
		Why: strings.TrimSpace(a.Why), At: &now}
	var missing []string
	for _, f := range []struct {
		name  string
		empty bool
	}{{"who", b.Who == ""}, {"target_id", b.Who == "task" && b.On == 0}, {"step", b.Step == ""}, {"why", b.Why == ""}} {
		if f.empty {
			missing = append(missing, f.name)
		}
	}
	switch {
	case len(missing) > 0:
		return nil, blockedRefusal("missing: " + strings.Join(missing, ", "))
	case b.Who != "owner" && b.Who != "task" && b.Who != "outside":
		return nil, blockedRefusal("who must be owner, task or outside")
	case b.Who != "task" && b.On != 0:
		return nil, blockedRefusal("target_id goes with who task")
	case b.Who == "task" && b.On == targetID:
		return nil, blockedRefusal(fmt.Sprintf("target %d cannot wait for itself", targetID))
	case len([]rune(b.Step)) > blockedStepMax:
		return nil, blockedRefusal(fmt.Sprintf("step must be at most %d characters", blockedStepMax))
	case len([]rune(b.Why)) > blockedWhyMax:
		return nil, blockedRefusal(fmt.Sprintf("why must be at most %d characters", blockedWhyMax))
	}
	if strings.TrimSpace(a.Until) == "" {
		return &b, nil
	}
	until, err := time.Parse(time.RFC3339, strings.TrimSpace(a.Until))
	switch {
	case b.Who != "outside":
		return nil, blockedRefusal("until goes with who outside")
	case err != nil:
		return nil, blockedRefusal("until must be an RFC 3339 time, e.g. " + now.UTC().Add(24*time.Hour).Format(time.RFC3339))
	case !until.After(now):
		return nil, blockedRefusal("until must be in the future")
	case until.After(now.Add(blockedUntilMax)):
		return nil, blockedRefusal("until must be at most 7 days ahead")
	}
	b.Until = &until
	return &b, nil
}

// checkBlockedStatus checks the field against the status the call leaves t
// with (move is its resolved column, nil = none): a move to `blocked` needs a
// step, and a step goes with `blocked` — or, on a board that turned it off,
// with the open status the task has.
func checkBlockedStatus(d *db.DB, t *db.Target, a updateTargetArgs, move *columnMove) error {
	status, named := t.Status, a.Status != ""
	if named {
		status = a.Status
	}
	if move != nil {
		status, named = move.status, named || strings.TrimSpace(deref(a.Column)) != ""
	}
	if a.Blocked == nil {
		if named && status == "blocked" {
			return blockedRefusal("a move to blocked says who can unblock the target and by which step; missing: who, step, why")
		}
		if a.clearBlocked && status == "blocked" {
			return blockedRefusal("a target that stays blocked keeps its step; to go on, send the status it goes on in, or name the new step")
		}
		return nil
	}
	if status == "blocked" {
		return nil
	}
	if status == "done" || status == "dismissed" {
		return blockedRefusal(fmt.Sprintf("a target that is %s waits for nothing; leave blocked out", status))
	}
	def, err := d.GetBoardColumns(t.WorkbenchID.Int64)
	if err != nil {
		return fmt.Errorf("reading board columns: %w", err)
	}
	if !def.IsHidden("blocked") {
		return blockedRefusal(fmt.Sprintf(`on this board it goes with status "blocked", not %s; send both, or leave blocked out`, status))
	}
	return nil
}

// checkAwaited checks the target b waits for: one of the workbench, still
// open, and not waiting for t itself, directly or through others (a target
// above t does: it finishes only when t does).
func checkAwaited(d *db.DB, tx *sql.Tx, t *db.Target, b *db.TargetBlock) error {
	if b.Who != "task" {
		return nil
	}
	var workbench sql.NullInt64
	var status string
	err := tx.QueryRow(`SELECT project_id, status FROM targets WHERE id = ?`, b.On).Scan(&workbench, &status)
	if errors.Is(err, sql.ErrNoRows) || err == nil && workbench != t.WorkbenchID {
		return notInWorkbench("target", b.On)
	}
	if err != nil {
		return fmt.Errorf("loading the awaited target %d: %w", b.On, err)
	}
	if status == "done" || status == "dismissed" {
		return blockedRefusal(fmt.Sprintf("target %d is %s, there is nothing to wait for", b.On, status))
	}
	circle, err := d.TargetBlockCircleTx(tx, int64(t.ID), b.On)
	if err != nil {
		return err
	}
	if circle {
		return blockedRefusal(fmt.Sprintf("target %d already waits for target %d, directly or through others: a circle of waits never ends", b.On, t.ID))
	}
	return nil
}

// scopeTargetBlock is every check of the field before anything is written;
// applyTargetBlock repeats the ones other writers can overturn.
func scopeTargetBlock(ctx context.Context, d *db.DB, t *db.Target, a updateTargetArgs, move *columnMove) error {
	if err := checkBlockedStatus(d, t, a, move); err != nil || a.Blocked == nil {
		return err
	}
	b, err := parseBlock(int64(t.ID), a.Blocked, time.Now())
	if err != nil {
		return err
	}
	tx, err := d.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return fmt.Errorf("checking the blocked field: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := checkStepTarget(tx, t); err != nil {
		return err
	}
	return checkAwaited(d, tx, t, b)
}

// applyTargetBlock stores or empties t's step. It runs after the status write
// of the same transaction, which empties the step (targets_clear_block). A
// step that says what the stored one says is the same block, whatever its
// reason: it keeps the times Watchman asked and told the owner. Two repeated
// ones start anew: a wait with no time named after Watchman's question, which
// is the answer, and any step after the owner answered an ask on t, which says
// that the agent still needs what it needed.
func applyTargetBlock(d *db.DB, tx *sql.Tx, t *db.Target, a updateTargetArgs) error {
	if a.Blocked == nil {
		if !a.clearBlocked {
			return nil
		}
		return d.SetTargetBlockTx(tx, int64(t.ID), nil)
	}
	b, err := parseBlock(int64(t.ID), a.Blocked, time.Now())
	if err != nil {
		return err
	}
	if err := checkAwaited(d, tx, t, b); err != nil {
		return err
	}
	stored, err := db.TargetBlockTx(tx, int64(t.ID))
	if err != nil {
		return err
	}
	anew := stored != nil && stored.AskedAt != nil && b.Who == "outside" && b.Until == nil
	if stored != nil && stored.At != nil && !anew {
		if anew, err = d.AskAnsweredSinceTx(tx, int64(t.ID), *stored.At); err != nil {
			return err
		}
	}
	if stored != nil && stored.SameWait(*b) && !anew {
		// Written with the same reason too: a hold that came from the plan is
		// the agent's own from here on.
		return d.SetTargetBlockWhyTx(tx, int64(t.ID), b.Why)
	}
	return d.SetTargetBlockTx(tx, int64(t.ID), b)
}
