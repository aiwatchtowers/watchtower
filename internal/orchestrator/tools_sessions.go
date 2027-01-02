package orchestrator

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"
	"time"

	"watchtower/internal/agentkind"
	"watchtower/internal/askanswer"
	"watchtower/internal/asks"
	"watchtower/internal/db"
	"watchtower/internal/sessionfeed"
	"watchtower/internal/sessionmsg"
	"watchtower/internal/tools"
	"watchtower/internal/watchmanact"
	"watchtower/internal/workbenchfolders"
	"watchtower/internal/workbenchgit"
)

// sessionResult is what a session write returns: Line, the feed's sentence;
// SessionID, the session it started (the feed's Open #N link) or acted on.
type sessionResult struct {
	Line      string `json:"line"`
	SessionID int64  `json:"session_id,omitempty"`
	State     string `json:"state,omitempty"`
	Stopped   int64  `json:"stopped_session_id,omitempty"`
	MessageID int64  `json:"message_id,omitempty"`
	Delivery  string `json:"delivery,omitempty"`
	// closed: a close whose row is gone (Line says the same in words).
	closed bool
}

type startArgs struct {
	TargetID int64  `json:"target_id,omitempty" jsonschema:"the project's target to work on; give this or prompt"`
	Prompt   string `json:"prompt,omitempty" jsonschema:"what the session does, when it has no target"`
	Folder   string `json:"folder,omitempty" jsonschema:"the project folder's name to start in; empty = the home folder"`
	Agent    string `json:"agent,omitempty"` // described in startProjectSessionTool
	// ParentSessionID makes the new session that session's sub-session. It
	// must be in the goal's tree; 0 is the default parent (goalParent).
	// There is no hand-over argument: the input schema refuses a
	// `watchman` key, as a session is handed over with the Watchman button
	// on its strip (#3058).
	ParentSessionID int64  `json:"parent_session_id,omitempty" jsonschema:"the session to start under. Empty = under the goal's oldest live root; with a target and no live root the start takes no parent; with neither, under the oldest live session."`
	Reason          string `json:"reason"`
}

// startProjectSessionTool names the agents a start may pick in the agent
// argument's description, which a struct tag cannot.
func startProjectSessionTool(deps ToolDeps) *tools.Tool {
	t := startProjectSession(deps)
	t.InputSchema.Properties["agent"].Description = agentkind.LaunchChoices("or") + "; empty = the default agent"
	return t
}

func startProjectSession(deps ToolDeps) *tools.Tool {
	return goalWriteTool("start_project_session",
		"Start a session in this project: on one of its targets, or with a prompt. It starts at once; the feed links the new session.",
		deps,
		func(a *startArgs) error {
			a.Prompt, a.Folder, a.Agent = strings.TrimSpace(a.Prompt), strings.TrimSpace(a.Folder), strings.TrimSpace(a.Agent)
			if err := needReason(&a.Reason); err != nil {
				return err
			}
			if a.TargetID <= 0 && a.Prompt == "" {
				return errors.New("give target_id or prompt")
			}
			if a.TargetID < 0 {
				return errors.New("target_id must be positive")
			}
			if a.ParentSessionID < 0 {
				return errors.New("parent_session_id must be positive")
			}
			if a.Agent != "" {
				if _, err := agentkind.ParseLaunchable(a.Agent); err != nil {
					return agentkind.LaunchRefusal("agent", a.Agent, err)
				}
			}
			return checkHardLimit(a.Prompt)
		},
		func(ctx context.Context, d *db.DB, a startArgs, wb int64) error {
			if a.TargetID > 0 {
				if err := targetIn(ctx, d, wb, a.TargetID); err != nil {
					return err
				}
			}
			if a.ParentSessionID > 0 { // another project's is not found
				if _, err := sessionIn(ctx, d, wb, a.ParentSessionID); err != nil {
					return err
				}
			}
			_, err := folderID(ctx, d, wb, a.Folder)
			return err
		},
		func(ctx context.Context, d *db.DB, a startArgs, b tools.Binding) error {
			return goalStart(ctx, d, deps, a, b)
		},
		runStart)
}

func runStart(ctx context.Context, d *db.DB, deps ToolDeps, a startArgs, call tools.Call) (any, error) {
	if call.Binding.Unattended {
		return runCheckinStart(ctx, d, deps, a, call.Binding)
	}
	if deps.Start == nil {
		return nil, errors.New("no session starter in this process")
	}
	wb := call.Binding.WorkbenchID
	folder, err := folderID(ctx, d, wb, a.Folder)
	if err != nil {
		return nil, err
	}
	// The start joins the goal's tree (spec §3.4), read under the apply
	// lock, just before the start (goalWriteTool refused a binding with no
	// goal).
	parent, err := goalParent(ctx, d, deps, a, call.Binding)
	if err != nil {
		return nil, err
	}
	res, err := deps.Start(ctx, StartRequest{WorkbenchID: wb, TargetID: a.TargetID, Brief: a.Prompt, Agent: a.Agent,
		FolderID: folder, ParentSessionID: parent})
	if err != nil {
		if res.SessionID > 0 {
			return nil, fmt.Errorf("session #%d failed to start: %w", res.SessionID, err)
		}
		return nil, fmt.Errorf("the session did not start: %w", err)
	}
	out := sessionResult{Line: fmt.Sprintf("Started session #%d", res.SessionID), SessionID: res.SessionID, State: res.State}
	if parent > 0 {
		out.Line += fmt.Sprintf(" under #%d", parent)
	}
	return out, nil
}

// targetIn refuses a target that is not the project's.
func targetIn(ctx context.Context, q db.Querier, wb, id int64) error {
	var one int
	err := q.QueryRowContext(ctx, `SELECT 1 FROM targets WHERE id = ? AND project_id = ?`, id, wb).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return notFound("target", id)
	}
	if err != nil {
		return fmt.Errorf("reading target #%d: %w", id, err)
	}
	return nil
}

// folderID is the project's live folder named name (NOCASE, as folder names
// are unique); "" is the home folder, 0.
func folderID(ctx context.Context, d *db.DB, wb int64, name string) (int64, error) {
	if name == "" {
		return 0, nil
	}
	folders, err := d.WorkbenchFolders(ctx, wb, false)
	if err != nil {
		return 0, fmt.Errorf("reading the project's folders: %w", err)
	}
	names := make([]string, 0, len(folders))
	for _, f := range folders {
		if strings.EqualFold(f.Name, name) {
			return f.ID, nil
		}
		names = append(names, f.Name)
	}
	return 0, &tools.ValidationError{Msg: fmt.Sprintf("this project has no folder %q (it has: %s)", name, strings.Join(names, ", "))}
}

type sessionArgs struct {
	SessionID int64  `json:"session_id" jsonschema:"the project's session"`
	Reason    string `json:"reason"`
}

func checkSessionArgs(a *sessionArgs) error {
	if err := needReason(&a.Reason); err != nil {
		return err
	}
	if a.SessionID <= 0 {
		return errors.New("session_id is required")
	}
	return nil
}

