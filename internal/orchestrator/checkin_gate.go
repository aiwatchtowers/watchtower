package orchestrator

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"slices"

	"watchtower/internal/db"
	"watchtower/internal/tools"
)

// CheckinActs are the writes a check-in turn runs under the owner's trust in
// each (spec 2026-12-29-watchman-manager §2.2): on sessions and targets handed
// to Watchman only (goalScope, goalStart), and on the board under the goal
// only (tools.checkGoalCreate, checkGoalUpdate).
var CheckinActs = []string{
	"message_session", "watchman_agent_line", "restart_session", "stop_session", "start_project_session",
	"answer_ask", "close_session", "watchman_channel_post", createTargetsTool, updateTargetTool,
}

// The board writes (tools.NewCreateTargets, NewUpdateTarget).
const (
	createTargetsTool = "create_targets"
	updateTargetTool  = "update_target"
)

// CheckinCards are the writes a check-in only files as cards, whatever the
// owner's trust (CardOnly).
var CheckinCards = []string{goalSetTool, "watchman_instruction_set"}

const goalSetTool = "watchman_goal_set"

// CardOnly reports whether this turn's call of tool waits for the owner's
// Approve whatever his trust in it (tools.Binding.CardOnly): a check-in's
// CheckinCards. A start turn writes its goal at once.
func (a Access) CardOnly(tool string) bool {
	if a.Origin != OriginWatchman || !slices.Contains(CheckinCards, tool) {
		return false
	}
	return !a.StartTurn || tool != goalSetTool
}

// CheckinBudget is how many writes one check-in turn may make, its cards
// included.
const CheckinBudget = 10

// ErrCheckinBudget is the write after a check-in's last; it changes nothing.
var ErrCheckinBudget = errors.New("budget of this check-in is spent")

// CheckinGate is a check-in turn's Binding.TurnGate, WatchmanTurnGate's
// counterpart for origin watchman: the turn's list (Allows), then its budget,
// counted from the turn's own rows so a second MCP child of the turn shares
// it. A refused, rejected or failed write is not counted. A count that cannot
// be read refuses.
func CheckinGate(a Access, d *db.DB, turnID string) func(tool string, args json.RawMessage) error {
	return func(tool string, args json.RawMessage) error {
		if err := a.Allows(tool, args); err != nil {
			return err
		}
		return checkinBudgetLeft(d, turnID, 0)
	}
}

// CheckinAdmit is a check-in turn's Binding.AdmitTx: CheckinGate's limits read
// again in the transaction that inserts the write's row (id), so of two calls
// at once, in one process or two, only one takes the last place; and one call
// per CheckinSubject, so the rerun of a slot (the same turn id) writes nothing
// twice.
func CheckinAdmit(turnID string) func(tx *sql.Tx, id int64, tool string, args json.RawMessage) error {
	return func(tx *sql.Tx, id int64, tool string, args json.RawMessage) error {
		if err := checkinBudgetLeft(tx, turnID, id); err != nil {
			return err
		}
		return checkinNotDone(tx, turnID, id, tool, args)
	}
}

// CheckinSubject is what a check-in's call of tool is about, for the rule of
// one call per slot, tool and subject (spec 2026-12-29-watchman-manager §2.5):
// the goal for create_targets, the target for update_target; "" = a tool the
// rule does not hold.
func CheckinSubject(tool string, args json.RawMessage) string {
	switch tool {
	case createTargetsTool:
		return "goal"
	case updateTargetTool:
		var a struct {
			TargetID int64 `json:"target_id"`
		}
		if json.Unmarshal(args, &a) == nil {
			return fmt.Sprintf("target:%d", a.TargetID)
		}
	}
	return ""
}

