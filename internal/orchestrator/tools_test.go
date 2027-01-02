package orchestrator

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	osexec "os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/askanswer"
	"watchtower/internal/db"
	"watchtower/internal/fsutil"
	"watchtower/internal/logcanary"
	"watchtower/internal/tools"
	"watchtower/internal/watchmanact"
	"watchtower/internal/watchmangoal"
	"watchtower/internal/workbenchgit"
)

// toolFx is one project with a goal (root) and its Watchman chat on a file
// database (the apply lock sits beside the file), the write tools
// registered over fake session effects. fx.target makes a target under the
// goal and fx.session a session on the goal, so both are in its tree.
type toolFx struct {
	t              *testing.T
	d              *db.DB
	file           string
	wb, conv, root int64
	reg            *tools.Registry
	fake           *fakeSessions
}

// fakeSessions is the session host and the answerer as the tools see them.
type fakeSessions struct {
	d        *db.DB
	runs     map[int64]askanswer.LiveRun // listed runs, by session
	launch   map[int64]uint64            // the host's current launch, when it moved since Run
	stopErr  error
	startErr error
	runErr   error // every Run read fails with it (the host cannot be read)
	// folderErr is CheckFolder's answer; folderChecks its calls' sub flags.
	folderErr    error
	folderChecks []bool
	// agentErr is CheckAgent's answer; agentChecks the agents it was asked of.
	agentErr    error
	agentChecks []string
	delivery    string // the answer's delivery; "" = as the Answerer said
	starts      []StartRequest
	startIns    []watchmanact.StartPlace
	stops       [][2]int64
	answers     int
	wakes       int
	probe       func(where string) // called inside every effect
	seq         int

	// learnerWakes counts WakeLearner's calls.
	learnerWakes int
	workspace    string           // ToolDeps.Workspace: the limits sidecar's home
	now          func() time.Time // nil = the wall clock
	// chatsGone records ChatsGone's calls; goneLive, whether each named
	// chat still had its row when the call came (it must not: after commit).
	chatsGone [][]int64
	goneLive  []bool

	// saveLines is SaveLines' answer, nil = saved; savedStopped what each call
	// said of the agent.
	saveLines    func(ctx context.Context, id int64) error
	savedStopped []bool

	// close_session's effects: closeFn is Close's answer (nil = a clean
	// cleanup); closes its calls; notifyErr NotifyClosed's answer,
	// notifyPanic makes it panic, notified its calls.
	// stopExits makes a stop end the run, as the port's StopLaunch waits
	// for the exit (close_session re-reads the run before its delete).
	stopExits   bool
	closeFn     func(ctx context.Context, wb, id int64) (CloseOutcome, error)
	closes      [][2]int64
	notifyErr   error
	notifyPanic bool
	// removeErr is RemoveFolder's answer, removePanic makes it panic;
	// removed are its calls, removedLive whether the row still stood then
	// (it must not: after the delete).
	removeErr   error
	removePanic bool
	removed     []int64
	removedLive []bool
	// runPanic makes Run panic (close_session's re-checks past its mark).
	runPanic bool
	notified [][2]int64

	// A check-in's effects: startTargets are StartTarget's calls (workbench,
	// target); parked is AskParked's answer (nil = never parked), asked its
	// calls; unattendedStarts says of each StartIn whether its checkout was
	// marked unattended.
	startTargets     [][2]int64
	parked           func(askID int64, answer string) (string, bool, error)
	asked            []int64
	unattendedStarts []bool
	// launchErr fails StartIn once its session has a row and is handed over;
	// launched are the sessions whose agent StartIn started.
	launchErr error
	launched  []int64
	// activity is Activity's answer, nil = not readable.
	activity watchmangoal.ActivityFunc
	// closeReadyErr is CloseReady's answer, closeReady its calls.
	closeReadyErr error
	closeReady    []int64
}

func (f *fakeSessions) hit(where string) {
	if f.probe != nil {
		f.probe(where)
	}
}

func (f *fakeSessions) newSessionRow(wb, target int64) int64 {
	return f.newSessionRowIn(wb, target, "/repo/acme-web")
}