// sessionIn is the project's agent session id; a shell, a gone row or
// another project's session is not found.
func sessionIn(ctx context.Context, d *db.DB, wb, id int64) (*db.TerminalSession, error) {
	s, ok, err := sessionmsg.LoadSession(ctx, d, id)
	if err != nil {
		return nil, err //nolint:wrapcheck // LoadSession names the session
	}
	if !ok || !sessionmsg.IsPeer(s, wb) {
		return nil, notFound("session", id)
	}
	return s, nil
}

func scopeSession(ctx context.Context, d *db.DB, a sessionArgs, wb int64) error {
	_, err := sessionIn(ctx, d, wb, a.SessionID)
	return err
}

// runOf is the session's running launch: running false when the host lists
// none or it exited.
func runOf(ctx context.Context, deps ToolDeps, id int64) (askanswer.LiveRun, bool, error) {
	if deps.Run == nil || deps.Stop == nil {
		return askanswer.LiveRun{}, false, errors.New("no session host in this process")
	}
	run, ok, err := deps.Run(ctx, id)
	if err != nil {
		return run, false, fmt.Errorf("reading #%d's run: %w", id, err)
	}
	return run, ok && !run.Exited, nil
}

// stopLaunch stops the launch run read; a session restarted meanwhile is
// left running.
func stopLaunch(ctx context.Context, deps ToolDeps, id int64, run askanswer.LiveRun) error {
	err := deps.Stop(ctx, id, run.Run)
	if errors.Is(err, watchmanact.ErrRunChanged) {
		return refusedf("#%d was restarted meanwhile; not stopped", id)
	}
	if err != nil {
		return fmt.Errorf("#%d was not stopped: %w", id, err)
	}
	return nil
}

// goalSession is stop_session's and restart_session's goal scope: the
// session is in the goal's tree.
func goalSession(ctx context.Context, d *db.DB, a sessionArgs, b tools.Binding) error {
	return goalSessionIn(ctx, d, b, a.SessionID)
}

// goalSessionClose is close_session's goal scope (closeScope).
func goalSessionClose(ctx context.Context, d *db.DB, a sessionArgs, b tools.Binding) error {
	return readGoalScope(ctx, d, b, a.SessionID, closeScope(ctx))
}

// goalStart is start_project_session's goal scope: a target-bound start is
// on a target under the goal; the session lands in the goal's tree
// (goalParent). It hands nothing over: the start has no such argument (a
// hand-over is the session strip's Watchman button, #3058).
func goalStart(ctx context.Context, d *db.DB, deps ToolDeps, a startArgs, b tools.Binding) error {
	if a.TargetID > 0 {
		if err := targetUnderGoal(d, b, a.TargetID); err != nil {
			return err
		}
	}
	if b.Unattended {
		return checkinStart(d, a)
	}
	_, err := goalParent(ctx, d, deps, a, b)
	return err
}

// targetUnderGoal refuses a target that is neither the chat's goal nor below
// it.
func targetUnderGoal(d *db.DB, b tools.Binding, target int64) error {
	under, err := d.InTicketSubtree(b.WorkbenchID, b.GoalTargetID, target)
	if err != nil {
		return err //nolint:wrapcheck // InTicketSubtree names both targets
	}
	if !under {
		return &tools.ValidationError{Msg: fmt.Sprintf("target #%d is not under this goal", target)}
	}
	return nil
}

// goalParent is the parent of a start from goal chat b (spec §3.4): the
// parent_session_id asked for, which must be in the goal's tree, else the
// tree's oldest live root (liveParent), else none for a target-bound start
// (its target keeps it in the tree) and the oldest live session for a
// prompt-only one. A start with no
// parent joins the tree only by its target: a prompt-only start then has
// nothing to put it there, so it is refused rather than started outside the
// goal's reach. Either parent passes start_session's sub-session limits
// (tools.SubSessionLimits), so a goal chat nests no deeper and runs no more
// sub-sessions under one root than a session's own start_session.
func goalParent(ctx context.Context, d *db.DB, deps ToolDeps, a startArgs, b tools.Binding) (int64, error) {
	parent, err := goalParentIn(ctx, d, deps, a, b)
	if err != nil || parent == 0 {
		return 0, err
	}
	if err := tools.SubSessionLimits(ctx, d, deps.liveFunc(), parent); err != nil {
		return 0, err //nolint:wrapcheck // a ValidationError the chat reads, or the host read's own error
	}
	return parent, nil
}

func goalParentIn(ctx context.Context, d *db.DB, deps ToolDeps, a startArgs, b tools.Binding) (int64, error) {
	tx, err := d.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return 0, fmt.Errorf("reading the goal's sessions: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if a.ParentSessionID > 0 {
		return a.ParentSessionID, goalScope(tx, b, a.ParentSessionID)
	}
	tree, err := db.GoalSessionTreeTx(tx, b.GoalTargetID)
	if err != nil {
		return 0, err //nolint:wrapcheck // GoalSessionTreeTx names the goal
	}
	// The host is asked after the read: no host call inside the transaction.
	_ = tx.Rollback()
	root, oldest, err := liveParent(ctx, deps.liveFunc(), tree)
	if err != nil {
		return 0, &tools.ValidationError{Msg: "can't tell which sessions run now; try again once the session host is up"}
	}
	switch {
	case root != 0:
		return root, nil
	case a.TargetID > 0:
		// No live root: the target keeps the session in the tree (spec §3.4).
		return 0, nil
	case oldest != 0:
		return oldest, nil
	}
	return 0, &tools.ValidationError{Msg: "this goal has no running session to start under; give a target under the goal"}
}

// liveParent reads the default parents in the goal's tree: root is its
// oldest (lowest id) live root, oldest its oldest live session (a finished
// root's running child; a prompt-only start's parent when no root is live),
// each 0 when there is none. Live is the tree's own state
// (starting or running: not finished, not failed; rows being deleted are
// not in the tree) and the host's run (live): a row the host does not run
// is stale, never a parent. A root is a row whose parent is none or not in
// the tree. A host read that fails is the error.
func liveParent(ctx context.Context, live sessionmsg.LiveFunc, tree []db.GoalTreeSession) (root, oldest int64, err error) {
	in := make(map[int64]bool, len(tree))
	for _, s := range tree {
		in[s.ID] = true
	}
	for _, s := range tree {
		if s.State != "running" && s.State != "starting" {
			continue
		}
		ok, err := live(ctx, s.ID)
		if err != nil {
			return 0, 0, err
		}
		if !ok {
			continue
		}
		if oldest == 0 || s.ID < oldest {
			oldest = s.ID
		}
		if !in[s.ParentSessionID] && (root == 0 || s.ID < root) {
			root = s.ID
		}
	}
	return root, oldest, nil
}

func stopSessionTool(deps ToolDeps) *tools.Tool {
	return goalWriteTool("stop_session", "Stop a running session of this project.", deps, checkSessionArgs, scopeSession, goalSession,
		func(ctx context.Context, d *db.DB, deps ToolDeps, a sessionArgs, call tools.Call) (any, error) {
			run, running, err := runOf(ctx, deps, a.SessionID)
			if err != nil {
				return nil, err
			}
			if !running {
				return nil, refusedf("#%d is not running", a.SessionID)
			}
			if err := stillStops(ctx, d, call.Binding, "stop_session", a.SessionID); err != nil {
				return nil, err
			}
			if err := stopLaunch(ctx, deps, a.SessionID, run); err != nil {
				return nil, err
			}
			return sessionResult{Line: fmt.Sprintf("Stopped session #%d", a.SessionID), Stopped: a.SessionID}, nil
		})
}

