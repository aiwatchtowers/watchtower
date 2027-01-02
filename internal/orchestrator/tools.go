package orchestrator

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/google/jsonschema-go/jsonschema"

	"watchtower/internal/askanswer"
	"watchtower/internal/db"
	"watchtower/internal/fsutil"
	"watchtower/internal/sessionmsg"
	"watchtower/internal/tools"
	"watchtower/internal/watchmanact"
	"watchtower/internal/watchmangoal"
)

// StartRequest is a session start the chat asks for: a target of the
// workbench, or none with Brief as the session's prompt; Agent "" is the
// default agent, FolderID 0 the home folder, ParentSessionID 0 no parent
// (else the new session is that session's sub-session). (cmd maps it onto
// the session port's own request: this package cannot import the hub's
// handlers.)
type StartRequest struct {
	WorkbenchID, TargetID int64
	Brief, Agent          string
	FolderID              int64
	ParentSessionID       int64
}

// StartResult is the started row and its state; a failed start may still
// name the row it settled failed.
type StartResult struct {
	SessionID int64
	State     string
}

// ToolDeps are the write tools' effects. cmd builds the closures lazily, so
// a registry built for a listing opens no session port.
type ToolDeps struct {
	Workspace string
	// Run reads a session's run off the session host: ok false when the host
	// lists none. Stop and restart stop the launch it read (F2).
	Run func(ctx context.Context, sessionID int64) (askanswer.LiveRun, bool, error)
	// Activity reads the tool call a session has open and its start: a
	// check-in restarts no session that works, and a long call's card only its
	// own call. nil = not known.
	Activity watchmangoal.ActivityFunc
	// Replies is what session_replies reads. nil: nothing can be read.
	Replies watchmangoal.RepliesFunc
	Start   func(ctx context.Context, r StartRequest) (StartResult, error)
	StartIn func(ctx context.Context, p watchmanact.StartPlace) (int64, error)
	// Stop stops launch of the session; a run that changed since is
	// watchmanact.ErrRunChanged, nothing stopped.
	Stop   func(ctx context.Context, sessionID int64, launch uint64) error
	Answer func(ctx context.Context, r askanswer.AnswerRequest) (askanswer.Result, error)
	// CheckFolder is the start's own folder check (sessionstart.CheckFolder:
	// on disk, Watchtower installed; sub = with a parent session).
	// restart_session runs it before its stop, so a start that would be
	// refused stops nothing. nil = no pre-check; the start still checks.
	CheckFolder func(ctx context.Context, wb, folderID int64, sub bool) error
	// CheckAgent is the refusal a Watchman start of agent would get for its
	// having no guard (sessionstart.Port.CheckWatchmanStart), nothing
	// started. restart_session asks it before its stop, as CheckFolder. nil
	// = no pre-check; the start still checks.
	CheckAgent func(ctx context.Context, agent string) error
	// StartTarget starts the next session on a target for a check-in, by the
	// drive's own path (watchmanact.StartForCheckin): parallel_sessions, the
	// day's cap and the retry rule hold. The session's id, or why nothing
	// started. runs is why the check-in may start nothing any more (its turn
	// ended, the target left its goal), asked again after the start's host
	// reads, right before its claim. nil = a check-in starts nothing.
	StartTarget func(ctx context.Context, wb, target int64, runs func() error) (sessionID int64, err error)
	// AskParked is whether the twin would leave the ask, or this answer to
	// it, to the owner (watchmanact.AskParkedForCheckin). Asked in a check-in
	// only; nil = a check-in answers nothing.
	AskParked func(ctx context.Context, askID int64, answer string) (reason string, parked bool, err error)
	// CloseReady is why a check-in may not close the session yet, nil when it
	// may: its work is merged and its cleanup would keep nothing (cmd:
	// orchestratorCloseReady). Asked before the stop, since an unattended
	// close stops nothing it could not finish, and again before the cleanup;
	// nil = a check-in closes nothing. The owner's close never asks it.
	CloseReady func(ctx context.Context, workbenchID, sessionID int64) error
	// SaveLines keeps what the owner wrote in the session before a close takes
	// its transcript and its row (ownerlines.Reader.SaveForClose); stopped =
	// its agent is not running, so no turn is. An error keeps the session. A
	// transcript that is gone already is none. nil = nothing is closed.
	SaveLines func(ctx context.Context, sessionID int64, stopped bool) error
	// Close is close_session's cleanup (spec 2026-12-13 §3.6 step 3): the
	// phone close's own (cmd: daemonSessionClose under closeCleanupLock) on
	// a stopped session this close has marked. The tool takes the mark and
	// decides (steps 2 and 4), so they run the same over any cleanup.
	Close func(ctx context.Context, workbenchID, sessionID int64) (CloseOutcome, error)
	// NotifyClosed tells the Desktop a closed row is gone (hub.sock's
	// session_closed, step 5): best effort, bounded at 1 s; its error is
	// logged, never the action's.
	NotifyClosed func(ctx context.Context, workbenchID, sessionID int64) error
	// RemoveFolder removes a closed session's own folder once its row is
	// gone (sessionstart.RemoveSessionDirs), nil when this process has no
	// session host: best effort, its error is logged. The daemon's sweep
	// takes a folder this left.
	RemoveFolder func(ctx context.Context, sessionID int64) error
	// WakeLearner, WakeMessages and WakeAutomations nudge the daemon's
	// learner, its session-message deliverer and its automation runner; nil
	// = the next tick.
	WakeLearner, WakeMessages, WakeAutomations func()
	Now                                        func() time.Time
	// ChatsGone removes the file folders of chats a write deleted (the undo
	// of a first goal takes the goal's chat), after its commit; nil = left
	// to the next Watchman turn's orphan sweep. Filled in cmd, since this
	// package cannot import chatstore (#3014 F1).
	ChatsGone func(ids []int64)
	// RunGh runs gh for session_work's pull request (cmd:
	// watchmanact.GroupRun, killed with its children); nil = only the PR
	// stored on the session's target.
	RunGh watchmanact.RunFunc
	// GitLimit is how long one git command of session_work or session_file
	// may run; 0 = 10 s.
	GitLimit time.Duration
	// limit and git are, in tests, in place of context.WithTimeout and of
	// gitbin.Locate.
	limit func(context.Context, time.Duration) (context.Context, context.CancelFunc)
	git   func() (string, bool)
}