func (f *fakeSessions) newSessionRowIn(wb, target int64, dir string) int64 {
	f.seq++
	res, err := f.d.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, target_id, folder_path, agent_session_id, last_active_at)
		VALUES (?, 'claude', 'started', ?, ?, ?, '2026-12-01T00:00:00Z')`, wb, nullID(target), dir, fmt.Sprintf("started-%d", f.seq))
	if err != nil {
		panic(err)
	}
	id, _ := res.LastInsertId()
	return id
}

// setParent records the start's parent on its row, as sessionstart's
// insert does.
func (f *fakeSessions) setParent(id, parent int64) {
	if parent == 0 {
		return
	}
	if _, err := f.d.Exec(`UPDATE terminal_sessions SET parent_session_id = ? WHERE id = ?`, parent, id); err != nil {
		panic(err)
	}
}

// clock reads f.now at each call, so a test may set it after the tools are
// built.
func (f *fakeSessions) clock() func() time.Time {
	return func() time.Time {
		if f.now != nil {
			return f.now()
		}
		return time.Now()
	}
}

func (f *fakeSessions) deps() ToolDeps {
	answerer := askanswer.New(askanswer.Deps{DB: f.d, Sessions: noHost{}})
	return ToolDeps{
		Workspace: f.workspace,
		Now:       f.clock(),
		Activity: func(ctx context.Context, id int64) watchmangoal.Activity {
			if f.activity == nil {
				return watchmangoal.Activity{}
			}
			return f.activity(ctx, id)
		},
		Run: func(_ context.Context, id int64) (askanswer.LiveRun, bool, error) {
			f.hit("run")
			if f.runPanic {
				panic("host reader bug")
			}
			if f.runErr != nil {
				return askanswer.LiveRun{}, false, f.runErr
			}
			r, ok := f.runs[id]
			return r, ok, nil
		},
		Start: func(_ context.Context, r StartRequest) (StartResult, error) {
			f.hit("start")
			f.starts = append(f.starts, r)
			id := f.newSessionRow(r.WorkbenchID, r.TargetID)
			f.setParent(id, r.ParentSessionID)
			if f.startErr != nil {
				// sessionstart's own recovery: the row it made is settled failed.
				if err := f.d.SetTerminalSessionLaunchError(context.Background(), id, f.startErr.Error(), time.Now()); err != nil {
					panic(err)
				}
				return StartResult{SessionID: id, State: "failed"}, f.startErr
			}
			return StartResult{SessionID: id, State: "running"}, nil
		},
		StartTarget: func(_ context.Context, wb, target int64, runs func() error) (int64, error) {
			f.hit("start_target")
			if err := runs(); err != nil {
				return 0, err
			}
			f.startTargets = append(f.startTargets, [2]int64{wb, target})
			if f.startErr != nil {
				return 0, f.startErr
			}
			return f.newSessionRow(wb, target), nil
		},
		AskParked: func(_ context.Context, askID int64, answer string) (string, bool, error) {
			f.hit("ask_parked")
			f.asked = append(f.asked, askID)
			if f.parked == nil {
				return "", false, nil
			}
			return f.parked(askID, answer)
		},
		CloseReady: func(_ context.Context, _, id int64) error {
			f.hit("close_ready")
			f.closeReady = append(f.closeReady, id)
			return f.closeReadyErr
		},
		SaveLines: func(ctx context.Context, id int64, stopped bool) error {
			f.hit("save_lines")
			f.savedStopped = append(f.savedStopped, stopped)
			if f.saveLines == nil {
				return nil
			}
			return f.saveLines(ctx, id)
		},
		StartIn: func(ctx context.Context, p watchmanact.StartPlace) (int64, error) {
			f.hit("start_in")
			f.startIns = append(f.startIns, p)
			f.unattendedStarts = append(f.unattendedStarts, workbenchgit.IsUnattendedCheckout(ctx))
			if f.startErr != nil {
				return 0, f.startErr
			}
			id := f.newSessionRowIn(p.WorkbenchID, p.TargetID, p.Dir)
			f.setParent(id, p.ParentSessionID)
			// sessionstart's order: the row with its claim, the hand-over, the
			// last look, the launch; a failure of any settles the row failed.
			err := f.d.WithTx(func(tx *sql.Tx) error { return db.LinkWatchmanStartTx(ctx, tx, id) })
			if err == nil && p.HandOver != nil {
				err = p.HandOver(ctx, id)
			}
			if err == nil && p.BriefTail != nil {
				f.startIns[len(f.startIns)-1].Brief += p.BriefTail()
			}
			if err == nil {
				f.hit("launch")
				if p.BeforeLaunch != nil {
					err = p.BeforeLaunch(ctx, id)
				}
			}
			if err == nil {
				err = f.launchErr
			}
			if errors.Is(err, watchmanact.ErrAlreadyRuns) {
				return id, err // the other client's run: the row is not failed
			}
			if err != nil {
				if err := f.d.SetTerminalSessionLaunchError(context.Background(), id, "not launched", time.Now()); err != nil {
					panic(err)
				}
				return id, err
			}
			f.launched = append(f.launched, id)
			return id, nil
		},
		CheckFolder: func(_ context.Context, _, _ int64, sub bool) error {
			f.hit("check_folder")
			f.folderChecks = append(f.folderChecks, sub)
			return f.folderErr
		},
		CheckAgent: func(_ context.Context, agent string) error {
			f.hit("check_agent")
			f.agentChecks = append(f.agentChecks, agent)
			return f.agentErr
		},
		Stop: func(_ context.Context, id int64, launch uint64) error {
			f.hit("stop")
			if cur, moved := f.launch[id]; moved && cur != launch {
				return watchmanact.ErrRunChanged
			}
			if f.stopErr != nil {
				return f.stopErr
			}
			f.stops = append(f.stops, [2]int64{id, int64(launch)})
			if f.stopExits {
				delete(f.runs, id)
			}
			return nil
		},
		Answer: func(ctx context.Context, r askanswer.AnswerRequest) (askanswer.Result, error) {
			f.hit("answer")
			f.answers++
			res, err := answerer.Answer(ctx, r)
			if err == nil && res.Stored && f.delivery != "" {
				res.Delivery = f.delivery
			}
			return res, err
		},
		WakeMessages: func() { f.wakes++ },
		Close: func(ctx context.Context, wb, id int64) (CloseOutcome, error) {
			f.hit("close")
			f.closes = append(f.closes, [2]int64{wb, id})
			if f.closeFn != nil {
				return f.closeFn(ctx, wb, id)
			}
			return CloseOutcome{Summary: "removed the worktree and the branch"}, nil
		},
		NotifyClosed: func(_ context.Context, wb, id int64) error {
			f.hit("notify_closed")
			f.notified = append(f.notified, [2]int64{wb, id})
			if f.notifyPanic {
				panic("notice bug")
			}
			return f.notifyErr
		},
		RemoveFolder: func(ctx context.Context, id int64) error {
			f.hit("remove_folder")
			_, err := f.d.TerminalDeleteRequestedAt(ctx, id)
			f.removed = append(f.removed, id)
			f.removedLive = append(f.removedLive, !errors.Is(err, db.ErrTerminalSessionNotFound))
			if f.removePanic {
				panic("folder bug")
			}
			return f.removeErr
		},
		WakeLearner: func() { f.learnerWakes++ },
		ChatsGone: func(ids []int64) {
			f.chatsGone = append(f.chatsGone, ids)
			for _, id := range ids {
				var live bool
				if err := f.d.QueryRow(`SELECT EXISTS (SELECT 1 FROM chat_conversations WHERE id = ?)`, id).Scan(&live); err != nil {
					panic(err)
				}
				f.goneLive = append(f.goneLive, live)
			}
		},
	}
}

// noHost is a session host that runs nothing.
type noHost struct{}

func (noHost) Live(context.Context, int64) (askanswer.LiveRun, bool, error) {
	return askanswer.LiveRun{}, false, nil
}

func (noHost) Deliver(context.Context, askanswer.DeliverRequest) (askanswer.DeliverResult, error) {
	return askanswer.DeliverResult{}, errors.New("no host")
}

func newToolFx(t *testing.T) *toolFx {
	t.Helper()
	file := filepath.Join(t.TempDir(), "w.db")
	d, err := db.Open(file)
	require.NoError(t, err)
	t.Cleanup(func() { d.Close() })
	fx := &toolFx{t: t, d: d, file: file}
	fx.wb = newWorkbench(t, d)
	fx.root = newTarget(t, d, fx.wb, "feature/root", "in_progress")
	fx.conv = exec(t, d, `INSERT INTO chat_conversations (title, context_type, context_id, created_at, updated_at)
		VALUES ('', ?, ?, 0, 0)`, db.WatchmanGoalContextType, strconv.FormatInt(fx.root, 10))
	newOwnerTurn(t, d, fx.conv, "do it", "t1", time.Now())
	fx.fake = &fakeSessions{d: d, runs: map[int64]askanswer.LiveRun{}, launch: map[int64]uint64{}, workspace: t.TempDir()}
	fx.reg = tools.New(d)
	for _, tl := range append(WriteTools(fx.fake.deps()), GoalTools(fx.fake.deps())...) {
		require.NoError(t, fx.reg.Register(tl))
	}
	return fx
}

// binding is the root goal's Watchman chat binding on a turn from origin.
func (fx *toolFx) binding(origin, grants string) tools.Binding {
	return tools.Binding{Surface: tools.SurfaceWatchman, ConversationID: fx.conv, ContextType: db.WatchmanGoalContextType,
		ContextID: strconv.FormatInt(fx.root, 10), WorkbenchID: fx.wb, TurnID: "t1",
		TurnGate: WatchmanTurnGate(ParseAccess(origin, grants))}
}

// target is a target of the project under the root goal.
func (fx *toolFx) target(text, status string) int64 {
	fx.t.Helper()
	id := newTarget(fx.t, fx.d, fx.wb, text, status)
	exec(fx.t, fx.d, `UPDATE targets SET parent_id = ? WHERE id = ?`, fx.root, id)
	return id
}

// session is a session of the project on the root goal.
func (fx *toolFx) session(title string) int64 {
	fx.t.Helper()
	return newSession(fx.t, fx.d, fx.wb, title, fx.root)
}

// call proposes tool on the Mac's turn in the goal chat; the seeded execute
// trust (migration 00234) applies it at once.
func (fx *toolFx) call(tool string, args map[string]any) (tools.Receipt, error) {
	fx.t.Helper()
	if _, ok := args["reason"]; !ok {
		args["reason"] = "the owner asked"
	}
	raw, err := json.Marshal(args)
	require.NoError(fx.t, err)
	return fx.reg.Propose(context.Background(), tool, raw, fx.binding(OriginMac, ""))
}

func (fx *toolFx) running(session int64, launch uint64) {
	fx.fake.runs[session] = askanswer.LiveRun{SessionID: session, Run: launch, Agent: "claude"}
}

func (fx *toolFx) count(q string, args ...any) int {
	fx.t.Helper()
	var n int
	require.NoError(fx.t, fx.d.QueryRow(q, args...).Scan(&n))
	return n
}

func resultOf(t *testing.T, rc tools.Receipt) sessionResult {
	t.Helper()
	raw, err := json.Marshal(rc.Result)
	require.NoError(t, err)
	var r sessionResult
	require.NoError(t, json.Unmarshal(raw, &r))
	return r
}

func (fx *toolFx) action(id int64) *db.AgentAction {
	fx.t.Helper()
	row, err := fx.d.GetAgentAction(id)
	require.NoError(fx.t, err)
	return row
}

// TestOrchestratorTools_ExecuteAndJournal: each write runs with no card and
// leaves an applied row with the chat's surface, context, conversation and
// turn; a start's and a restart's result names the started session.
func TestOrchestratorTools_ExecuteAndJournal(t *testing.T) {
	fx := newToolFx(t)
	target := fx.target("feature/billing", "in_progress")
	s := newSession(t, fx.d, fx.wb, "billing", target)
	other := newSession(t, fx.d, fx.wb, "web", target)
	fx.running(s, 3)
	fx.running(other, 4)
	ask := newAsk(t, fx.d, fx.wb, s, "Which?", "pick")

	cases := []struct {
		tool string
		args map[string]any
	}{
		{"start_project_session", map[string]any{"target_id": target}},
		{"stop_session", map[string]any{"session_id": other}},
		{"restart_session", map[string]any{"session_id": s}},
		{"message_session", map[string]any{"session_id": s, "text": "run the billing tests"}},
		{"answer_ask", map[string]any{"ask_id": ask, "answer": map[string]any{"note": "ship it"}}},
	}
	require.Len(t, cases, len(WriteTools(ToolDeps{})), "every tool is exercised")
	for _, c := range cases {
		rc, err := fx.call(c.tool, c.args)
		require.NoError(t, err, c.tool)
		require.Equal(t, "applied", rc.Status, "%s: %s", c.tool, rc.Error)
		row := fx.action(rc.ActionID)
		assert.Equal(t, tools.SurfaceWatchman, row.Surface, c.tool)
		assert.Equal(t, db.WatchmanGoalContextType, row.ContextType, c.tool)
		assert.Equal(t, strconv.FormatInt(fx.root, 10), row.ContextID, c.tool)
		assert.Equal(t, fx.conv, row.ConversationID, c.tool)
		assert.Equal(t, "t1", row.TurnID, c.tool)
		res := resultOf(t, rc)
		assert.NotEmpty(t, res.Line, c.tool)
		if c.tool == "start_project_session" || c.tool == "restart_session" {
			assert.Positive(t, res.SessionID, c.tool)
			assert.Contains(t, row.ResultJSON, `"session_id":`+strconv.FormatInt(res.SessionID, 10), c.tool)
		}
	}
	require.Len(t, fx.fake.startIns, 1)
	p := fx.fake.startIns[0]
	assert.Equal(t, watchmanact.StartPlace{WorkbenchID: fx.wb, TargetID: target, Dir: "/repo/acme-web", Agent: "claude", Brief: p.Brief, Restart: true}, p)
	assert.Contains(t, p.Brief, fmt.Sprintf("restarted session #%d", s))
	assert.Equal(t, [][2]int64{{other, 4}, {s, 3}}, fx.fake.stops)
}

// TestOrchestratorRestart_HelperStaysOne: a sub-session that inherited its
// parent's target is replaced by one that did too; one given its target by
// name stays its owner.
func TestOrchestratorRestart_HelperStaysOne(t *testing.T) {
	for _, mark := range []int{1, 2} {
		fx := newToolFx(t)
		target := fx.target("feature/billing", "in_progress")
		parent := newSession(t, fx.d, fx.wb, "billing", target)
		helper := newSession(t, fx.d, fx.wb, "helper", target)
		_, err := fx.d.Exec(`UPDATE terminal_sessions SET parent_session_id = ?, target_inherited = ? WHERE id = ?`, parent, mark, helper)
		require.NoError(t, err)
		rc, err := fx.call("restart_session", map[string]any{"session_id": helper})
		require.NoError(t, err)
		require.Equal(t, "applied", rc.Status, rc.Error)
		require.Len(t, fx.fake.startIns, 1)
		assert.Equal(t, parent, fx.fake.startIns[0].ParentSessionID)
		assert.Equal(t, mark == 1, fx.fake.startIns[0].TargetInherited)
		assert.True(t, fx.fake.startIns[0].Restart)
	}
}

// TestOrchestratorStart_CrashBeforeSpawnIsFailed: a start that dies after
// its session row leaves the row failed (sessionstart's recovery), the
// action failed and naming it, and nothing starts again.
func TestOrchestratorStart_CrashBeforeSpawnIsFailed(t *testing.T) {
	fx := newToolFx(t)
	fx.fake.startErr = errors.New("the host closed")
	target := fx.target("feature/billing", "todo")
	rc, err := fx.call("start_project_session", map[string]any{"target_id": target, "prompt": "fix the billing page"})
	require.NoError(t, err)
	require.Equal(t, "failed", rc.Status)
	require.Len(t, fx.fake.starts, 1)
	var id int64
	var launchErr string
	require.NoError(t, fx.d.QueryRow(`SELECT id, COALESCE(agent_error, '') FROM terminal_sessions ORDER BY id DESC LIMIT 1`).Scan(&id, &launchErr))
	assert.Contains(t, launchErr, "the host closed")
	assert.Contains(t, rc.Error, fmt.Sprintf("session #%d failed to start", id))

	_, err = fx.reg.Apply(context.Background(), rc.ActionID)
	require.Error(t, err, "a failed row is never applied again")
	assert.Len(t, fx.fake.starts, 1, "no second start")
}

// TestOrchestratorTools_ApplyLock: every write's body runs under the
// conversation's apply lock; a row settled before the lock runs nothing; a
// wait cut by its context runs nothing.
func TestOrchestratorTools_ApplyLock(t *testing.T) {
	fx := newToolFx(t)
	path, err := ApplyLockPath(fx.file, fx.conv)
	require.NoError(t, err)
	// The goal chat's scope reads the host (start_project_session counts the
	// tree's live sessions) at the proposal, outside any lock; every probe
	// made while a write's body runs must find the lock held.
	applying := false
	for _, tl := range WriteTools(ToolDeps{}) {
		rt, ok := fx.reg.Get(tl.Name)
		require.True(t, ok, tl.Name)
		run := rt.Execute
		rt.Execute = func(ctx context.Context, d *db.DB, c tools.Call) (any, error) {
			applying = true
			defer func() { applying = false }()
			return run(ctx, d, c)
		}
	}
	held := map[string]bool{}
	fx.fake.probe = func(where string) {
		if !applying {
			return
		}
		unlock, ok, err := fsutil.TryLockFile(path)
		require.NoError(t, err)
		if ok {
			unlock()
			assert.Failf(t, "ran without the lock", "%s", where)
		}
		if _, seen := held[where]; !seen {
			held[where] = true
		}
		held[where] = held[where] && !ok
	}
	target := fx.target("feature/billing", "in_progress")
	s := newSession(t, fx.d, fx.wb, "billing", target)
	fx.running(s, 1)
	ask := newAsk(t, fx.d, fx.wb, s, "Which?", "pick")
	for tool, args := range map[string]map[string]any{
		"start_project_session": {"target_id": target},
		"message_session":       {"session_id": s, "text": "hello"},
		"answer_ask":            {"ask_id": ask, "answer": map[string]any{"note": "yes"}},
		"stop_session":          {"session_id": s},
	} {
		rc, err := fx.call(tool, args)
		require.NoError(t, err, tool)
		require.Equal(t, "applied", rc.Status, "%s: %s", tool, rc.Error)
	}
	fx.running(s, 2)
	rc, err := fx.call("restart_session", map[string]any{"session_id": s})
	require.NoError(t, err)
	require.Equal(t, "applied", rc.Status, rc.Error)
	for _, where := range []string{"start", "run", "answer", "stop", "start_in"} {
		assert.True(t, held[where], "%s ran without the lock", where)
	}

	// The lock spans the claim and the outcome (Tool.ApplyLock): a row
	// waiting on it is still approved, so the sweep never settles it, and
	// a wait cut by its context claims and runs nothing.
	for _, tl := range WriteTools(ToolDeps{}) {
		assert.NotNil(t, tl.ApplyLock, tl.Name)
	}
	unlock, ok, err := fsutil.TryLockFile(path)
	require.NoError(t, err)
	require.True(t, ok)
	defer unlock()
	pending := newAction(t, fx.d, fx.conv, fx.wb, "stop_session", "t1", time.Now())
	exec(t, fx.d, `UPDATE agent_actions SET status = 'approved', args_json = ? WHERE id = ?`,
		fmt.Sprintf(`{"session_id":%d,"reason":"r"}`, s), pending)
	stops := len(fx.fake.stops)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = fx.reg.Apply(ctx, pending)
	require.ErrorIs(t, err, context.Canceled)
	assert.Equal(t, "approved", fx.action(pending).Status)
	assert.Len(t, fx.fake.stops, stops, "nothing ran")
}

// TestOrchestratorRestart_StartFailureIsSaid: a restart whose start fails
// says the session was stopped and not started again, with the reason; one
// whose stop fails starts nothing.
func TestOrchestratorRestart_StartFailureIsSaid(t *testing.T) {
	fx := newToolFx(t)
	target := fx.target("feature/billing", "in_progress")
	s := newSession(t, fx.d, fx.wb, "billing", target)
	fx.running(s, 5)
	fx.fake.startErr = errors.New("no worktree")
	rc, err := fx.call("restart_session", map[string]any{"session_id": s})
	require.NoError(t, err)
	require.Equal(t, "failed", rc.Status)
	assert.Contains(t, rc.Error, fmt.Sprintf("#%d stopped, not started again: no worktree", s))
	assert.Len(t, fx.fake.stops, 1)

	fx.fake.startErr, fx.fake.stopErr = nil, errors.New("host refused")
	fx.fake.startIns = nil
	rc, err = fx.call("restart_session", map[string]any{"session_id": s})
	require.NoError(t, err)
	require.Equal(t, "failed", rc.Status)
	assert.Contains(t, rc.Error, "was not stopped")
	assert.Empty(t, fx.fake.startIns, "a failed stop starts nothing")
}

// TestOrchestratorRestart_NotRunningIsNotStopped: a restart of a session
// that is not running starts the new one and reports no stop.
func TestOrchestratorRestart_NotRunningIsNotStopped(t *testing.T) {
	fx := newToolFx(t)
	target := fx.target("feature/billing", "in_progress")
	s := newSession(t, fx.d, fx.wb, "billing", target)
	rc, err := fx.call("restart_session", map[string]any{"session_id": s})
	require.NoError(t, err)
	require.Equal(t, "applied", rc.Status, rc.Error)
	require.Len(t, fx.fake.startIns, 1)
	assert.Empty(t, fx.fake.stops)
	res := resultOf(t, rc)
	assert.Zero(t, res.Stopped, "nothing was stopped")
	assert.Equal(t, fmt.Sprintf("#%d was not running; started #%d", s, res.SessionID), res.Line)
}

// TestOrchestratorRestart_WorktreeHandOverFailureLineOmitsErrorText: a
// restart whose worktree hand-over fails (the new session's folder holds a
// ".git" that is neither a git directory nor a gitdir file) says so in a
// fixed phrase; the error's path never reaches the phone's line.
func TestOrchestratorRestart_WorktreeHandOverFailureLineOmitsErrorText(t *testing.T) {
	fx := newToolFx(t)
	target := fx.target("feature/billing", "in_progress")
	s := newSession(t, fx.d, fx.wb, "billing", target)
	fx.running(s, 2)
	bad := filepath.Join(t.TempDir(), "My Project")
	require.NoError(t, os.MkdirAll(bad, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(bad, ".git"), []byte("denied\n"), 0o600))
	// The replacement starts in the stopped session's folder.
	exec(t, fx.d, `UPDATE terminal_sessions SET folder_path = ? WHERE id = ?`, bad, s)
	logs := logcanary.Capture(t)
	rc, err := fx.call("restart_session", map[string]any{"session_id": s})
	require.NoError(t, err)
	require.Equal(t, "applied", rc.Status, rc.Error)
	res := resultOf(t, rc)
	assert.Equal(t, fmt.Sprintf("Restarted session #%d as #%d; its worktree stays with #%d: the worktree could not be handed over",
		s, res.SessionID, s), res.Line)
	assert.NotContains(t, res.Line, "/", "the error's text never reaches the phone's line")
	assert.NotContains(t, res.Line, "Project")
	assertFailureLogged(t, logs, fmt.Sprintf("orchestrator: restart_session: #%d's worktree not handed over to #%d (", s, res.SessionID), bad)
}

// assertFailureLogged: the failure is logged once, under its fixed prefix,
// and the seeded error text (a path in "My Project") never reaches the log
// (FILES-01).
func assertFailureLogged(t *testing.T, logs *logcanary.Sink, prefix, path string) {
	t.Helper()
	out := logs.String()
	assert.Equal(t, 1, strings.Count(out, prefix), "logged once: %s", out)
	assert.NotContains(t, out, "Project")
	assert.NotContains(t, out, path)
}

// TestOrchestratorRestart_InTheAgentsWorktree: the new session starts where
// the agent works — the worktree Watchtower placed the session in, or the
// linked worktree the agent moved to — and takes over what the stopped one
// owned there, so the stopped one's cleanup leaves the worktree alone: the
// placement while the worktree is on the branch it placed, and the ledger
// row, which stays ledger-only — no placement is made from it, so the new
// session's cleanup refuses the moved-to worktree, born before it.
func TestOrchestratorRestart_InTheAgentsWorktree(t *testing.T) {
	gitOK(t)
	home := realDir(t, t.TempDir())
	gitRun(t, home, "init", "-q", "-b", "main")
	gitRun(t, home, "commit", "-q", "--allow-empty", "-m", "init")
	moved := filepath.Join(filepath.Dir(home), filepath.Base(home)+"-wt2")
	gitRun(t, home, "worktree", "add", "-q", "-b", "wt2", moved)
	moved = realDir(t, moved)
	placed := filepath.Join(filepath.Dir(home), filepath.Base(home)+"-billing")
	gitRun(t, home, "worktree", "add", "-q", "-b", "wt/billing", placed)
	placed = realDir(t, placed)

	for _, c := range []struct {
		name, folder, cwd, want, branch, newBranch string
	}{
		{"placed by Watchtower", placed, "", placed, "wt/billing", "wt/billing"},
		{"the agent moved", home, moved, moved, "", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			fx := newToolFx(t)
			exec(t, fx.d, `UPDATE projects SET folder_path = ? WHERE id = ?`, home, fx.wb)
			target := fx.target("feature/billing", "in_progress")
			s := newSession(t, fx.d, fx.wb, "billing", target)
			// The stopped session started before either worktree was made.
			exec(t, fx.d, `UPDATE terminal_sessions SET folder_path = ?, created_at = ? WHERE id = ?`,
				c.folder, time.Now().Add(-time.Hour).UTC().Format(time.RFC3339), s)
			if c.cwd != "" {
				exec(t, fx.d, `UPDATE terminal_sessions SET agent_cwd = ?, agent_cwd_at = ? WHERE id = ?`, c.cwd, db.AgentStateStamp(time.Now()), s)
			}
			if c.branch != "" {
				exec(t, fx.d, `UPDATE terminal_sessions SET worktree_branch = ?, worktree_base = 'abc123' WHERE id = ?`, c.branch, s)
			}
			exec(t, fx.d, `INSERT INTO terminal_session_worktrees (session_id, root, branch, first_at) VALUES (?, ?, 'wt2', ?)`,
				s, c.want, db.AgentStateStamp(time.Now()))
			fx.running(s, 3)
			rc, err := fx.call("restart_session", map[string]any{"session_id": s})
			require.NoError(t, err)
			require.Equal(t, "applied", rc.Status, rc.Error)
			require.Len(t, fx.fake.startIns, 1)
			assert.Equal(t, c.want, fx.fake.startIns[0].Dir)
			assert.Contains(t, fx.fake.startIns[0].Brief, "Worktree: "+c.want)
			res := resultOf(t, rc)
			assert.Equal(t, s, res.Stopped)

			var ledgerOld, ledgerNew int
			require.NoError(t, fx.d.QueryRow(`SELECT COUNT(*) FROM terminal_session_worktrees WHERE session_id = ?`, s).Scan(&ledgerOld))
			require.NoError(t, fx.d.QueryRow(`SELECT COUNT(*) FROM terminal_session_worktrees WHERE session_id = ?`, res.SessionID).Scan(&ledgerNew))
			assert.Zero(t, ledgerOld, "the stopped session owns no worktree")
			assert.Equal(t, 1, ledgerNew)
			var oldBranch, newBranch sql.NullString
			require.NoError(t, fx.d.QueryRow(`SELECT worktree_branch FROM terminal_sessions WHERE id = ?`, s).Scan(&oldBranch))
			require.NoError(t, fx.d.QueryRow(`SELECT worktree_branch FROM terminal_sessions WHERE id = ?`, res.SessionID).Scan(&newBranch))
			assert.False(t, oldBranch.Valid)
			assert.Equal(t, c.newBranch, newBranch.String)
		})
	}
}

func realDir(t *testing.T, p string) string {
	t.Helper()
	r, err := filepath.EvalSymlinks(p)
	require.NoError(t, err)
	return r
}

func gitOK(t *testing.T) {
	t.Helper()
	if _, err := osexec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
}

func gitRun(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := osexec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false"}, args...)...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, string(out))
}

// TestOrchestratorStop_OtherLaunchIsKept: Stop stops the launch Run read; a
// session restarted since keeps running and the action says so.
func TestOrchestratorStop_OtherLaunchIsKept(t *testing.T) {
	fx := newToolFx(t)
	s := fx.session("billing")
	fx.running(s, 7)
	fx.fake.launch[s] = 8 // relaunched between the read and the stop
	rc, err := fx.call("stop_session", map[string]any{"session_id": s})
	require.NoError(t, err)
	require.Equal(t, "failed", rc.Status)
	assert.Contains(t, rc.Error, fmt.Sprintf("#%d was restarted meanwhile; not stopped", s))
	assert.Empty(t, fx.fake.stops)
}

// TestOrchestratorTools_NotFoundAcrossProjects: another project's session,
// target or ask is not found, and no row is written.
func TestOrchestratorTools_NotFoundAcrossProjects(t *testing.T) {
	fx := newToolFx(t)
	otherWB, err := fx.d.CreateWorkbench("acme-api", t.TempDir())
	require.NoError(t, err)
	s := newSession(t, fx.d, otherWB, "api", 0)
	fx.running(s, 1)
	target := newTarget(t, fx.d, otherWB, "feature/billing", "todo")
	ask := newAsk(t, fx.d, otherWB, s, "Which?", "pick")
	for tool, args := range map[string]map[string]any{
		"start_project_session": {"target_id": target},
		"stop_session":          {"session_id": s},
		"restart_session":       {"session_id": s},
		"message_session":       {"session_id": s, "text": "hi"},
		"answer_ask":            {"ask_id": ask, "answer": map[string]any{"note": "yes"}},
	} {
		_, err := fx.call(tool, args)
		var verr *tools.ValidationError
		require.ErrorAs(t, err, &verr, tool)
		assert.Contains(t, verr.Msg, "in this project", tool)
	}
	assert.Zero(t, fx.count(`SELECT COUNT(*) FROM agent_actions`))
	assert.Empty(t, fx.fake.stops)
}

// TestOrchestratorMessage_StoppedSessionRefused: a session that does not run
// gets no message: "#N is not running", no queued row.
func TestOrchestratorMessage_StoppedSessionRefused(t *testing.T) {
	fx := newToolFx(t)
	s := fx.session("billing")
	rc, err := fx.call("message_session", map[string]any{"session_id": s, "text": "run the billing tests"})
	require.NoError(t, err)
	require.Equal(t, "failed", rc.Status)
	assert.Equal(t, fmt.Sprintf("#%d is not running", s), rc.Error)
	assert.Zero(t, fx.count(`SELECT COUNT(*) FROM session_messages`))
	assert.Zero(t, fx.fake.wakes)

	fx.running(s, 1)
	rc, err = fx.call("message_session", map[string]any{"session_id": s, "text": "run the billing tests"})
	require.NoError(t, err)
	require.Equal(t, "applied", rc.Status, rc.Error)
	assert.Equal(t, fmt.Sprintf("Queued for #%d — after your line", s), resultOf(t, rc).Line)
	assert.Equal(t, 1, fx.count(`SELECT COUNT(*) FROM session_messages WHERE to_session_id = ? AND from_session_id IS NULL AND state = 'queued'`, s))
	assert.Equal(t, 1, fx.fake.wakes)
}

// TestOrchestratorTools_HardLimitRefused: a message or an answer that names a
// hard limit is refused with the limit's reason (the first of the list when it
// names several); nothing is stored, typed or queued.
func TestOrchestratorTools_HardLimitRefused(t *testing.T) {
	fx := newToolFx(t)
	s := fx.session("billing")
	fx.running(s, 1)
	ask := newAsk(t, fx.d, fx.wb, s, "Which?", "pick")
	texts := map[string]string{
		"send a message to the slack channel about the release": "a message outside the workbench",
		"push the branch to main when green":                    "a push or rebase onto main",
		// Two limits in one text: the first row of the list is named.
		"cut a release and post in the slack channel":    "a release",
		"upload to TestFlight, then message the channel": "a TestFlight upload",
	}
	for text, reason := range texts {
		_, err := fx.call("message_session", map[string]any{"session_id": s, "text": text})
		var verr *tools.ValidationError
		require.ErrorAs(t, err, &verr, text)
		assert.Contains(t, verr.Msg, reason)

		_, err = fx.call("answer_ask", map[string]any{"ask_id": ask, "answer": map[string]any{"note": text}})
		require.ErrorAs(t, err, &verr, text)
		assert.Contains(t, verr.Msg, reason)
	}
	assert.Zero(t, fx.count(`SELECT COUNT(*) FROM agent_actions`))
	assert.Zero(t, fx.count(`SELECT COUNT(*) FROM session_messages`))
	assert.Equal(t, 1, fx.count(`SELECT COUNT(*) FROM owner_asks WHERE id = ? AND status = 'open'`, ask))
	assert.Zero(t, fx.fake.answers)
}

// TestOrchestratorAnswer_HeldLineIsQueued: an answer the session cannot take
// now is queued as one chat message with the answer line; a submitted one
// queues nothing.
func TestOrchestratorAnswer_HeldLineIsQueued(t *testing.T) {
	fx := newToolFx(t)
	s := fx.session("billing")
	fx.running(s, 1)
	held := newAsk(t, fx.d, fx.wb, s, "Which?", "pick")
	typed := newAsk(t, fx.d, fx.wb, s, "And?", "pick")

	fx.fake.delivery = askanswer.DeliveryHeld
	rc, err := fx.call("answer_ask", map[string]any{"ask_id": held, "answer": map[string]any{"note": "ship it"}})
	require.NoError(t, err)
	require.Equal(t, "applied", rc.Status, rc.Error)
	var text string
	require.NoError(t, fx.d.QueryRow(`SELECT text FROM session_messages WHERE to_session_id = ?`, s).Scan(&text))
	assert.Contains(t, text, fmt.Sprintf("Ask #%d answered", held))
	assert.Contains(t, resultOf(t, rc).Line, "after your line")

	fx.fake.delivery = askanswer.DeliverySubmitted
	rc, err = fx.call("answer_ask", map[string]any{"ask_id": typed, "answer": map[string]any{"note": "go"}})
	require.NoError(t, err)
	require.Equal(t, "applied", rc.Status, rc.Error)
	assert.Equal(t, 1, fx.count(`SELECT COUNT(*) FROM session_messages`))
	// Both answers won their compare-and-set: each carries the chat's
	// provenance, written in that transaction (D7).
	assert.Equal(t, 2, fx.count(`SELECT COUNT(*) FROM orchestrator_answers o JOIN agent_actions x ON x.id = o.action_id
		WHERE x.tool = 'answer_ask' AND o.ask_id IN (?, ?)`, held, typed))

	// A stall restart carried the ask to its replacement after the tool read
	// it: the held line goes to the session the row names at the write.
	moved := newAsk(t, fx.d, fx.wb, s, "Then?", "pick")
	next := fx.session("billing-2")
	fx.running(next, 1)
	fx.fake.delivery = askanswer.DeliveryHeld
	fx.fake.probe = func(where string) {
		if where == "answer" {
			exec(t, fx.d, `UPDATE owner_asks SET session_id = ? WHERE id = ?`, next, moved)
		}
	}
	rc, err = fx.call("answer_ask", map[string]any{"ask_id": moved, "answer": map[string]any{"note": "go"}})
	require.NoError(t, err)
	require.Equal(t, "applied", rc.Status, rc.Error)
	assert.Equal(t, 1, fx.count(`SELECT COUNT(*) FROM session_messages WHERE to_session_id = ?`, next))
	assert.Equal(t, 1, fx.count(`SELECT COUNT(*) FROM session_messages WHERE to_session_id = ?`, s), "nothing more to the stopped one")
	assert.Equal(t, next, resultOf(t, rc).SessionID)
}

// TestOrchestratorAnswer_QueueFailureLineOmitsErrorText: a held line that
// cannot be queued says so in a fixed phrase; the error's path never reaches
// the phone's line.
func TestOrchestratorAnswer_QueueFailureLineOmitsErrorText(t *testing.T) {
	fx := newToolFx(t)
	s := fx.session("billing")
	fx.running(s, 1)
	ask := newAsk(t, fx.d, fx.wb, s, "Which?", "pick")
	exec(t, fx.d, `CREATE TRIGGER queue_fails BEFORE INSERT ON session_messages
		BEGIN SELECT RAISE(ABORT, 'open /Users/x/My Project/.git: denied'); END`)
	fx.fake.delivery = askanswer.DeliveryHeld
	logs := logcanary.Capture(t)
	rc, err := fx.call("answer_ask", map[string]any{"ask_id": ask, "answer": map[string]any{"note": "ship it"}})
	require.NoError(t, err)
	require.Equal(t, "applied", rc.Status, rc.Error)
	line := resultOf(t, rc).Line
	assert.Contains(t, line, fmt.Sprintf("the line for #%d was not queued", s))
	assert.NotContains(t, line, "/")
	assert.NotContains(t, line, "Project")
	assertFailureLogged(t, logs, fmt.Sprintf("orchestrator: answer_ask: ask #%d's line for #%d was not queued (", ask, s), "/Users/x/My Project")
}

// TestOrchestratorAnswer_OwnerWasFirst: an ask the owner answered first is
// refused and the owner's answer stays; an owner answer landing between the
// proposal and the run loses nothing either (the Answerer's CAS).
func TestOrchestratorAnswer_OwnerWasFirst(t *testing.T) {
	fx := newToolFx(t)
	s := fx.session("billing")
	ask := newAsk(t, fx.d, fx.wb, s, "Which?", "pick")
	exec(t, fx.d, `UPDATE owner_asks SET status = 'answered', answer = '{"note":"mine"}' WHERE id = ?`, ask)
	_, err := fx.call("answer_ask", map[string]any{"ask_id": ask, "answer": map[string]any{"note": "theirs"}})
	var verr *tools.ValidationError
	require.ErrorAs(t, err, &verr)
	assert.Contains(t, verr.Msg, "already answered")

	// Between the proposal's check and the Answerer's write.
	race := newAsk(t, fx.d, fx.wb, s, "And?", "pick")
	deps := fx.fake.deps()
	answer := deps.Answer
	deps.Answer = func(ctx context.Context, r askanswer.AnswerRequest) (askanswer.Result, error) {
		exec(t, fx.d, `UPDATE owner_asks SET status = 'answered', answer = '{"note":"mine"}' WHERE id = ?`, r.Ask.ID)
		return answer(ctx, r)
	}
	reg := tools.New(fx.d)
	for _, tl := range WriteTools(deps) {
		require.NoError(t, reg.Register(tl))
	}
	raw := json.RawMessage(fmt.Sprintf(`{"ask_id":%d,"answer":{"note":"theirs"},"reason":"r"}`, race))
	rc, err := reg.Propose(context.Background(), "answer_ask", raw, fx.binding(OriginMac, ""))
	require.NoError(t, err)
	require.Equal(t, "failed", rc.Status)
	assert.Contains(t, rc.Error, "answered meanwhile")
	assert.Zero(t, fx.count(`SELECT COUNT(*) FROM orchestrator_answers`), "a lost compare-and-set records no provenance")
	for _, id := range []int64{ask, race} {
		var got string
		require.NoError(t, fx.d.QueryRow(`SELECT answer FROM owner_asks WHERE id = ?`, id).Scan(&got))
		assert.JSONEq(t, `{"note":"mine"}`, got)
	}
}

// TestOrchestratorTools_PhoneGrantPerTool: on a phone turn every write tool
// is refused without its ToolGrants entry's grants and admitted with them.
// The grant is the tool's alone: start_project_session hands nothing over
// (#3058), so a `watchman` key asks no extra grant; the tool's schema
// refuses it (TestOrchestratorStart_Refusals).
func TestOrchestratorTools_PhoneGrantPerTool(t *testing.T) {
	grantNames := func(g Grants) string {
		var out []string
		if g.Typing {
			out = append(out, GrantTyping)
		}
		if g.StartSessions {
			out = append(out, GrantStartSessions)
		}
		if g.Permissions {
			out = append(out, GrantPermissions)
		}
		if len(out) == 0 {
			return "none"
		}
		s := out[0]
		for _, n := range out[1:] {
			s += "," + n
		}
		return s
	}
	args := json.RawMessage(`{"reason":"r"}`)
	for _, tl := range WriteTools(ToolDeps{}) {
		g, ok := ToolGrants[tl.Name]
		require.True(t, ok, "%s has no ToolGrants entry", tl.Name)
		err := ParseAccess(OriginPhone, "none").Allows(tl.Name, args)
		require.ErrorIs(t, err, ErrPhoneNotAllowed, tl.Name)
		assert.Equal(t, "This phone is not allowed to do that", err.Error())
		require.NoError(t, ParseAccess(OriginPhone, grantNames(g.Grants)).Allows(tl.Name, args), tl.Name)
	}
	withWatchman := json.RawMessage(`{"prompt":"x","watchman":{"goal":"g"},"reason":"r"}`)
	start := ToolGrants["start_project_session"].Grants
	assert.False(t, start.Permissions)
	require.NoError(t, ParseAccess(OriginPhone, grantNames(start)).Allows("start_project_session", withWatchman))

	// Through the registry: the refusal is the turn gate's, no row.
	fx := newToolFx(t)
	s := fx.session("billing")
	fx.running(s, 1)
	_, err := fx.reg.Propose(context.Background(), "stop_session", json.RawMessage(fmt.Sprintf(`{"session_id":%d,"reason":"r"}`, s)),
		fx.binding(OriginPhone, GrantPermissions))
	var verr *tools.ValidationError
	require.ErrorAs(t, err, &verr)
	assert.Equal(t, "This phone is not allowed to do that", verr.Msg)
	assert.Zero(t, fx.count(`SELECT COUNT(*) FROM agent_actions`))
}

// TestOrchestratorStart_Refusals: the arguments a start refuses before any
// row: no target and no prompt, an unknown agent or folder, an unknown key,
// and `watchman` (the start hands nothing over since #3058).
func TestOrchestratorStart_Refusals(t *testing.T) {
	fx := newToolFx(t)
	for name, args := range map[string]map[string]any{
		"nothing":  {},
		"agent":    {"prompt": "x", "agent": "gpt-9"},
		"folder":   {"prompt": "x", "folder": "nope"},
		"unknown":  {"prompt": "x", "colour": "red"},
		"watchman": {"prompt": "x", "watchman": map[string]any{"goal": "g"}},
	} {
		_, err := fx.call("start_project_session", args)
		var verr *tools.ValidationError
		require.ErrorAs(t, err, &verr, name)
	}
	assert.Zero(t, fx.count(`SELECT COUNT(*) FROM agent_actions`))
	assert.Empty(t, fx.fake.starts)
}