func restartSessionTool(deps ToolDeps) *tools.Tool {
	return dropLongCallArg(goalWriteTool("restart_session",
		"Restart a session of this project: stop it, then start a new one on the same target in the same worktree.",
		deps, checkRestartArgs,
		func(ctx context.Context, d *db.DB, a restartArgs, wb int64) error {
			if _, err := sessionIn(ctx, d, wb, a.SessionID); err != nil {
				return cmp.Or(longCallGone(a, err), err)
			}
			return nil
		},
		func(ctx context.Context, d *db.DB, a restartArgs, b tools.Binding) error {
			// The goal's scope first: a check-in that may not restart it at all
			// is told so, not to start a new one.
			if err := goalSession(ctx, d, a.sessionArgs, b); err != nil {
				return err
			}
			target, err := d.SessionTicket(a.SessionID)
			if err != nil {
				return err //nolint:wrapcheck // SessionTicket names the session
			}
			if target == 0 {
				return &tools.ValidationError{Msg: fmt.Sprintf("#%d has no target to restart on; start a new session instead", a.SessionID)}
			}
			return notWorking(ctx, d, deps, b, a.SessionID)
		},
		runRestart))
}

// stopChecked stops the launch a restart replaces, after asking again what the
// steps since the first checks may have changed: whether a check-in's session
// works now, whether the call of the card's yes still runs, and last whether
// the owner took a check-in's session back or wrote in it. A failed stop starts nothing: two
// sessions would work one worktree.
func stopChecked(ctx context.Context, d *db.DB, deps ToolDeps, a restartArgs, b tools.Binding, run askanswer.LiveRun) error {
	if err := notWorking(ctx, d, deps, b, a.SessionID); err != nil {
		return err
	}
	if err := longCallRuns(ctx, d, deps, a, run, true); err != nil {
		return err
	}
	if err := stillStops(ctx, d, b, "restart_session", a.SessionID); err != nil {
		return err
	}
	return stopLaunch(ctx, deps, a.SessionID, run)
}

func runRestart(ctx context.Context, d *db.DB, deps ToolDeps, a restartArgs, call tools.Call) (any, error) {
	if deps.StartIn == nil {
		return nil, errors.New("no session starter in this process")
	}
	old, err := sessionIn(ctx, d, call.Binding.WorkbenchID, a.SessionID)
	if err != nil {
		return nil, cmp.Or(longCallGone(a, err), err)
	}
	target, err := d.SessionTicket(a.SessionID)
	if err != nil {
		return nil, err //nolint:wrapcheck // SessionTicket names the session
	}
	wb := call.Binding.WorkbenchID
	bench, err := d.GetWorkbench(wb)
	if err != nil {
		return nil, fmt.Errorf("reading the project: %w", err)
	}
	parent, err := restartParent(ctx, d, old)
	if err != nil {
		return nil, err
	}
	inherited, err := db.SessionTargetInherited(ctx, d, a.SessionID)
	if err != nil {
		return nil, err //nolint:wrapcheck // SessionTargetInherited names the session
	}
	// Where the agent works (the stall restart's rule): read before the stop,
	// so a place that cannot be read stops nothing.
	dir, folder, err := watchmanact.RestartPlace(ctx, d, db.ArmedSession{SessionID: a.SessionID, WorkbenchID: wb,
		Folder: old.FolderPath, WorkbenchFolder: bench.FolderPath, TargetID: target, Kind: old.Kind})
	if err != nil {
		return nil, err //nolint:wrapcheck // RestartPlace names what it read
	}
	// The start's own folder check, before the stop: a folder gone or
	// without Watchtower's install would refuse the start after it.
	if deps.CheckFolder != nil {
		if err := deps.CheckFolder(ctx, wb, folder, parent != 0); err != nil {
			return nil, fmt.Errorf("%w; nothing was stopped", err)
		}
	}
	// This start is Watchman's: an agent it may not start is refused here,
	// before the stop too.
	if deps.CheckAgent != nil {
		if err := deps.CheckAgent(ctx, old.Kind); err != nil {
			return nil, fmt.Errorf("%w; nothing was stopped", err)
		}
	}
	run, running, err := runOf(ctx, deps, a.SessionID)
	if err != nil {
		if a.LongCallStartedAt != "" {
			return nil, uncheckedYes(d, a)
		}
		return nil, err
	}
	if err := longCallRuns(ctx, d, deps, a, run, running); err != nil {
		return nil, err
	}
	// Watchman's restart hands the new session over in the old one's place: a
	// check-in's, and the owner's yes on Watchman's long-call card while the
	// session is Watchman's still. Taken back since, the yes is the owner's
	// own restart, which hands nothing on.
	handsOver := call.Binding.Unattended
	if a.LongCallStartedAt != "" {
		if handsOver, err = d.WatchmanSessionArmed(a.SessionID); err != nil {
			log.Printf("orchestrator: restart_session: #%d was not checked (%T)", a.SessionID, err)
			return nil, uncheckedYes(d, a)
		}
	}
	var carried []int64
	if handsOver {
		// The handover asks its hand-over moves to the new session, which must
		// know of them; read before the stop, so a failed read stops nothing.
		if carried, err = d.WatchmanCarriedHandoverAsks(ctx, a.SessionID); err != nil {
			if a.LongCallStartedAt != "" {
				log.Printf("orchestrator: restart_session: #%d was not checked (%T)", a.SessionID, err)
				return nil, uncheckedYes(d, a)
			}
			return nil, fmt.Errorf("%w; nothing was stopped", err)
		}
	}
	if err := stillActs(ctx, d, call.Binding, a.SessionID); err != nil {
		return nil, err
	}
	place := watchmanact.StartPlace{WorkbenchID: wb, TargetID: target,
		Dir: dir, Agent: old.Kind, FolderID: folder, ParentSessionID: parent, TargetInherited: inherited, Restart: true}
	if call.Binding.Unattended {
		if !running {
			if err := noneRunsAt(ctx, d, deps, place, a.SessionID, bench.FolderPath); err != nil {
				return nil, err
			}
		} else if busy, err := chainBusy(ctx, d, deps, a.SessionID, 0); err != nil {
			return nil, fmt.Errorf("%w; nothing was stopped", err)
		} else if busy != "" { // the last look before the launch would refuse
			return nil, fmt.Errorf("#%d is not restarted: %s; nothing was stopped", a.SessionID, busy)
		}
		// The start's limits and holds, before the stop: the claim asks again.
		if err := watchmanact.CheckinRestartHeld(ctx, checkinTwin(d, deps), a.SessionID, place); err != nil {
			return nil, fmt.Errorf("#%d is not restarted: %w; nothing was stopped", a.SessionID, err)
		}
	}
	if running {
		if err := stopChecked(ctx, d, deps, a, call.Binding, run); err != nil {
			return nil, err
		}
	} else if err := stillStops(ctx, d, call.Binding, "restart_session", a.SessionID); err != nil {
		return nil, err
	}
	// The brief says who restarted: a check-in turn is nobody's own, and
	// neither is a checkout its start makes.
	actor := "The owner"
	if call.Binding.Unattended {
		actor = "Watchman"
		ctx = workbenchgit.WithUnattendedCheckout(ctx)
	}
	// The prefix is Watchman's: Go wrote these words also when the owner asked for
	// the restart, and they must not read as a line of his.
	place.Brief = fmt.Sprintf(sessionfeed.WatchmanPrefix+"Target #%d.\nWorktree: %s\n%s restarted session #%d from %s; pick up from the branch's state.",
		target, dir, actor, a.SessionID, chatName(call.Binding))
	// Again after the stop, which waits for the agent's exit.
	var id, handedTo int64
	var kept bool
	if err = stillActs(ctx, d, call.Binding, a.SessionID); err == nil {
		switch {
		case call.Binding.Unattended:
			// Not handed over, it does not start: the asks are its own.
			if len(carried) > 0 {
				place.Brief += "\n" + watchmanact.InheritLine(carried)
			}
			id, handedTo, kept, err = startReplacement(ctx, d, deps, call.Binding, a.SessionID, place)
		case handsOver:
			id, handedTo, kept, err = startOnYes(ctx, d, deps, a.SessionID, place, carried)
		default:
			if id, err = deps.StartIn(ctx, place); err != nil {
				err = inWords(startFailedWords, err)
			}
		}
	}
	stays := ""
	if kept {
		stays = staysHandedWords(ctx, d, a.SessionID)
	}
	if err != nil {
		if handedTo != 0 {
			// The hand-over is an effect, so the write is applied without a stop
			// too (stoppedOnly).
			out := sessionResult{SessionID: handedTo}
			found := "was not running"
			if running {
				found, out.Stopped = "stopped", a.SessionID
			}
			line := fmt.Sprintf("#%d %s; its work was handed over to #%d, which did not start", a.SessionID, found, handedTo)
			if why := lineWords(err); why != startFailedWords {
				line += ": " + why
			}
			out.Line = appliedLine("restart_session", a.SessionID, inWords(line, err)) + stays
			return out, nil
		}
		if running {
			err = wordedf("#%d stopped, not started again: %w", a.SessionID, err)
			if call.Binding.Unattended {
				return stoppedOnly("restart_session", a.SessionID, err), nil
			}
			if a.LongCallStartedAt != "" {
				return nil, errors.New(appliedLine("restart_session", a.SessionID, err)) // the card shows words only
			}
			return nil, err
		}
		return nil, fmt.Errorf("#%d was not running and did not start again: %w", a.SessionID, err)
	}
	out := sessionResult{Line: fmt.Sprintf("#%d was not running; started #%d", a.SessionID, id), SessionID: id}
	if running {
		out.Line, out.Stopped = fmt.Sprintf("Restarted session #%d as #%d", a.SessionID, id), a.SessionID
	}
	out.Line += stays
	if call.Binding.Unattended || handedTo != 0 {
		return out, nil // handed over before its launch
	}
	// The new session runs; a hand-over that fails leaves the worktree with
	// the stopped one (as before the restart) and says so.
	if err := d.HandOverSessionWorktree(a.SessionID, id); err != nil {
		log.Printf("orchestrator: restart_session: #%d's worktree not handed over to #%d (%T)", a.SessionID, id, err)
		out.Line += fmt.Sprintf("; its worktree stays with #%d: the worktree could not be handed over", a.SessionID)
	}
	return out, nil
}

