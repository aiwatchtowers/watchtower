package orchestrator

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"

	"watchtower/internal/agentkind"
	"watchtower/internal/askanswer"
	"watchtower/internal/asks"
	"watchtower/internal/db"
	"watchtower/internal/sessionmsg"
	"watchtower/internal/tools"
	"watchtower/internal/watchmanact"
	"watchtower/internal/watchmangoal"
	"watchtower/internal/workbenchfolders"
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
}

// watchmanArgs is start_project_session's hand-over: empty goal or criteria
// are the target's stored ones.
type watchmanArgs struct {
	Goal     string   `json:"goal"`
	Criteria []string `json:"criteria,omitempty"`
}

type startArgs struct {
	TargetID int64         `json:"target_id,omitempty" jsonschema:"the project's target to work on; give this or prompt"`
	Prompt   string        `json:"prompt,omitempty" jsonschema:"what the session does, when it has no target"`
	Folder   string        `json:"folder,omitempty" jsonschema:"the project folder's name to start in; empty = the home folder"`
	Agent    string        `json:"agent,omitempty" jsonschema:"claude or codex; empty = the default agent"`
	Watchman *watchmanArgs `json:"watchman,omitempty" jsonschema:"hand the new session over to the Watchman with this goal"`
	// ParentSessionID makes the new session that session's sub-session:
	// the goal chat's only. It must be in the goal's tree; 0 is the default
	// parent (goalParent). The console refuses it.
	ParentSessionID int64  `json:"parent_session_id,omitempty" jsonschema:"Goal chat only: the session to start under. Empty = under the goal's oldest live root; with a target and no live root the start takes no parent; with neither, under the oldest live session."`
	Reason          string `json:"reason"`
}