// liveFunc is Run as sessionmsg reads it: running = listed and not exited.
// now is Now, or the wall clock when unset.
func (d ToolDeps) now() time.Time {
	if d.Now == nil {
		return time.Now()
	}
	return d.Now()
}

func (d ToolDeps) liveFunc() sessionmsg.LiveFunc {
	return func(ctx context.Context, id int64) (bool, error) {
		if d.Run == nil {
			return false, errors.New("no session host reader")
		}
		run, ok, err := d.Run(ctx, id)
		return ok && !run.Exited, err
	}
}

// GoalChatDeps are the goal chat's own tools' deps (watchmangoal.ChatTools):
// a line queued as message_session queues one, but as the owner's own words
// (sessionmsg.SendOwnerLine, no header), and the conversation's apply lock.
func (d ToolDeps) GoalChatDeps() watchmangoal.ChatDeps {
	return watchmangoal.ChatDeps{
		SendLine: func(ctx context.Context, database *db.DB, wb, session, goal int64, text string) (int64, error) {
			return queueWith(ctx, database, d, wb, session, text, sessionmsg.Goal{TargetID: goal, Armed: true}, nil, sessionmsg.SendOwnerLine)
		},
		SendCheckinLine: func(ctx context.Context, database *db.DB, wb, session, goal int64, text string, runs func() error) (int64, error) {
			return queueWith(ctx, database, d, wb, session, text, sessionmsg.Goal{TargetID: goal, Armed: true}, runs, sessionmsg.SendFromOwnerChat)
		},
		CheckText: checkHardLimit,
		ApplyLock: func(ctx context.Context, database *db.DB, row *db.AgentAction) (func(), error) {
			return lockApply(ctx, database, row.ConversationID)
		},
		Replies: d.Replies,
	}
}