// restartParent is the parent the session that replaces old gets, 0 for none.
// The new session keeps the old one's parent (spec §3.5), so a sub-session
// stays one and stays in its goal's tree. A parent being removed would refuse
// the start after the stop: it stops nothing.
func restartParent(ctx context.Context, d *db.DB, old *db.TerminalSession) (int64, error) {
	if !old.ParentSessionID.Valid {
		return 0, nil
	}
	parent := old.ParentSessionID.Int64
	if _, ok, err := sessionmsg.LoadSession(ctx, d, parent); err != nil {
		return 0, err //nolint:wrapcheck // LoadSession names the session
	} else if !ok {
		return 0, refusedf("#%d's parent session #%d is being removed; nothing was stopped", old.ID, parent)
	}
	return parent, nil
}

// staysHandedWords is the end of a restart's line for the replaced session id
// that Watchman keeps too, with why.
func staysHandedWords(ctx context.Context, d *db.DB, id int64) string {
	why := "its open work (a review, merge or handover)"
	if covers, err := d.WatchmanCoversLiveSubSession(ctx, id); err != nil {
		log.Printf("orchestrator: restart_session: %v", err) // the line names the other reason only
	} else if covers {
		why = "its live sub-session or " + why
	}
	return fmt.Sprintf("; #%d stays handed to Watchman too, for %s", id, why)
}

// startFailedWords is a line's reason for a start that failed by itself.
const startFailedWords = "the start failed"

// checkinTwin is the start path a check-in's restart goes by
// (watchmanact.RestartForCheckin) over this process's own seams.
func checkinTwin(d *db.DB, deps ToolDeps) watchmanact.TwinDeps {
	return watchmanact.TwinDeps{DB: d, Clock: deps.now, Live: deps.Run, CheckAgent: deps.CheckAgent, StartSessionIn: deps.StartIn}
}

// startReplacement starts, for the check-in b, the session that replaces the
// stopped session old at place. handedTo is the new session once old's work is
// its (0 = not handed over), also when it then did not start; kept is
// db.HandOverCheckinRestart's. err's line words say why it does not run.
func startReplacement(ctx context.Context, d *db.DB, deps ToolDeps, b tools.Binding, old int64, place watchmanact.StartPlace,
) (id, handedTo int64, kept bool, err error) {
	before, rootsErr := watchmanact.ArmedRoots(ctx, d)
	if rootsErr != nil {
		log.Printf("orchestrator: restart_session: the armed worktrees could not be read (%T)", rootsErr)
	}
	var refused error // in words
	// Later check-ins act on the new session only when it is handed to
	// Watchman, as the stopped one was; before its agent starts, so no brief is
	// typed into a session outside it. A failure starts no agent and leaves the
	// work with the stopped session, for a later check-in. Asked again here:
	// placing the session takes a while.
	place.HandOver = func(ctx context.Context, newID int64) error {
		if refused = stillActs(ctx, d, b, old); refused != nil {
			return refused
		}
		if kept, refused = handOverCheckin(d, old, newID); refused != nil {
			return refused
		}
		handedTo = newID
		nameToGuard(ctx, d, deps.Workspace, newID)
		return nil
	}
	// Between the hand-over and the launch the owner may open the stopped
	// session, or another one of its chain, again, and another writer may restart
	// one. He may also take the new session back: that is read last, for the host
	// takes a while to answer (a Take back after it is one of a running session).
	place.BeforeLaunch = func(ctx context.Context, newID int64) error {
		busy, err := chainBusy(ctx, d, deps, old, newID)
		if err != nil {
			refused = inWords(chainUnread, err)
			return refused
		}
		if busy != "" {
			refused = inWords(busy, errors.New("another session of the chain of restarts runs"))
			return refused
		}
		armed, err := d.WatchmanSessionOwnArmed(ctx, newID)
		if err != nil {
			refused = inWords("whether it is still handed to Watchman could not be read", err)
		} else if !armed {
			refused = inWords("it is not handed to Watchman any more", db.ErrWatchmanTakenBack)
		}
		return refused
	}
	id, err = watchmanact.RestartForCheckin(ctx, checkinTwin(d, deps), old, place, func() error { return stillActs(ctx, d, b, old) })
	syncHandedOver(ctx, d, deps.Workspace, before, handedTo)
	if err == nil {
		return id, handedTo, kept, nil
	}
	var held watchmanact.CheckinRefusal
	var said *worded
	switch {
	case refused != nil:
		err = inWords(lineWords(refused), err)
	case errors.As(err, &held) || errors.As(err, &said):
	default:
		err = inWords(startFailedWords, err)
	}
	return 0, handedTo, kept, err
}

