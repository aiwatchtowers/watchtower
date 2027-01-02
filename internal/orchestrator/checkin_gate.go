package orchestrator

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"slices"
	"strconv"
	"strings"

	"watchtower/internal/db"
	"watchtower/internal/tools"
	"watchtower/internal/watchmangoal"
)

// CheckinActs are the writes a check-in turn runs under the owner's trust in
// each (spec 2026-12-29-watchman-manager §2.2): on sessions and targets handed
// to Watchman only (goalScope, goalStart), and on the board under the goal
// only (tools.checkGoalCreate, checkGoalUpdate), and which of the goal's tasks
// deliver a criterion.
var CheckinActs = []string{
	"message_session", "watchman_agent_line", "restart_session", "stop_session", "start_project_session",
	"answer_ask", "close_session", "watchman_channel_post", createTargetsTool, updateTargetTool,
	criterionTasksTool,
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

const criterionTasksTool = "watchman_criterion_tasks"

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
// it, then one write per tool and subject (checkinOncePerSubject), then what the
// owner wrote in the session it acts on (CheckinOwner): last, as it reads a
// transcript, and so that a rerun's call still gets its stored result. A
// refused, rejected or failed write is not counted. Rows that cannot be read
// refuse.
func CheckinGate(a Access, d *db.DB, conversationID int64, turnID string, owner CheckinOwner) func(tool string, args json.RawMessage) error {
	return func(tool string, args json.RawMessage) error {
		if err := a.Allows(tool, args); err != nil {
			return err
		}
		rows, err := d.AgentActionsOfTurn(context.Background(), conversationID, turnID)
		if err != nil {
			return err //nolint:wrapcheck // names the turn
		}
		if err := checkinLimits(rows, 0, tool, args); err != nil {
			return err
		}
		return owner.allows(context.Background(), d, tool, args)
	}
}

// CheckinAdmit is a check-in turn's Binding.AdmitTx: CheckinGate's limits read
// again in the transaction that inserts the write's row (id), so of two calls
// at once, in one process or two, only one takes the last place, or acts on
// the subject. A limit on what the turn wrote before belongs here. So does the
// one card per criterion and revision (watchmangoal.MarkRewriteCardTx).
func CheckinAdmit(conversationID int64, turnID string) func(tx *sql.Tx, id int64, tool string, args json.RawMessage) error {
	return func(tx *sql.Tx, id int64, tool string, args json.RawMessage) error {
		rows, err := db.AgentActionsOfTurnTx(context.Background(), tx, conversationID, turnID)
		if err != nil {
			return err //nolint:wrapcheck // names the turn
		}
		if err := checkinLimits(rows, id, tool, args); err != nil {
			return err
		}
		return admitRewriteCard(tx, id, tool, args)
	}
}

// admitRewriteCard holds a goal rewrite's row (id) to one card per criterion
// and revision (watchmangoal.MarkRewriteCardTx). A start turn's rewrite is no
// card.
func admitRewriteCard(tx *sql.Tx, id int64, tool string, args json.RawMessage) error {
	if tool != goalSetTool {
		return nil
	}
	var card bool
	if err := tx.QueryRow(`SELECT status = 'pending' FROM agent_actions WHERE id = ?`, id).Scan(&card); err != nil {
		return fmt.Errorf("reading the goal's card: %w", err)
	}
	if !card {
		return nil
	}
	return watchmangoal.MarkRewriteCardTx(context.Background(), tx, id, args) //nolint:wrapcheck // names the goal
}

// checkinLimits holds a write to the turn's rows: ErrCheckinBudget once it has
// made CheckinBudget writes, then checkinOncePerSubject. The row except (0 =
// none) is the write's own.
func checkinLimits(rows []db.AgentAction, except int64, tool string, args json.RawMessage) error {
	used := 0
	for _, r := range rows {
		if r.ID != except && r.Status != "rejected" && r.Status != "failed" {
			used++
		}
	}
	if used >= CheckinBudget {
		return ErrCheckinBudget
	}
	return checkinOncePerSubject(rows, except, tool, args)
}

// CheckinSubject is what a check-in's write acts on; a slot makes at most one
// write per tool and subject (checkinOncePerSubject). "" is a tool a check-in
// does not call. Arguments that do not decode give subject 0 of their kind:
// the tool's own validation refuses them.
func CheckinSubject(tool string, args json.RawMessage) string {
	var a struct {
		SessionID int64  `json:"session_id"`
		TargetID  int64  `json:"target_id"`
		AskID     int64  `json:"ask_id"`
		Channel   string `json:"channel"`
		Criterion int    `json:"criterion"`
	}
	_ = json.Unmarshal(args, &a)
	switch tool {
	case "message_session", "watchman_agent_line", "restart_session", "stop_session", "close_session":
		return fmt.Sprintf("session:%d", a.SessionID)
	case "start_project_session", updateTargetTool:
		return fmt.Sprintf("target:%d", a.TargetID)
	case "answer_ask":
		return fmt.Sprintf("ask:%d", a.AskID)
	case "watchman_channel_post":
		// As agentbus.ParseChannel reads it: " target:05 " is target:5.
		name := strings.TrimSpace(a.Channel)
		if id, ok := strings.CutPrefix(name, "target:"); ok {
			if n, err := strconv.ParseInt(id, 10, 64); err == nil {
				name = fmt.Sprintf("target:%d", n)
			}
		}
		return "channel:" + name
	case criterionTasksTool:
		return fmt.Sprintf("criterion:%d", a.Criterion)
	case createTargetsTool, goalSetTool, "watchman_instruction_set":
		return "goal"
	}
	return ""
}

// The refusals of a write whose first call in the slot is not known to be
// done: it started and has no result (executing, or settled as interrupted),
// it was approved and not claimed (its child ended, or the apply lock was not
// taken), or it is a card.
var (
	errCheckinUnknown   = errors.New("not repeated in this check-in: the first call started and its result is not known; do not report it as done")
	errCheckinNotRun    = errors.New("not run in this check-in: it was approved but has not run; do not report it as done")
	errCheckinCardWaits = errors.New("not run in this check-in: it waits for the owner's Approve; do not report it as done")
)

// checkinOncePerSubject refuses a write whose tool and subject one of the
// turn's rows has already: the slot's rerun is a new model run and may word
// the same write otherwise (spec 2026-12-29-watchman-manager §2.5). A failed
// or rejected row does not count, except one settled as interrupted: its
// write may have landed. Only an applied one is called done. The row except
// (0 = none) is the write's own.
func checkinOncePerSubject(rows []db.AgentAction, except int64, tool string, args json.RawMessage) error {
	subject := CheckinSubject(tool, args)
	for _, r := range rows {
		if r.ID == except || r.Tool != tool || CheckinSubject(r.Tool, json.RawMessage(r.ArgsJSON)) != subject {
			continue
		}
		done := r.Status
		switch {
		case r.Status == "executing", r.Status == "failed" && r.Error == InterruptedReason:
			return errCheckinUnknown
		case r.Status == "failed" || r.Status == "rejected":
			continue
		case r.Status == "approved":
			return errCheckinNotRun
		case r.Status == "pending":
			return errCheckinCardWaits
		case r.Status == "applied" && r.ResultJSON != "":
			// Fenced as the first call's receipt was: a refusal is not.
			done = Fence(tool+" result", r.ResultJSON)
		}
		return fmt.Errorf("already done in this check-in: %s", done)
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

// armedScope refuses a session a check-in may not stop, close or restart: one
// of the goal's tree that Watchman does not have now in its own right.
// Another turn's binding passes.
func armedScope(tx *sql.Tx, b tools.Binding, sessionID int64) error {
	s, err := checkinSession(tx, b, sessionID)
	if err != nil || s.Through == 0 {
		return err
	}
	return &tools.ValidationError{Msg: fmt.Sprintf("session #%d is with Watchman only through session #%d: message it or answer its ask, "+
		"but do not stop, close or restart it", sessionID, s.Through)}
}

// speakScope refuses a session a check-in may not message or answer: one
// Watchman does not have now, in its own right or through its parent. Another
// turn's binding passes.
func speakScope(tx *sql.Tx, b tools.Binding, sessionID int64) error {
	_, err := checkinSession(tx, b, sessionID)
	return err
}

// checkinSession is session sessionID as Watchman has it under the check-in's
// goal, a refusal when it does not. Zero for another turn's binding.
func checkinSession(tx *sql.Tx, b tools.Binding, sessionID int64) (db.WatchmanGoalSession, error) {
	if !b.Unattended {
		return db.WatchmanGoalSession{}, nil
	}
	armed, err := db.WatchmanGoalSessionsTx(tx, b.GoalTargetID)
	if err != nil {
		return db.WatchmanGoalSession{}, err //nolint:wrapcheck // WatchmanGoalSessionsTx names the goal
	}
	for _, s := range armed {
		if s.ID == sessionID {
			return s, nil
		}
	}
	return db.WatchmanGoalSession{}, errNotHanded(sessionID)
}

// errNotHanded refuses an act on a session Watchman does not have.
func errNotHanded(sessionID int64) error {
	return refusedf("session #%d is not handed to Watchman; report it", sessionID)
}

// closeScope is close_session's goal scope: goalScope, and a check-in may also
// close a session that has finished, which armedScope leaves out, when the
// twin's own close after a merge may (db.WatchmanClosableSessions): by coverage
// of its own, on a done leaf, with nothing of it still waited for.
func closeScope(ctx context.Context) goalScopeFunc {
	return func(tx *sql.Tx, b tools.Binding, sessionID int64) error {
		if err := inGoalTree(tx, b, sessionID); err != nil || !b.Unattended {
			return err
		}
		var finished bool
		err := tx.QueryRowContext(ctx, `SELECT finished_at IS NOT NULL FROM terminal_sessions WHERE id = ? AND `+db.NotDeletingSQL, sessionID).Scan(&finished)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("reading session #%d: %w", sessionID, err)
		}
		if !finished {
			return armedScope(tx, b, sessionID)
		}
		closable, err := db.WatchmanClosableSessionsOn(ctx, tx, sessionID)
		if err != nil {
			return err //nolint:wrapcheck // names the read
		}
		if len(closable) == 0 {
			return &tools.ValidationError{Msg: fmt.Sprintf("session #%d has finished and may not be closed by Watchman now; report it", sessionID)}
		}
		return nil
	}
}

// stillActs is asked right before each effect of a check-in's stop, close or
// restart of the session: its turn still runs, and goalScope read again (own
// right only, as those tools need), since the turn may have ended or
// the owner taken the session back during the tool's slow steps. Another
// turn's binding passes.
func stillActs(ctx context.Context, d *db.DB, b tools.Binding, sessionID int64) error {
	return stillIn(ctx, d, b, sessionID, goalScope)
}

// stillStops is stillActs as the last check before tool stops the session's
// agent, or starts another in the place of one that does not run: and the owner
// wrote nothing since the gate. Not for a check after that: a refusal there
// would leave the session stopped and nothing started.
func stillStops(ctx context.Context, d *db.DB, b tools.Binding, tool string, sessionID int64) error {
	if err := stillActs(ctx, d, b, sessionID); err != nil {
		return err
	}
	return ownerStillQuiet(ctx, b, tool, sessionID)
}

// ownerStillQuiet asks a check-in's SessionGate again. Another turn's binding
// passes.
func ownerStillQuiet(ctx context.Context, b tools.Binding, tool string, sessionID int64) error {
	if !b.Unattended || b.SessionGate == nil {
		return nil
	}
	return b.SessionGate(ctx, tool, sessionID)
}

// stillCloses is stillActs for close_session, by its own scope (closeScope), and
// then what the owner wrote: the close's own save may be the first to read a
// line that came after the gate.
func stillCloses(ctx context.Context, d *db.DB, b tools.Binding, sessionID int64) error {
	if err := stillIn(ctx, d, b, sessionID, closeScope(ctx)); err != nil {
		return err
	}
	return ownerStillQuiet(ctx, b, "close_session", sessionID)
}

func stillIn(ctx context.Context, d *db.DB, b tools.Binding, sessionID int64, scope goalScopeFunc) error {
	if !b.Unattended {
		return nil
	}
	if err := b.UnattendedTurnRuns(); err != nil {
		return inWords("this check-in has ended", err)
	}
	err := readGoalScope(ctx, d, b, sessionID, scope)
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