func wake(f func()) {
	if f != nil {
		f()
	}
}

// WriteTools are the session write tools the Watchman goal chat mounts
// (spec 2026-12-13-watchman-chat-session-control §3.1). Each runs without a
// card (execute trust, migration 00225), only on the watchman surface,
// never twice (NoRetry), and under the conversation's apply lock.
func WriteTools(deps ToolDeps) []*tools.Tool {
	return []*tools.Tool{
		startProjectSessionTool(deps),
		stopSessionTool(deps),
		restartSessionTool(deps),
		messageSessionTool(deps),
		answerAskTool(deps),
	}
}

// ApplyLocksDirName is the directory, beside the database file, of the
// conversations' apply locks.
const ApplyLocksDirName = "orchestrator-apply"

// ApplyLockPath is conversation conv's apply lock file for the database file
// dbFile (symlinks resolved, so every process names the same file).
func ApplyLockPath(dbFile string, conv int64) (string, error) {
	if dbFile == "" {
		return "", errors.New("the database has no file to lock beside")
	}
	resolved, err := filepath.EvalSymlinks(dbFile)
	if err != nil {
		return "", fmt.Errorf("resolving the database file: %w", err)
	}
	if resolved, err = filepath.Abs(resolved); err != nil {
		return "", fmt.Errorf("resolving the database file: %w", err)
	}
	return filepath.Join(filepath.Dir(resolved), ApplyLocksDirName, strconv.FormatInt(conv, 10)+".lock"), nil
}

// lockApply takes conversation conv's apply lock (Tool.ApplyLock): whoever
// applies a write of this chat (the chat child inline, the Desktop's CLI,
// the daemon), the writes of one conversation run one after another, and
// the lock is held from the row's claim to its recorded outcome, so the
// sweep (settle) never settles a write that is still running. A wait cut
// by ctx takes nothing.
func lockApply(ctx context.Context, d *db.DB, conv int64) (func(), error) {
	if conv == 0 {
		return nil, errors.New("an orchestrator write needs its conversation")
	}
	var file string
	if err := d.QueryRowContext(ctx, `SELECT file FROM pragma_database_list WHERE name = 'main'`).Scan(&file); err != nil {
		return nil, fmt.Errorf("reading the database file: %w", err)
	}
	path, err := ApplyLockPath(file, conv)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("creating the apply lock directory: %w", err)
	}
	unlock, err := fsutil.LockFile(ctx, path)
	if err != nil {
		return nil, fmt.Errorf("waiting for this chat's previous action: %w", err)
	}
	return unlock, nil
}

// BoardTools is list with the two board writes (create_targets,
// update_target) under the apply lock of the goal chat that calls them, as its
// other writes: a settle then never closes one that is still running. A call
// from another surface takes no lock.
func BoardTools(list []*tools.Tool) []*tools.Tool {
	for _, t := range list {
		if t.Name != createTargetsTool && t.Name != updateTargetTool {
			continue
		}
		t.ApplyLock = func(ctx context.Context, d *db.DB, row *db.AgentAction) (func(), error) {
			if row.Surface != tools.SurfaceWatchman {
				return func() {}, nil
			}
			return lockApply(ctx, d, row.ConversationID)
		}
	}
	return list
}

// GoalTools are the Watchman goal chat's own tools, on the watchman surface
// only: close_session (spec 2026-12-13-watchman-chat-session-control §3.1;
// the writes' phone grants in GoalToolGrants), the two reads of a session's
// work (spec 2026-12-29-watchman-manager §1.3), the two channel tools (§1.4)
// and the read of a session's replies (§5.3, watchmangoal.ReadTools). Its other
// session tools are WriteTools. A goal in no workbench is not offered the
// channel tools: bench is a workbench's.
func GoalTools(deps ToolDeps) []*tools.Tool {
	return append([]*tools.Tool{closeSessionTool(deps), sessionWorkTool(deps), sessionFileTool(deps),
		tools.NeedsWorkbench(readGoalChannelTool()), tools.NeedsWorkbench(channelPostTool(deps))},
		watchmangoal.ReadTools(deps.GoalChatDeps())...)
}