// startOnYes starts, for the owner's yes on the long-call card of session old,
// the session that replaces it at place. old was Watchman's before the stop, so
// its work and carried, its open handover asks, go to the new session; taken
// back meanwhile, the yes is the owner's own restart, which hands nothing on
// and hears of no asks. The results are startReplacement's.
func startOnYes(ctx context.Context, d *db.DB, deps ToolDeps, old int64, place watchmanact.StartPlace, carried []int64,
) (id, handedTo int64, kept bool, err error) {
	before, rootsErr := watchmanact.ArmedRoots(ctx, d)
	if rootsErr != nil {
		log.Printf("orchestrator: restart_session: the armed worktrees could not be read (%T)", rootsErr)
	}
	// The claim that a check-in's and the stall watch's restart take too: the
	// first has the restart and the other starts nothing. Taken before the new
	// session's row, so a yes that gives way hands nothing over.
	claim, busy, err := d.ClaimWatchmanOwnerRestart(ctx, old, place.TargetID, deps.now())
	if err != nil {
		return 0, 0, false, inWords(chainUnread, err)
	}
	if busy {
		return 0, 0, false, inWords(chainStarting, errors.New("another restart of the chain is claimed"))
	}
	defer func() { settleYes(ctx, d, claim, id, handedTo, place.Agent) }()
	// A run no pending claim tells of: a restart just made, or a session the
	// owner opened himself. The second look, right before the launch, is for the
	// latter: he takes no claim.
	noOtherRuns := func(ctx context.Context, starting int64) error {
		runs, err := chainRuns(ctx, d, deps, old, starting, true)
		if err != nil {
			return inWords(chainUnread, err)
		}
		if runs != "" {
			return inWords(runs, errors.New("another session of the chain of restarts runs"))
		}
		return nil
	}
	if err := noOtherRuns(ctx, 0); err != nil {
		return 0, 0, false, err
	}
	var refused error // in words
	place.HandOver = func(ctx context.Context, newID int64) error {
		handedKept, err := handOverCheckin(d, old, newID)
		switch {
		case err == nil:
			handedTo, kept = newID, handedKept
			nameToGuard(ctx, d, deps.Workspace, newID)
		case !errors.Is(err, db.ErrWatchmanTakenBack):
			refused = err
		}
		return refused
	}
	place.BriefTail = func() string {
		if handedTo == 0 || len(carried) == 0 {
			return ""
		}
		return "\n" + watchmanact.InheritLine(carried)
	}
	place.BeforeLaunch = func(ctx context.Context, newID int64) error {
		refused = noOtherRuns(ctx, newID)
		return refused
	}
	id, err = deps.StartIn(db.WithWatchmanStartClaim(ctx, claim), place)
	syncHandedOver(ctx, d, deps.Workspace, before, handedTo)
	if handedTo != 0 && errors.Is(err, watchmanact.ErrAlreadyRuns) {
		id, err = handedTo, nil // another client launched its row: it runs
	}
	if err == nil {
		return id, handedTo, kept, nil
	}
	why := startFailedWords
	if refused != nil {
		why = lineWords(refused)
	}
	return 0, handedTo, kept, inWords(why, err)
}

// settleYes ends the start claim of the yes's restart: made when session id
// runs, failed when the work went to handedTo and its agent did not start. With
// nothing handed over it is dropped: nothing started, or the start is the
// owner's own restart of a session taken back. A claim not settled, as when the
// process dies, holds Watchman's restarts of the session for
// db.WatchmanStartInFlight.
func settleYes(ctx context.Context, d *db.DB, claim, id, handedTo int64, agent string) {
	ctx = context.WithoutCancel(ctx)
	var err error
	switch {
	case handedTo == 0:
		err = d.DropWatchmanStart(ctx, claim)
	case id == 0:
		err = d.FailWatchmanStart(claim, handedTo)
	default:
		err = d.MarkWatchmanStartMade(ctx, claim, id, agent)
	}
	if err != nil {
		log.Printf("orchestrator: restart_session: the start claim %d was not settled (%T)", claim, err)
	}
}

// syncHandedOver installs the git hooks of session handedTo's worktree (0 =
// none was handed over) and writes the guard's list again. Only after the
// start: the hand-over runs under the workbench's placement lock, and this
// reads every armed worktree. before is ArmedRoots from before the start.
func syncHandedOver(ctx context.Context, d *db.DB, workspace string, before map[string]bool, handedTo int64) {
	if handedTo == 0 || workspace == "" {
		return
	}
	if res := watchmanact.SyncArming(ctx, workspace, d, before, nil); res.SidecarError != "" {
		log.Printf("orchestrator: restart_session: the guard's list of armed sessions does not name #%d yet; the daemon writes it at its next cycle", handedTo)
	}
}

// guardSidecarWait bounds nameToGuard, which runs under the workbench's
// placement lock.
const guardSidecarWait = 5 * time.Second

// nameToGuard writes the guard's list of armed sessions, so that it names
// session id, just handed to Watchman, before its agent starts: the guard reads
// it when it cannot read the database. A failure does not hold the start; the
// list is written again after it and at the daemon's next cycle.
func nameToGuard(ctx context.Context, d *db.DB, workspace string, id int64) {
	if workspace == "" {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, guardSidecarWait)
	defer cancel()
	if _, err := watchmanact.RefreshSidecar(ctx, workspace, d); err != nil {
		log.Printf("orchestrator: restart_session: the guard's list of armed sessions does not name #%d before its start (%T)", id, err)
	}
}

// handOverCheckin is db.HandOverCheckinRestart, its refusal in words.
func handOverCheckin(d *db.DB, oldID, newID int64) (kept bool, err error) {
	if kept, err = d.HandOverCheckinRestart(oldID, newID); err != nil {
		if errors.Is(err, db.ErrWatchmanTakenBack) {
			return false, inWords("it is not handed to Watchman any more", err)
		}
		return false, inWords("its worktree could not be handed over", err)
	}
	return kept, nil
}