func startProjectSessionTool(deps ToolDeps) *tools.Tool {
	t := goalWriteTool("start_project_session",
		"Start a session in this project: on one of its targets, or with a prompt. It starts at once; the feed links the new session.",
		deps,
		func(a *startArgs) error {
			a.Prompt, a.Folder, a.Agent = strings.TrimSpace(a.Prompt), strings.TrimSpace(a.Folder), strings.TrimSpace(a.Agent)
			if err := needReason(&a.Reason); err != nil {
				return err
			}
			if a.Watchman != nil {
				a.Watchman.Goal, a.Watchman.Criteria = strings.TrimSpace(a.Watchman.Goal), trimCriteria(a.Watchman.Criteria)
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
				if _, err := agentkind.ParseOrRefuse(a.Agent); err != nil {
					return err
				}
			}
			return nil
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
	// The console starts no sub-session (its sessions are the project's,
	// not a tree's): refused at the proposal, so no row is written, and
	// again in the run.
	scope := t.Scope
	t.Scope = func(ctx context.Context, d *db.DB, raw json.RawMessage, b tools.Binding) error {
		var a startArgs
		if b.GoalTargetID == 0 && json.Unmarshal(raw, &a) == nil && a.ParentSessionID != 0 {
			return errConsoleParent
		}
		return scope(ctx, d, raw, b)
	}
	return t
}

// errConsoleParent refuses parent_session_id on the console.
var errConsoleParent = &tools.ValidationError{Msg: "parent_session_id works only from a goal's Watchman chat"}

func runStart(ctx context.Context, d *db.DB, deps ToolDeps, a startArgs, call tools.Call) (any, error) {
	if deps.Start == nil {
		return nil, errors.New("no session starter in this process")
	}
	wb := call.Binding.WorkbenchID
	folder, err := folderID(ctx, d, wb, a.Folder)
	if err != nil {
		return nil, err
	}
	// A hand-over that cannot happen starts nothing: the D22 check and the
	// turn-on's plan (its estimate) run before the start.
	var merge string
	if a.Watchman != nil {
		if merge, err = handOverReady(d, wb); err != nil {
			return nil, err
		}
		first, err := watchmangoal.FirstTime(d, []int64{wb})
		if err != nil {
			return nil, fmt.Errorf("the Watchman could not be turned on; nothing started: %w", err)
		}
		if _, err := watchmangoal.PlanTurnOn(ctx, d, deps.HandOver.Git, first); err != nil {
			return nil, fmt.Errorf("the Watchman could not be turned on; nothing started: %w", err)
		}
	}
	// The goal chat's start joins its tree (spec §3.4), read under the
	// apply lock, just before the start; the console's has no parent.
	var parent int64
	if call.Binding.GoalTargetID != 0 {
		if parent, err = goalParent(ctx, d, deps, a, call.Binding); err != nil {
			return nil, err
		}
	} else if a.ParentSessionID != 0 {
		return nil, errConsoleParent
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
	if a.Watchman == nil {
		return out, nil
	}
	// The session runs whatever the hand-over says: a failure keeps it and
	// says why.
	line, err := handOverSession(ctx, d, deps, call, res.SessionID, a.Watchman.Goal, a.Watchman.Criteria, &merge)
	if err != nil {
		// Only a refusal's own line reaches the phone: fixed text and ids,
		// never an error's (FILES-01 keeps it out of the log too).
		var r *Refusal
		if errors.As(err, &r) {
			log.Printf("orchestrator: start_project_session: #%d not handed over: refused %s", res.SessionID, r.Code)
			out.Line = fmt.Sprintf("#%d started, not handed over: ", res.SessionID) + r.Line
			return out, nil
		}
		log.Printf("orchestrator: start_project_session: #%d not handed over (%T)", res.SessionID, err)
		out.Line = fmt.Sprintf("#%d started, not handed over: the hand-over could not be written", res.SessionID)
		return out, nil
	}
	out.Line = fmt.Sprintf("Started session #%d and handed it over to the Watchman", res.SessionID) + line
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

// sessionInTx is sessionIn read inside the write's transaction.
func sessionInTx(ctx context.Context, q db.Querier, wb, id int64) error {
	var kind string
	var project sql.NullInt64
	err := q.QueryRowContext(ctx, `SELECT kind, project_id FROM terminal_sessions WHERE id = ? AND `+db.NotDeletingSQL, id).Scan(&kind, &project)
	if errors.Is(err, sql.ErrNoRows) {
		return notFound("session", id)
	}
	if err != nil {
		return fmt.Errorf("reading session #%d: %w", id, err)
	}
	if !sessionmsg.IsPeer(&db.TerminalSession{Kind: kind, WorkbenchID: project}, wb) {
		return notFound("session", id)
	}
	return nil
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
		return fmt.Errorf("#%d was restarted meanwhile; not stopped", id)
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

// goalStart is start_project_session's goal scope: a target-bound start is
// on a target under the goal; a hand-over is the project chat's (its
// Watchman settings, TestMCP_NoWatchmanSettingsWrite); the session lands in
// the goal's tree (goalParent).
func goalStart(ctx context.Context, d *db.DB, deps ToolDeps, a startArgs, b tools.Binding) error {
	if a.Watchman != nil {
		return &tools.ValidationError{Msg: "hand a session over from the project chat"}
	}
	if a.TargetID > 0 {
		under, err := d.InTicketSubtree(b.WorkbenchID, b.GoalTargetID, a.TargetID)
		if err != nil {
			return err //nolint:wrapcheck // InTicketSubtree names both targets
		}
		if !under {
			return &tools.ValidationError{Msg: fmt.Sprintf("target #%d is not under this goal", a.TargetID)}
		}
	}
	_, err := goalParent(ctx, d, deps, a, b)
	return err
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
		func(ctx context.Context, _ *db.DB, deps ToolDeps, a sessionArgs, _ tools.Call) (any, error) {
			run, running, err := runOf(ctx, deps, a.SessionID)
			if err != nil {
				return nil, err
			}
			if !running {
				return nil, fmt.Errorf("#%d is not running", a.SessionID)
			}
			if err := stopLaunch(ctx, deps, a.SessionID, run); err != nil {
				return nil, err
			}
			return sessionResult{Line: fmt.Sprintf("Stopped session #%d", a.SessionID), Stopped: a.SessionID}, nil
		})
}

func restartSessionTool(deps ToolDeps) *tools.Tool {
	return goalWriteTool("restart_session",
		"Restart a session of this project: stop it, then start a new one on the same target in the same worktree.",
		deps, checkSessionArgs,
		func(ctx context.Context, d *db.DB, a sessionArgs, wb int64) error {
			if _, err := sessionIn(ctx, d, wb, a.SessionID); err != nil {
				return err
			}
			target, err := d.SessionTicket(a.SessionID)
			if err != nil {
				return err //nolint:wrapcheck // SessionTicket names the session
			}
			if target == 0 {
				return &tools.ValidationError{Msg: fmt.Sprintf("#%d has no target to restart on; start a new session instead", a.SessionID)}
			}
			return nil
		},
		goalSession,
		runRestart)
}

func runRestart(ctx context.Context, d *db.DB, deps ToolDeps, a sessionArgs, call tools.Call) (any, error) {
	if deps.StartIn == nil {
		return nil, errors.New("no session starter in this process")
	}
	old, err := sessionIn(ctx, d, call.Binding.WorkbenchID, a.SessionID)
	if err != nil {
		return nil, err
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
	// The new session keeps the old one's parent (spec §3.5), so a
	// sub-session stays one and stays in its goal's tree. A parent being
	// removed would refuse the start after the stop: it stops nothing.
	var parent int64
	if old.ParentSessionID.Valid {
		parent = old.ParentSessionID.Int64
		if _, ok, err := sessionmsg.LoadSession(ctx, d, parent); err != nil {
			return nil, err //nolint:wrapcheck // LoadSession names the session
		} else if !ok {
			return nil, fmt.Errorf("#%d's parent session #%d is being removed; nothing was stopped", a.SessionID, parent)
		}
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
	run, running, err := runOf(ctx, deps, a.SessionID)
	if err != nil {
		return nil, err
	}
	if running {
		// A failed stop starts nothing: two sessions would work one worktree.
		if err := stopLaunch(ctx, deps, a.SessionID, run); err != nil {
			return nil, err
		}
	}
	brief := fmt.Sprintf("Target #%d.\nWorktree: %s\nThe owner restarted session #%d from %s; pick up from the branch's state.",
		target, dir, a.SessionID, chatName(call.Binding))
	id, err := deps.StartIn(ctx, watchmanact.StartPlace{WorkbenchID: wb, TargetID: target, Brief: brief,
		Dir: dir, Agent: old.Kind, FolderID: folder, ParentSessionID: parent})
	if err != nil {
		if running {
			return nil, fmt.Errorf("#%d stopped, not started again: %w", a.SessionID, err)
		}
		return nil, fmt.Errorf("#%d was not running and did not start again: %w", a.SessionID, err)
	}
	out := sessionResult{Line: fmt.Sprintf("#%d was not running; started #%d", a.SessionID, id), SessionID: id}
	if running {
		out.Line, out.Stopped = fmt.Sprintf("Restarted session #%d as #%d", a.SessionID, id), a.SessionID
	}
	// The new session runs; a hand-over that fails leaves the worktree with
	// the stopped one (as before the restart) and says so.
	if err := d.HandOverSessionWorktree(a.SessionID, id); err != nil {
		log.Printf("orchestrator: restart_session: #%d's worktree not handed over to #%d (%T)", a.SessionID, id, err)
		out.Line += fmt.Sprintf("; its worktree stays with #%d: the worktree could not be handed over", a.SessionID)
	}
	return out, nil
}

// chatName is the chat a restart brief names: the goal chat's goal, else
// the console.
func chatName(b tools.Binding) string {
	if b.GoalTargetID != 0 {
		return fmt.Sprintf("goal #%d's Watchman chat", b.GoalTargetID)
	}
	return "the project's Watchman chat"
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
			return goalSessionIn(ctx, d, b, a.SessionID)
		},
		func(ctx context.Context, d *db.DB, deps ToolDeps, a messageArgs, call tools.Call) (any, error) {
			id, err := queueLine(ctx, d, deps, call.Binding, a.SessionID, a.Text)
			if err != nil {
				return nil, err
			}
			return sessionResult{Line: fmt.Sprintf("Queued for #%d — after your line", a.SessionID), SessionID: a.SessionID, MessageID: id}, nil
		})
}

// queueLine queues text for session to (sessionmsg, from the chat) and
// wakes the deliverer. A refusal reads as its sentence.
func queueLine(ctx context.Context, d *db.DB, deps ToolDeps, b tools.Binding, to int64, text string) (int64, error) {
	// On a goal chat the row names the goal: typed only while the session
	// is still in its tree (the scope the tool checked).
	return queueWith(ctx, d, deps, b.WorkbenchID, to, text, sessionmsg.Goal{TargetID: b.GoalTargetID}, sessionmsg.SendFromOwnerChat)
}

// queueWith is queueLine through send (SendFromOwnerChat, or SendOwnerLine
// for the goal chat's owner line).
func queueWith(ctx context.Context, d *db.DB, deps ToolDeps, wb, to int64, text string, goal sessionmsg.Goal,
	send func(context.Context, *db.DB, sessionmsg.LiveFunc, int64, int64, string, sessionmsg.Goal) (int64, string, error)) (int64, error) {
	id, _, err := send(ctx, d, deps.liveFunc(), wb, to, text, goal)
	var refusal *workbenchfolders.Refusal
	if errors.As(err, &refusal) {
		return 0, errors.New(refusal.Detail)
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

// openAsk is the project's open ask id, its payload and the answer as it
// would be stored (normalised and validated as the phone's), or the
// refusal: not found, already answered, a review, a browser grant (BROWSER-04:
// the owner's alone; a failed check is an error, never "not a grant"), a hard
// limit.
func openAsk(ctx context.Context, d *db.DB, wb int64, a answerArgs) (*db.OwnerAsk, asks.Answer, error) {
	ask, err := d.GetOwnerAsk(wb, a.AskID)
	if errors.Is(err, db.ErrAskNotFound) {
		return nil, asks.Answer{}, notFound("ask", a.AskID)
	}
	if err != nil {
		return nil, asks.Answer{}, fmt.Errorf("reading ask #%d: %w", a.AskID, err)
	}
	if ask.Status != "open" {
		return nil, asks.Answer{}, &tools.ValidationError{Msg: fmt.Sprintf("ask #%d is already answered or closed; nothing changed", a.AskID)}
	}
	if ask.Kind == asks.KindReview {
		return nil, asks.Answer{}, &tools.ValidationError{Msg: "Answer this review on the Mac."}
	}
	grant, err := d.IsBrowserGrantAsk(ctx, a.AskID)
	if err != nil {
		return nil, asks.Answer{}, fmt.Errorf("answer refused: %w", err)
	}
	if grant {
		return nil, asks.Answer{}, &tools.ValidationError{Msg: "Answer this browser grant yourself, on the Mac or the phone."}
	}
	var payload asks.Payload
	if err := json.Unmarshal([]byte(ask.Payload), &payload); err != nil {
		return nil, asks.Answer{}, fmt.Errorf("ask #%d: its payload cannot be read", a.AskID)
	}
	raw, err := json.Marshal(a.Answer)
	if err != nil {
		return nil, asks.Answer{}, &tools.ValidationError{Msg: "the answer could not be read: " + err.Error()}
	}
	given, err := askanswer.DecodeAnswer(raw)
	if err != nil {
		return nil, asks.Answer{}, &tools.ValidationError{Msg: "the answer could not be read: " + err.Error()}
	}
	answer := askanswer.NormalizeAnswer(given, payload)
	if problem := askanswer.AnswerProblem(ask.Kind, ask.DocType, payload, answer); problem != nil {
		return nil, asks.Answer{}, &tools.ValidationError{Msg: problem.Error()}
	}
	if err := checkHardLimit(answerText(answer)); err != nil {
		return nil, asks.Answer{}, err
	}
	return ask, answer, nil
}

// goalAsk is answer_ask's goal scope: the ask is one of a session in the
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
// answered. A binding with no goal passes.
func goalAskTx(tx *sql.Tx, b tools.Binding, askID int64) error {
	if b.GoalTargetID == 0 {
		return nil
	}
	refusal := &tools.ValidationError{Msg: fmt.Sprintf("ask #%d is not from this goal's sessions", askID)}
	var session sql.NullInt64
	if err := tx.QueryRow(`SELECT session_id FROM owner_asks WHERE id = ?`, askID).Scan(&session); err != nil {
		return fmt.Errorf("reading ask #%d: %w", askID, err)
	}
	if !session.Valid {
		return refusal
	}
	err := goalScope(tx, b, session.Int64)
	var verr *tools.ValidationError
	if errors.As(err, &verr) {
		return refusal
	}
	return err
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
			_, _, err := openAsk(ctx, d, wb, a)
			return err
		},
		goalAsk,
		runAnswer)
}

func runAnswer(ctx context.Context, d *db.DB, deps ToolDeps, a answerArgs, call tools.Call) (any, error) {
	if deps.Answer == nil {
		return nil, errors.New("no answerer in this process")
	}
	wb := call.Binding.WorkbenchID
	ask, answer, err := openAsk(ctx, d, wb, a)
	if err != nil {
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
	res, err := deps.Answer(ctx, askanswer.AnswerRequest{Ask: ask, Answer: answer, Also: provenance})
	if verr := (*tools.ValidationError)(nil); errors.As(err, &verr) {
		return nil, err
	}
	if err != nil {
		return nil, fmt.Errorf("saving the answer to ask #%d: %w", a.AskID, err)
	}
	if !res.Stored {
		return nil, fmt.Errorf("ask #%d was answered meanwhile; yours was not stored", a.AskID)
	}
	out := sessionResult{Line: fmt.Sprintf("Answered ask #%d", a.AskID), Delivery: res.Delivery}
	if ask.AutomationRunID.Valid {
		wake(deps.WakeAutomations)
	}
	// The session could not take the line now: it goes in after the owner's
	// line, through the session-message queue (the Answerer's own hold dies
	// with this process).
	// To the session the row named at the write, not the one read before:
	// a stall restart may have carried the ask to its replacement.
	if to := res.SessionID; res.Delivery == askanswer.DeliveryHeld && to != 0 {
		id, err := queueLine(ctx, d, deps, call.Binding, to, asks.DeliveryLine(ask.ID, ask.Kind, answer))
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