// goalScope is the scope of a tool that acts on a session's life (stop,
// close, restart) on a Watchman goal chat (spec
// 2026-12-13-watchman-chat-session-control §3.3): the session must be in the
// goal's session tree, and on a check-in's turn handed to Watchman in its own
// right too (spec 2026-12-29-watchman-manager §4.3a).
func goalScope(tx *sql.Tx, b tools.Binding, sessionID int64) error {
	if err := inGoalTree(tx, b, sessionID); err != nil {
		return err
	}
	return armedScope(tx, b, sessionID)
}

// goalSpeakScope is goalScope for a tool that reads the session or speaks to
// it: on a check-in's turn the hand-over of its parent is enough.
func goalSpeakScope(tx *sql.Tx, b tools.Binding, sessionID int64) error {
	if err := inGoalTree(tx, b, sessionID); err != nil {
		return err
	}
	return speakScope(tx, b, sessionID)
}

func inGoalTree(tx *sql.Tx, b tools.Binding, sessionID int64) error {
	in, err := db.InGoalSessionTreeTx(tx, b.GoalTargetID, sessionID)
	if err != nil {
		return err //nolint:wrapcheck // InGoalSessionTreeTx names the session and the goal
	}
	if !in {
		return &tools.ValidationError{Msg: fmt.Sprintf("session #%d is not in this goal's sessions", sessionID)}
	}
	return nil
}

// goalSessionIn is goalScope in its own read-only transaction.
func goalSessionIn(ctx context.Context, d *db.DB, b tools.Binding, sessionID int64) error {
	return readGoalScope(ctx, d, b, sessionID, goalScope)
}

// speakSessionIn is goalSpeakScope in its own read-only transaction.
func speakSessionIn(ctx context.Context, d *db.DB, b tools.Binding, sessionID int64) error {
	return readGoalScope(ctx, d, b, sessionID, goalSpeakScope)
}

// goalScopeFunc is a session tool's scope on a goal chat, read in tx: goalScope,
// goalSpeakScope or closeScope.
type goalScopeFunc func(tx *sql.Tx, b tools.Binding, sessionID int64) error