// noneRunsAt refuses a check-in's restart of session id, which does not run,
// at place p while what would share its work runs, by the session host and not
// by the row (a finished session may still run): another session of id's chain
// of Watchman's restarts (one that replaced id already, when an earlier restart
// left id handed over for its open work, or one that id replaced), which may
// also be only starting (chainBusy), or another session of the target in p's
// folder. The workbench's own folder,
// home or p's, is every session's: there only an unfinished one newer than id
// blocks. It may be the owner's own restart of id, which takes no start claim,
// so nothing else tells of it. The start itself does not look; one that starts
// after this look is not seen.
func noneRunsAt(ctx context.Context, d *db.DB, deps ToolDeps, p watchmanact.StartPlace, id int64, home string) error {
	if busy, err := chainBusy(ctx, d, deps, id, 0); err != nil {
		return err
	} else if busy != "" {
		return refusedf("#%d was not running and %s; nothing was started", id, busy)
	}
	shared := home
	if p.FolderID != 0 {
		f, err := d.WorkbenchFolderByID(ctx, p.FolderID)
		if err != nil {
			return err //nolint:wrapcheck // names the folder
		}
		shared = f.FolderPath
	}
	inShared := workbenchgit.SamePath(p.Dir, shared)
	at, err := sessionsAt(ctx, d, p.WorkbenchID, p.TargetID, id, p.Dir, inShared)
	if err != nil {
		return err
	}
	runs := func(ids []int64, words string) error {
		for _, o := range ids {
			if _, live, err := runOf(ctx, deps, o); err != nil {
				return err
			} else if live {
				return refusedf("#%d was not running and "+words+"; nothing was started", id, o)
			}
		}
		return nil
	}
	if inShared {
		return runs(at, "#%d, a newer session of its target, runs in the same folder")
	}
	return runs(at, runsInWorktree)
}

const (
	runsInWorktree = "#%d runs in its worktree already"
	chainStarting  = "another session of its chain of restarts is starting"
	chainUnread    = "whether a session of its chain of restarts runs could not be read"
)

// chainBusy says in the owner's words which other session of id's chain of
// Watchman's restarts runs, by the session host, or is being started; "" = none.
// A restart the stall watch owes one of them counts as a start: that one waits
// for claims and runs alone (watchmanact.chainRestartBusy), so of the two the
// check-in gives way.
// starting is the session about to replace id (0 = none yet): it and its claim
// are left out, and id itself must not run. Without it a start that replaces id
// is not told here: the start claim refuses a second one with its own words
// (db.WatchmanRestartAgainAfter). The claims are read before the host, so a
// start that ends in between is seen as a run.
func chainBusy(ctx context.Context, d *db.DB, deps ToolDeps, id, starting int64) (string, error) {
	replaced, pending, err := db.WatchmanChainStartingIn(ctx, d, id, starting, deps.now())
	if err != nil {
		return "", err //nolint:wrapcheck // names the session
	}
	if pending && (replaced != id || starting != 0) {
		return chainStarting, nil
	}
	// After the claims: the stall watch claims under its marker, which goes only
	// once that claim is settled and its session runs.
	owed, err := db.WatchmanChainRestartOwedIn(ctx, d, id)
	if err != nil {
		return "", err //nolint:wrapcheck // names the session
	}
	if owed {
		return chainStarting, nil
	}
	return chainRuns(ctx, d, deps, id, starting, starting != 0)
}

// chainRuns is chainBusy's look at the session host alone: which session of
// id's chain but starting runs, and with self id too.
func chainRuns(ctx context.Context, d *db.DB, deps ToolDeps, id, starting int64, self bool) (string, error) {
	chain, err := db.WatchmanRestartChainIn(ctx, d, id)
	if err != nil {
		return "", err //nolint:wrapcheck // names the session
	}
	if self {
		chain = append([]int64{id}, chain...)
	}
	for _, o := range chain {
		if o == starting {
			continue
		}
		_, live, err := runOf(ctx, deps, o)
		switch {
		case err != nil:
			return "", err
		case live && o == id:
			return fmt.Sprintf("#%d runs again", o), nil
		case live:
			return fmt.Sprintf(runsInWorktree, o), nil
		}
	}
	return "", nil
}