// checkinNotDone refuses a call whose tool and subject another row of the turn
// has: applied, on its way, or interrupted, since it may have written. A
// refused or failed one may be repeated.
func checkinNotDone(tx *sql.Tx, turnID string, id int64, tool string, args json.RawMessage) error {
	subject := CheckinSubject(tool, args)
	if subject == "" {
		return nil
	}
	rows, err := tx.Query(`SELECT args_json, CASE WHEN status = 'failed' THEN error WHEN status = 'applied' THEN result_json ELSE status END
		FROM agent_actions WHERE turn_id = ? AND tool = ? AND id <> ?
			AND (status IN ('pending', 'approved', 'executing', 'applied') OR (status = 'failed' AND error = ?)) ORDER BY id`,
		turnID, tool, id, InterruptedReason)
	if err != nil {
		return fmt.Errorf("reading what this check-in did: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var before, outcome string
		if err := rows.Scan(&before, &outcome); err != nil {
			return fmt.Errorf("reading what this check-in did: %w", err)
		}
		if CheckinSubject(tool, json.RawMessage(before)) == subject {
			return &tools.ValidationError{Msg: "already done in this check-in: " + outcome}
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("reading what this check-in did: %w", err)
	}
	return nil
}

// checkinBudgetLeft is ErrCheckinBudget once the turn has made CheckinBudget
// writes, the row except (0 = none) not counted.
func checkinBudgetLeft(q interface {
	QueryRow(query string, args ...any) *sql.Row
}, turnID string, except int64) error {
	var used int
	if err := q.QueryRow(`SELECT COUNT(*) FROM agent_actions
		WHERE turn_id = ? AND id <> ? AND status NOT IN ('rejected', 'failed')`, turnID, except).Scan(&used); err != nil {
		return fmt.Errorf("reading this check-in's budget: %w", err)
	}
	if used >= CheckinBudget {
		return ErrCheckinBudget
	}
	return nil
}

// CheckinCardOnly is a check-in turn's Binding.CardOnly.
func CheckinCardOnly(a Access) func(tool string) bool { return a.CardOnly }

// CheckinReadGate is a check-in turn's Binding.ReadGate: it reads no
// knowledge, so a page somebody else wrote cannot steer a turn that acts
// unwatched.
func CheckinReadGate(a Access) func(tool string) error {
	return func(tool string) error {
		if a.Origin == OriginWatchman && (tool == "search_knowledge" || tool == "get_knowledge_document") {
			return errors.New("a check-in does not read the knowledge base; ask the owner")
		}
		return nil
	}
}

// armedScope refuses a session a check-in may not act on: one of the goal's
// tree that is not handed to Watchman now. Another turn's binding passes.
func armedScope(tx *sql.Tx, b tools.Binding, sessionID int64) error {
	if !b.Unattended {
		return nil
	}
	armed, err := db.WatchmanGoalSessionsTx(tx, b.GoalTargetID)
	if err != nil {
		return err //nolint:wrapcheck // WatchmanGoalSessionsTx names the goal
	}
	for _, s := range armed {
		if s.ID == sessionID {
			return nil
		}
	}
	return &tools.ValidationError{Msg: fmt.Sprintf("session #%d is not handed to Watchman; report it", sessionID)}
}

// stillActs is asked right before each effect of a check-in on the session: its
// turn still runs, and goalScope read again, since the turn may have ended or
// the owner taken the session back during the tool's slow steps. Another
// turn's binding passes.
func stillActs(ctx context.Context, d *db.DB, b tools.Binding, sessionID int64) error {
	if !b.Unattended {
		return nil
	}
	if err := b.UnattendedTurnRuns(); err != nil {
		return inWords("this check-in has ended", err)
	}
	err := goalSessionIn(ctx, d, b, sessionID)
	var refused *tools.ValidationError
	if err == nil || errors.As(err, &refused) {
		return err
	}
	return inWords("whether it is still handed to Watchman could not be read", err)
}

// checkinStart is a check-in's start_project_session scope, after the goal's
// subtree check: on a target handed to Watchman and with nothing else said.
// The brief, folder, agent and place are the drive's (ToolDeps.StartTarget).
func checkinStart(d *db.DB, a startArgs) error {
	if a.TargetID <= 0 || a.Prompt != "" || a.Folder != "" || a.Agent != "" || a.ParentSessionID != 0 {
		return &tools.ValidationError{Msg: "a check-in starts a session on a target only: give target_id, no prompt, folder, agent or parent"}
	}
	armed, err := d.WatchmanArmedAncestor(a.TargetID)
	if err != nil {
		return fmt.Errorf("reading whether target #%d is handed to Watchman: %w", a.TargetID, err)
	}
	if armed == 0 {
		return &tools.ValidationError{Msg: fmt.Sprintf("target #%d is not handed to Watchman; report it", a.TargetID)}
	}
	return nil
}

// runCheckinStart starts by the drive's path. The turn, and the target's place
// under this chat's goal, are asked again right before the claim: the turn may
// end, or the owner move the target, during the start's host reads.
func runCheckinStart(ctx context.Context, d *db.DB, deps ToolDeps, a startArgs, b tools.Binding) (any, error) {
	if deps.StartTarget == nil {
		return nil, errors.New("no session starter in this process")
	}
	id, err := deps.StartTarget(ctx, b.WorkbenchID, a.TargetID, func() error {
		if err := b.UnattendedTurnRuns(); err != nil {
			return err //nolint:wrapcheck // says the check-in has ended
		}
		return targetUnderGoal(d, b, a.TargetID)
	})
	if err != nil && id == 0 {
		return nil, err
	}
	out := sessionResult{Line: fmt.Sprintf("Started session #%d", id), SessionID: id, State: "running"}
	if err != nil {
		// The session runs, so the write is not a failed one.
		log.Printf("orchestrator: start_project_session: #%d started for a check-in, its start not recorded (%T)", id, err)
		out.Line += "; its start could not be recorded"
	}
	return out, nil
}

// checkinAsk refuses a check-in's answer where the twin would leave the ask, or
// that answer to it, to the owner (ToolDeps.AskParked). It may call a model: never inside a transaction.
func checkinAsk(ctx context.Context, deps ToolDeps, b tools.Binding, askID int64, answer string) error {
	if !b.Unattended {
		return nil
	}
	if deps.AskParked == nil {
		return fmt.Errorf("answer refused: whether ask #%d is the owner's cannot be read here", askID)
	}
	reason, parked, err := deps.AskParked(ctx, askID, answer)
	if err != nil {
		return fmt.Errorf("answer refused: %w", err)
	}
	if parked {
		return &tools.ValidationError{Msg: fmt.Sprintf("ask #%d is the owner's: %s", askID, reason)}
	}
	return nil
}