// readGoalScope is scope in its own read-only transaction.
func readGoalScope(ctx context.Context, d *db.DB, b tools.Binding, sessionID int64, scope goalScopeFunc) error {
	tx, err := d.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return fmt.Errorf("reading the goal's sessions: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	return scope(tx, b, sessionID)
}

// goalWriteTool builds one write of the Watchman goal chat (spec
// 2026-12-13-watchman-chat-session-control §3.1): decode reads the args
// strictly (unknown fields refused) and checks them alone; scope checks them
// against the chat's workbench, then goal against the goal's tree, when
// proposed and again under the apply lock (a refusal there writes no row);
// run is the effect, under the apply lock. A binding with no goal is
// refused: the project console that had one was removed (#3058).
func goalWriteTool[T any](name, description string, deps ToolDeps, check func(*T) error,
	scope func(context.Context, *db.DB, T, int64) error,
	goal func(context.Context, *db.DB, T, tools.Binding) error,
	run func(context.Context, *db.DB, ToolDeps, T, tools.Call) (any, error)) *tools.Tool {
	// bound is the whole scope: the workbench, then the goal chat's tree.
	bound := func(ctx context.Context, d *db.DB, in T, b tools.Binding) error {
		if err := scope(ctx, d, in, b.WorkbenchID); err != nil {
			return err
		}
		if b.GoalTargetID == 0 {
			return &tools.ValidationError{Msg: fmt.Sprintf("%s works only from a goal's Watchman chat", name)}
		}
		return goal(ctx, d, in, b)
	}
	schema, err := jsonschema.For[T](nil)
	if err != nil {
		panic(name + " schema: " + err.Error())
	}
	decode := func(raw json.RawMessage) (in T, err error) {
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.DisallowUnknownFields()
		if err = dec.Decode(&in); err == nil {
			err = check(&in)
		}
		if err != nil {
			return in, &tools.ValidationError{Msg: err.Error()}
		}
		return in, nil
	}
	return &tools.Tool{
		Name: name, Description: description, InputSchema: schema,
		Access: tools.AccessWrite, NoRetry: true, Surfaces: []string{tools.SurfaceWatchman},
		ApplyLock: func(ctx context.Context, d *db.DB, row *db.AgentAction) (func(), error) {
			return lockApply(ctx, d, row.ConversationID)
		},
		Validate: func(_ context.Context, _ *db.DB, raw json.RawMessage) error {
			_, err := decode(raw)
			return err
		},
		Normalize: func(_ context.Context, _ *db.DB, raw json.RawMessage) (json.RawMessage, error) {
			in, err := decode(raw)
			if err != nil {
				return nil, err
			}
			return json.Marshal(in)
		},
		Scope: func(ctx context.Context, d *db.DB, raw json.RawMessage, b tools.Binding) error {
			in, err := decode(raw)
			if err != nil {
				return err
			}
			if b.WorkbenchID == 0 {
				return &tools.ValidationError{Msg: "this chat has no project"}
			}
			if err := bound(ctx, d, in, b); err != nil {
				var verr *tools.ValidationError
				if errors.As(err, &verr) {
					return err
				}
				return fmt.Errorf("%s: %w", name, err)
			}
			return nil
		},
		Execute: func(ctx context.Context, d *db.DB, call tools.Call) (any, error) {
			if call.Retry {
				return nil, errors.New("this action never runs twice; ask again")
			}
			in, err := decode(call.Args)
			if err != nil {
				return nil, err
			}
			if call.Binding.WorkbenchID == 0 {
				return nil, errors.New("this chat has no project")
			}
			// Apply holds the apply lock (ApplyLock) around this run. The
			// scope again under it: what was true at the proposal may have
			// moved while it waited (a session left the goal's tree).
			//
			// The window left: the lock is this conversation's alone, so
			// between this check and the run's own write the owner can still
			// move the session's target (the Desktop's board) or delete the session. Nothing orders those
			// writers against this one: the last write wins, and the run acts
			// on the session it was checked for. A deleted session then
			// fails the run's own reads (its row is gone); stop_session
			// refuses one that is no longer running ("is not running") and
			// leaves a launch that changed meanwhile running
			// (watchmanact.ErrRunChanged). answer_ask closes the window: it
			// checks the tree again inside the answer's transaction
			// (runAnswer).
			if err := bound(ctx, d, in, call.Binding); err != nil {
				return nil, err
			}
			return run(ctx, d, deps, in, call)
		},
	}
}

// notFound is a session, target or ask the chat's project does not have;
// another project's is not found either.
func notFound(what string, id int64) error {
	return refusedf("there is no %s #%d in this project", what, id)
}

// refusedf is a refusal in the tool's own words, never a failed read or act: a
// check-in's row ends dismissed for it (tools.refusalOf), the owner's own call
// reads the same words as before.
func refusedf(format string, args ...any) error {
	return &tools.ValidationError{Msg: fmt.Sprintf(format, args...)}
}

// checkHardLimit is the hard-limit check every Watchman chat tool shares.
func checkHardLimit(text string) error {
	return tools.CheckHardLimit(text) //nolint:wrapcheck // the refusal as the model reads it
}

// needReason trims the reason and refuses an empty one.
func needReason(r *string) error {
	*r = strings.TrimSpace(*r)
	if *r == "" {
		return errors.New("reason is required")
	}
	return nil
}