// sessionsAt lists the target's agent sessions in dir but id: finished ones
// too, or with newer only the unfinished ones made after id.
func sessionsAt(ctx context.Context, d *db.DB, wb, target, id int64, dir string, newer bool) ([]int64, error) {
	rows, err := d.QueryContext(ctx, `SELECT id, folder_path FROM terminal_sessions
		WHERE project_id = ?1 AND target_id = ?2 AND id <> ?3 AND (NOT ?4 OR (id > ?3 AND finished_at IS NULL))
			AND kind <> 'shell' AND `+db.NotDeletingSQL+` ORDER BY id`,
		wb, target, id, newer)
	if err != nil {
		return nil, fmt.Errorf("reading target #%d's sessions: %w", target, err)
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var o int64
		var folder string
		if err := rows.Scan(&o, &folder); err != nil {
			return nil, fmt.Errorf("reading target #%d's sessions: %w", target, err)
		}
		if workbenchgit.SamePath(folder, dir) {
			out = append(out, o)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reading target #%d's sessions: %w", target, err)
	}
	return out, nil
}

// stoppedOnly is a check-in's write that stopped session id and went no
// further: err says why, in words (appliedLine). The stop is an effect, so the
// write is applied, not failed: a failed row costs nothing of the turn's budget.
func stoppedOnly(tool string, id int64, err error) sessionResult {
	return sessionResult{Line: appliedLine(tool, id, err), Stopped: id}
}

// chatName is the chat a restart brief names: the goal chat's goal.
func chatName(b tools.Binding) string {
	return fmt.Sprintf("goal #%d's Watchman chat", b.GoalTargetID)
}

type messageArgs struct {
	SessionID int64  `json:"session_id" jsonschema:"the project's running session"`
	Text      string `json:"text" jsonschema:"the line to type into the session"`
	Reason    string `json:"reason"`
}

func messageSessionTool(deps ToolDeps) *tools.Tool {
	return goalWriteTool("message_session",
		"Type a line into a running session of this project. It waits while the owner is typing there and goes in after their line.",
		deps,
		func(a *messageArgs) error {
			if err := needReason(&a.Reason); err != nil {
				return err
			}
			if a.SessionID <= 0 {
				return errors.New("session_id is required")
			}
			a.Text = strings.TrimSpace(a.Text)
			if a.Text == "" {
				return errors.New("text is required")
			}
			return checkHardLimit(a.Text)
		},
		func(ctx context.Context, d *db.DB, a messageArgs, wb int64) error {
			_, err := sessionIn(ctx, d, wb, a.SessionID)
			return err
		},
		func(ctx context.Context, d *db.DB, a messageArgs, b tools.Binding) error {
			return speakSessionIn(ctx, d, b, a.SessionID)
		},
		func(ctx context.Context, d *db.DB, deps ToolDeps, a messageArgs, call tools.Call) (any, error) {
			id, err := queueLine(ctx, d, deps, call.Binding, a.SessionID, a.Text, call.Binding.UnattendedTurnRuns)
			if err != nil {
				return nil, err
			}
			return sessionResult{Line: fmt.Sprintf("Queued for #%d — after your line", a.SessionID), SessionID: a.SessionID, MessageID: id}, nil
		})
}

// queueLine queues text for session to (sessionmsg, from the chat) and
// wakes the deliverer. A refusal reads as its sentence. runs: queueWith's.
func queueLine(ctx context.Context, d *db.DB, deps ToolDeps, b tools.Binding, to int64, text string, runs func() error) (int64, error) {
	// On a goal chat the row names the goal: typed only while the session
	// is still in its tree, and a check-in's while it is handed over too (the
	// scope the tool checked).
	return queueWith(ctx, d, deps, b.WorkbenchID, to, text, sessionmsg.Goal{TargetID: b.GoalTargetID, Armed: b.Unattended}, runs, sessionmsg.SendFromOwnerChat)
}

// queueWith is queueLine through send (SendFromOwnerChat, or SendOwnerLine
// for the goal chat's owner line). runs, when set, is why a check-in's turn no
// longer runs: asked after the host's live read, right before the insert.
func queueWith(ctx context.Context, d *db.DB, deps ToolDeps, wb, to int64, text string, goal sessionmsg.Goal, runs func() error,
	send func(context.Context, *db.DB, sessionmsg.LiveFunc, int64, int64, string, sessionmsg.Goal) (int64, string, error)) (int64, error) {
	live := deps.liveFunc()
	var ended error
	id, _, err := send(ctx, d, func(ctx context.Context, id int64) (bool, error) {
		ok, err := live(ctx, id)
		if err == nil && runs != nil {
			ended = runs()
			err = ended
		}
		return ok, err
	}, wb, to, text, goal)
	if ended != nil {
		return 0, ended // send's error reads as a failed host read
	}
	var refusal *workbenchfolders.Refusal
	if errors.As(err, &refusal) {
		return 0, &tools.ValidationError{Msg: refusal.Detail, Err: refusal}
	}
	if err != nil {
		return 0, err //nolint:wrapcheck // SendFromOwnerChat and SendOwnerLine name the session
	}
	wake(deps.WakeMessages)
	return id, nil
}

type answerArgs struct {
	AskID  int64          `json:"ask_id" jsonschema:"the project's open ask"`
	Answer map[string]any `json:"answer" jsonschema:"the answer object, as the phone sends it: answers [{id, labels, other}], checklist, note"`
	Reason string         `json:"reason"`
}

// openAsk is the project's open ask id, or the refusal: not found, already
// answered, a review, a browser grant (BROWSER-04: the owner's alone; a failed
// check is an error, never "not a grant"). It reads nothing of the payload, so
// it may run before the goal's membership check.
func openAsk(ctx context.Context, d *db.DB, wb int64, a answerArgs) (*db.OwnerAsk, error) {
	ask, err := d.GetOwnerAsk(wb, a.AskID)
	if errors.Is(err, db.ErrAskNotFound) {
		return nil, notFound("ask", a.AskID)
	}
	if err != nil {
		return nil, fmt.Errorf("reading ask #%d: %w", a.AskID, err)
	}
	if ask.Status != "open" {
		return nil, &tools.ValidationError{Msg: fmt.Sprintf("ask #%d is already answered or closed; nothing changed", a.AskID)}
	}
	if ask.Kind == asks.KindReview {
		return nil, &tools.ValidationError{Msg: "Answer this review on the Mac."}
	}
	grant, err := d.IsBrowserGrantAsk(ctx, a.AskID)
	if err != nil {
		return nil, fmt.Errorf("answer refused: %w", err)
	}
	if grant {
		return nil, &tools.ValidationError{Msg: "Answer this browser grant yourself, on the Mac or the phone."}
	}
	return ask, nil
}

// askAnswer is the answer as it would be stored for ask (normalised and
// validated as the phone's). Its refusals name the ask's questions and
// options, so it runs after the membership check. A check-in performs no check,
// so its answer to one is the twin's (watchmanact.TextAnswer): every item
// skipped, whatever state it gave, and its words as the note.
func askAnswer(ask *db.OwnerAsk, a answerArgs, b tools.Binding) (asks.Answer, error) {
	var payload asks.Payload
	if err := json.Unmarshal([]byte(ask.Payload), &payload); err != nil {
		return asks.Answer{}, fmt.Errorf("ask #%d: its payload cannot be read", a.AskID)
	}
	raw, err := json.Marshal(a.Answer)
	if err != nil {
		return asks.Answer{}, &tools.ValidationError{Msg: "the answer could not be read: " + err.Error()}
	}
	given, err := askanswer.DecodeAnswer(raw)
	if err != nil {
		return asks.Answer{}, &tools.ValidationError{Msg: "the answer could not be read: " + err.Error()}
	}
	if b.Unattended && ask.Kind == asks.KindCheck {
		words := strings.TrimSpace(answerText(given))
		if words == "" {
			return asks.Answer{}, &tools.ValidationError{Msg: fmt.Sprintf(
				"ask #%d is a check: a check-in marks no item as checked, so its answer needs a note", a.AskID)}
		}
		given, _ = watchmanact.TextAnswer(ask.Kind, payload, words)
	}
	answer := askanswer.NormalizeAnswer(given, payload)
	if problem := askanswer.AnswerProblem(ask.Kind, ask.DocType, payload, answer); problem != nil {
		return asks.Answer{}, &tools.ValidationError{Msg: problem.Error()}
	}
	return answer, nil
}

// checkAskContent refuses an open ask by what it says: a hard limit named by
// the ask or by the answer, an ask the twin would leave to the owner
// (watchmanact.AskLeftToOwner).
func checkAskContent(ctx context.Context, d *db.DB, ask *db.OwnerAsk, answer asks.Answer) error {
	var payload asks.Payload
	if err := json.Unmarshal([]byte(ask.Payload), &payload); err != nil {
		return fmt.Errorf("ask #%d: its payload cannot be read", ask.ID)
	}
	// The ask's text with the answer, as the twin reads question and choice:
	// a plain "yes" must not allow what the question names.
	text := watchmanact.AskCheckText(ask.Title, ask.Summary, payload) + "\n" + answerText(answer)
	// Each agreed choice alone: some patterns cross newlines, so a joined text
	// would name a limit made of two unrelated ones.
	for _, part := range append([]string{text}, agreedParts(payload, answer)...) {
		if err := checkHardLimit(part); err != nil {
			return err
		}
	}
	_, left, err := watchmanact.AskLeftToOwner(ctx, d, ask.ID)
	if err != nil {
		return fmt.Errorf("answer refused: %w", err)
	}
	if left {
		return &tools.ValidationError{Msg: fmt.Sprintf(
			"ask #%d is left to the owner: it names a behavior contract or a guard test", ask.ID)}
	}
	return nil
}

// agreedParts is what an answer agrees to beyond the words it carries, one
// text per choice: each option it chose as label and description (an option
// not chosen is not agreed to), and each checklist item of a check ask as text
// and hint. The two halves are joined by a space, not a newline: they are read
// as one sentence, and several patterns of watchman.TextLimit stop at a
// newline while none needs one.
func agreedParts(p asks.Payload, a asks.Answer) []string {
	chosen := map[string][]string{}
	for _, q := range a.Answers {
		chosen[q.ID] = q.Labels
	}
	var parts []string
	for _, q := range p.Questions {
		for _, o := range q.Options {
			if slices.Contains(chosen[q.ID], o.Label) {
				parts = append(parts, o.Label+" "+o.Description)
			}
		}
	}
	for _, item := range p.Checklist {
		parts = append(parts, item.Text+" "+item.Hint)
	}
	return parts
}

// answerScope is answer_ask's goal half, run after openAsk: the goal's tree
// first, so an ask outside it is refused for that and not for what it says or
// what its payload would take as an answer.
func answerScope(ctx context.Context, d *db.DB, deps ToolDeps, a answerArgs, b tools.Binding) error {
	if err := goalAsk(ctx, d, a, b); err != nil {
		return err
	}
	ask, err := openAsk(ctx, d, b.WorkbenchID, a)
	if err != nil {
		return err
	}
	answer, err := askAnswer(ask, a, b)
	if err != nil {
		return err
	}
	if err := checkAskContent(ctx, d, ask, answer); err != nil {
		return err
	}
	return checkinAsk(ctx, deps, b, ask.ID, answerText(answer))
}

// goalAsk is answer_ask's membership check: the ask is one of a session in the
// goal's tree; an ask with no session is not the goal's.
func goalAsk(ctx context.Context, d *db.DB, a answerArgs, b tools.Binding) error {
	if _, err := d.GetOwnerAsk(b.WorkbenchID, a.AskID); errors.Is(err, db.ErrAskNotFound) {
		return notFound("ask", a.AskID)
	} else if err != nil {
		return fmt.Errorf("reading ask #%d: %w", a.AskID, err)
	}
	tx, err := d.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return fmt.Errorf("reading the goal's sessions: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	return goalAskTx(tx, b, a.AskID)
}

// goalAskTx is goalAsk's tree check in tx, on the session the ask row names
// now: run at the proposal, and again inside the answer's own transaction
// (runAnswer), so an ask whose session left the tree meanwhile is not
// answered. A binding with no goal is refused (goalWriteTool refuses it
// first; this check never fails open on its own).
func goalAskTx(tx *sql.Tx, b tools.Binding, askID int64) error {
	refusal := &tools.ValidationError{Msg: fmt.Sprintf("ask #%d is not from this goal's sessions", askID)}
	if b.GoalTargetID == 0 {
		return refusal
	}
	var session sql.NullInt64
	if err := tx.QueryRow(`SELECT session_id FROM owner_asks WHERE id = ?`, askID).Scan(&session); err != nil {
		return fmt.Errorf("reading ask #%d: %w", askID, err)
	}
	if !session.Valid {
		return refusal
	}
	err := inGoalTree(tx, b, session.Int64)
	var verr *tools.ValidationError
	if errors.As(err, &verr) {
		return refusal
	}
	if err != nil {
		return err
	}
	return speakScope(tx, b, session.Int64)
}

func answerAskTool(deps ToolDeps) *tools.Tool {
	return goalWriteTool("answer_ask",
		"Answer an open ask of this project, as the owner would on the phone. The first stored answer wins.",
		deps,
		func(a *answerArgs) error {
			if err := needReason(&a.Reason); err != nil {
				return err
			}
			if a.AskID <= 0 {
				return errors.New("ask_id is required")
			}
			if a.Answer == nil {
				return errors.New("answer is required")
			}
			return nil
		},
		func(ctx context.Context, d *db.DB, a answerArgs, wb int64) error {
			_, err := openAsk(ctx, d, wb, a)
			return err
		},
		func(ctx context.Context, d *db.DB, a answerArgs, b tools.Binding) error {
			return answerScope(ctx, d, deps, a, b)
		},
		runAnswer)
}

func runAnswer(ctx context.Context, d *db.DB, deps ToolDeps, a answerArgs, call tools.Call) (any, error) {
	if deps.Answer == nil {
		return nil, errors.New("no answerer in this process")
	}
	wb := call.Binding.WorkbenchID
	ask, err := openAsk(ctx, d, wb, a)
	if err != nil {
		return nil, err
	}
	answer, err := askAnswer(ask, a, call.Binding)
	if err != nil {
		return nil, err
	}
	// What it says, again: the ask may have changed since the lock-time check.
	if err := checkAskContent(ctx, d, ask, answer); err != nil {
		return nil, err
	}
	if err := checkinAsk(ctx, deps, call.Binding, ask.ID, answerText(answer)); err != nil {
		return nil, err
	}
	// The chat's provenance (D7) is written by the compare-and-set that
	// stores the answer, so it exists exactly when the chat's answer won.
	// On a goal chat the ask's session is checked against the tree in the
	// same transaction: one that left it after the lock-time check (a stall
	// restart moved the ask, the owner moved the target) rolls the answer
	// back.
	provenance := func(tx *sql.Tx) error {
		if err := goalAskTx(tx, call.Binding, ask.ID); err != nil {
			return err
		}
		return db.RecordOrchestratorAnswerTx(tx, ask.ID, call.ActionID, deps.now().UTC().Format("2006-01-02T15:04:05Z"))
	}
	// The label model's answer may outlive a check-in's turn. Not in
	// provenance: the check reads the database, whose one connection the
	// write holds.
	if err := call.Binding.UnattendedTurnRuns(); err != nil {
		return nil, err //nolint:wrapcheck // says the check-in has ended
	}
	res, err := deps.Answer(ctx, askanswer.AnswerRequest{Ask: ask, Answer: answer, Also: provenance})
	if verr := (*tools.ValidationError)(nil); errors.As(err, &verr) {
		return nil, err
	}
	if err != nil {
		return nil, fmt.Errorf("saving the answer to ask #%d: %w", a.AskID, err)
	}
	if !res.Stored {
		return nil, refusedf("ask #%d was answered meanwhile; yours was not stored", a.AskID)
	}
	out := sessionResult{Line: fmt.Sprintf("Answered ask #%d", a.AskID), Delivery: res.Delivery}
	if call.Binding.Unattended && ask.Kind == asks.KindCheck {
		out.Line += "; every item is marked skipped"
	}
	if ask.AutomationRunID.Valid {
		wake(deps.WakeAutomations)
	}
	// The session could not take the line now: it goes in after the owner's
	// line, through the session-message queue (the Answerer's own hold dies
	// with this process).
	// To the session the row named at the write, not the one read before:
	// a stall restart may have carried the ask to its replacement.
	if to := res.SessionID; res.Delivery == askanswer.DeliveryHeld && to != 0 {
		// nil: the answer is stored, so its line goes whether the turn runs or not.
		id, err := queueLine(ctx, d, deps, call.Binding, to, asks.DeliveryLine(ask.ID, ask.Kind, answer), nil)
		if err != nil {
			log.Printf("orchestrator: answer_ask: ask #%d's line for #%d was not queued (%T)", a.AskID, to, err)
			out.Line += fmt.Sprintf("; the line for #%d was not queued: the answer could not be queued", to)
			return out, nil
		}
		out.MessageID, out.SessionID = id, to
		out.Line += fmt.Sprintf("; queued for #%d — after your line", to)
	}
	wake(deps.WakeLearner)
	return out, nil
}

// answerText is every free text an answer carries, one per line: what the
// session reads when it opens the answer (the delivery line only points at
// it).
func answerText(a asks.Answer) string {
	parts := []string{a.Note}
	for _, q := range a.Answers {
		parts = append(parts, q.Other)
		parts = append(parts, q.Labels...)
	}
	for _, c := range a.Checklist {
		parts = append(parts, c.Note)
	}
	return strings.Join(parts, "\n")
}
