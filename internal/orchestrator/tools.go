package orchestrator

import (
	"bytes"
	"context"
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
	"watchtower/internal/watchman"
	"watchtower/internal/watchmanact"
	"watchtower/internal/watchmangoal"
)

// StartRequest is a session start the chat asks for: a target of the
// workbench, or none with Brief as the session's prompt; Agent "" is the
// default agent, FolderID 0 the home folder. (cmd maps it onto the session
// port's own request: this package cannot import the hub's handlers.)
type StartRequest struct {
	WorkbenchID, TargetID int64
	Brief, Agent          string
	FolderID              int64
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
	Run     func(ctx context.Context, sessionID int64) (askanswer.LiveRun, bool, error)
	Start   func(ctx context.Context, r StartRequest) (StartResult, error)
	StartIn func(ctx context.Context, p watchmanact.StartPlace) (int64, error)
	// Stop stops launch of the session; a run that changed since is
	// watchmanact.ErrRunChanged, nothing stopped.
	Stop   func(ctx context.Context, sessionID int64, launch uint64) error
	Answer func(ctx context.Context, r askanswer.AnswerRequest) (askanswer.Result, error)
	// HandOver arms a started session (Task 6).
	HandOver watchmangoal.Deps
	// WakeLearner, WakeMessages and WakeAutomations nudge the daemon's
	// learner, its session-message deliverer and its automation runner; nil
	// = the next tick.
	WakeLearner, WakeMessages, WakeAutomations func()
	Now                                        func() time.Time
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

func wake(f func()) {
	if f != nil {
		f()
	}
}

// WriteTools are the orchestrator chat's write tools. Each runs without a
// card (execute trust, migration 00225), only on the orchestrator surface,
// never twice (NoRetry), and under the conversation's apply lock.
func WriteTools(deps ToolDeps) []*tools.Tool {
	return []*tools.Tool{
		startProjectSessionTool(deps),
		stopSessionTool(deps),
		restartSessionTool(deps),
		messageSessionTool(deps),
		answerAskTool(deps),
		handOverTool(deps),
		takeBackTool(deps),
		setGoalTool(deps),
		moveTargetTool(deps),
		setInstructionsTool(deps),
		setBoardColumnsTool(deps),
		setWatchmanSettingTool(deps),
		addHardLimitTool(deps),
		setProjectGoalTool(deps),
		undoTool(deps),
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

// errSettled is an action that left executing before its lock was taken.
func errSettled(id int64) error {
	return fmt.Errorf("action #%d was settled meanwhile; nothing ran", id)
}

// withApplyLock runs run under conversation conv's apply lock: whoever
// applies a write of this chat (the chat child inline, the Desktop's CLI,
// the daemon), the writes of one conversation run one after another. Under
// the lock the action row is read again: one no longer executing (a sweep
// settled it meanwhile) runs nothing. A wait cut by ctx runs nothing.
func withApplyLock(ctx context.Context, d *db.DB, conv, actionID int64, run func() error) error {
	if conv == 0 || actionID == 0 {
		return errors.New("an orchestrator write needs its conversation and its action row")
	}
	var file string
	if err := d.QueryRowContext(ctx, `SELECT file FROM pragma_database_list WHERE name = 'main'`).Scan(&file); err != nil {
		return fmt.Errorf("reading the database file: %w", err)
	}
	path, err := ApplyLockPath(file, conv)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("creating the apply lock directory: %w", err)
	}
	unlock, err := fsutil.LockFile(ctx, path)
	if err != nil {
		return fmt.Errorf("waiting for this chat's previous action: %w", err)
	}
	defer unlock()
	var status string
	if err := d.QueryRowContext(ctx, `SELECT status FROM agent_actions WHERE id = ?`, actionID).Scan(&status); err != nil {
		return fmt.Errorf("re-reading action #%d: %w", actionID, err)
	}
	if status != "executing" {
		return errSettled(actionID)
	}
	return run()
}

// writeTool builds one orchestrator write: decode reads the args strictly
// (unknown fields refused) and checks them alone; scope checks them against
// the chat's workbench, when proposed and again before the run (a refusal
// there writes no row); run is the effect, under the apply lock.
func writeTool[T any](name, description string, deps ToolDeps, check func(*T) error,
	scope func(context.Context, *db.DB, T, int64) error,
	run func(context.Context, *db.DB, ToolDeps, T, tools.Call) (any, error)) *tools.Tool {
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
		Access: tools.AccessWrite, NoRetry: true, Surfaces: []string{tools.SurfaceOrchestrator},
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
			if err := scope(ctx, d, in, b.WorkbenchID); err != nil {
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
			var out any
			err = withApplyLock(ctx, d, call.Binding.ConversationID, call.ActionID, func() error {
				// The scope again under the lock: what was true at the
				// proposal may have moved while it waited.
				if err := scope(ctx, d, in, call.Binding.WorkbenchID); err != nil {
					return err
				}
				var err error
				out, err = run(ctx, d, deps, in, call)
				return err
			})
			return out, err
		},
	}
}

// notFound is a session, target or ask the chat's project does not have;
// another project's is not found either.
func notFound(what string, id int64) error {
	return &tools.ValidationError{Msg: fmt.Sprintf("there is no %s #%d in this project", what, id)}
}

// limitReasons are the hard limits a text the chat sends into a session is
// checked against (spec §6.2 Hard limits), with the reason the owner reads.
var limitReasons = map[watchman.HardLimit]string{
	watchman.LimitMainRef: "a push or rebase onto main",
	watchman.LimitOutward: "a message outside the workbench",
}

// checkHardLimit refuses text that asks a session for a hard limit's act.
func checkHardLimit(text string) error {
	// Every row the text hits, not the first: "cut a release and post in
	// the channel" hits the release row before the outward one.
	for _, l := range watchman.AskLimitsHit(text) {
		if reason, ours := limitReasons[l]; ours {
			return &tools.ValidationError{Msg: "refused, a hard limit: " + reason + " is the owner's own step"}
		}
	}
	return nil
}

// needReason trims the reason and refuses an empty one.
func needReason(r *string) error {
	*r = strings.TrimSpace(*r)
	if *r == "" {
		return errors.New("reason is required")
	}
	return nil
}
