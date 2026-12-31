package handlers

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"watchtower/internal/aiconsent"
	"watchtower/internal/db"
	"watchtower/internal/hub/actions"
	"watchtower/internal/hub/state"
	"watchtower/internal/hub/wire"
	"watchtower/internal/watchmangoal"
	"watchtower/internal/workbenchfolders"
)

// rowPort is the line port whose Start makes the session's row, as the real
// one does.
type rowPort struct {
	*linePort
	db     *db.DB
	folder string
	kind   string // "" = claude
	ids    []int64
	// started runs once the row is there and its run is live (nil = none).
	started func(sid int64)
}

// end ends session id's run; the host keeps its record.
func (p *rowPort) end(id int64) {
	p.fakePort.mu.Lock()
	defer p.fakePort.mu.Unlock()
	run := p.live[id]
	run.Exited = true
	p.live[id] = run
}

func (p *rowPort) Start(ctx context.Context, r StartRequest) (StartResult, error) {
	if _, err := p.linePort.Start(ctx, r); err != nil {
		return StartResult{}, err
	}
	var target any
	if r.Target != nil {
		target = *r.Target
	}
	res, err := p.db.Exec(`INSERT INTO terminal_sessions (project_id, target_id, kind, title, folder_path, agent_session_id)
		VALUES (?, ?, ?, 'New session', ?, ?)`, r.Workbench, target, cmp.Or(p.kind, "claude"), p.folder, "sid-started-"+strconv.Itoa(len(p.ids)))
	if err != nil {
		return StartResult{}, err
	}
	id, err := res.LastInsertId()
	p.ids = append(p.ids, id)
	if p.started != nil {
		p.fakePort.start(id)
		p.started(id)
	}
	return StartResult{SessionID: id, State: "starting"}, err
}

// watchmanStartEnv is the hand-over's env with a phone that may start
// sessions, a port that makes them and a writer of late echoes.
type watchmanStartEnv struct {
	*watchmanEnv
	port   *rowPort
	echoes *lineEchoes
	nudged []string
}

func newWatchmanStartEnv(t *testing.T) *watchmanStartEnv {
	t.Helper()
	w := newWatchmanSessionEnv(t)
	e := &watchmanStartEnv{watchmanEnv: w, echoes: &lineEchoes{},
		port: &rowPort{linePort: &linePort{fakePort: w.env.port}, db: w.db, folder: w.repo}}
	e.h.d.Sessions, e.h.d.LateEcho = e.port, e.echoes.add
	e.h.d.NudgeSlices = func(kinds []string) { e.nudged = append(e.nudged, kinds...) }
	e.h.StartRunning()
	e.setDevice(1, 1, 1, 1)
	return e
}

// setDevice sets what the start reads of the phone: the owner's start grant,
// the phone's own toggle, typing and permissions.
func (e *watchmanStartEnv) setDevice(granted, allowed, typing, permissions int) {
	e.t.Helper()
	if err := e.store.WithTx(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.Exec(`UPDATE devices SET start_sessions_granted = ?, start_sessions_allowed = ?, typing_allowed = ?, permissions_allowed = ?`,
			granted, allowed, typing, permissions)
		return err
	}); err != nil {
		e.t.Fatal(err)
	}
}

// startOf is a start's params, with the choices a new hand-over needs.
func (e *watchmanStartEnv) startOf(brief string, revision int) map[string]any {
	p := goalOf(0, revision)
	delete(p, "target_id")
	p["workbench_id"], p["brief"] = e.wb, brief
	return p
}

// run sends kind and returns its last answer, with the held one before it.
func (e *watchmanStartEnv) run(kind string, target *int64, params map[string]any) (held, final actions.Outcome) {
	e.t.Helper()
	r := e.request(kind, target, params)
	out := e.h.watchmanKinds()[kind](context.Background(), r)
	if out.Status != wire.StatusHeld {
		return actions.Outcome{}, out
	}
	e.h.d.Running.Wait()
	got := e.echoes.of(r)
	if len(got) != 1 {
		e.t.Fatalf("late echoes %+v, want one", got)
	}
	return out, got[0]
}

func (e *watchmanStartEnv) start(target *int64, params map[string]any) (held, final actions.Outcome) {
	e.t.Helper()
	return e.run("watchman_start", target, params)
}

// rows counts what a start may write.
func (e *watchmanStartEnv) rows() map[string]int {
	e.t.Helper()
	n := map[string]int{}
	for _, table := range []string{"watchman_arming", "watchman_goals", "watchman_criteria", "watchman_workbenches",
		"watchman_project_settings", "watchman_instructions", "targets", "terminal_sessions"} {
		n[table] = e.count(`SELECT COUNT(*) FROM ` + table)
	}
	n["revisions"] = e.count(`SELECT COALESCE(SUM(revision), 0) FROM watchman_goals`)
	return n
}

// kept: out names the started session, which stays and is not armed.
func (e *watchmanStartEnv) kept(out actions.Outcome) int64 {
	e.t.Helper()
	if len(e.port.ids) != 1 || out.Result["session_id"] != e.port.ids[0] {
		e.t.Fatalf("outcome %+v, want the session %v", out, e.port.ids)
	}
	if n := e.count(`SELECT COUNT(*) FROM watchman_arming WHERE scope = 'session' AND ref_id = ?`, e.port.ids[0]); n != 0 {
		e.t.Fatal("the session is armed")
	}
	return e.port.ids[0]
}

// goal gives target a goal at revision 1 (a hand-over's settings included).
func (e *watchmanStartEnv) goal(target int64) {
	e.t.Helper()
	if _, err := watchmangoal.Set(context.Background(), e.db, watchmangoal.SetRequest{TargetID: target, Goal: "Ship it",
		Criteria: []string{"Tests pass"}, By: originPhone}); err != nil {
		e.t.Fatal(err)
	}
}

func (e *watchmanStartEnv) storeUpload() string {
	e.t.Helper()
	e.h.d.UploadsDir = resolveDir(e.t)
	if err := e.store.WithTx(context.Background(), func(tx *sql.Tx) error {
		return state.MarkDone(tx, actions.WorkbenchUploadPrefix+wbUploadID, wire.StatusApplied, appliedUpload(e.device), nil, time.Unix(0, 0))
	}); err != nil {
		e.t.Fatal(err)
	}
	return e.h.d.UploadsDir + "/" + wbUploadID + ".jpg"
}

// Its phone waits for the hand-over, which needs the run: the start is never
// early, whatever the params say.
func TestWatchmanStartNeverAsksForAnEarlyStart(t *testing.T) {
	e := newWatchmanStartEnv(t)
	_, out := e.start(nil, early(e.startOf("Fix the login", 0)))
	wantOutcome(t, out, wire.StatusApplied, "")
	wantEarly(t, e.port.startCalls(), false)
}

func TestWatchmanStart_HandsOverTheNewSession(t *testing.T) {
	for _, name := range []string{"without a target", "with a target", "with a stored goal", "with images only"} {
		t.Run(name, func(t *testing.T) {
			e := newWatchmanStartEnv(t)
			var target *int64
			params, want := e.startOf("  Fix the login ", 0), StartRequest{Workbench: e.wb, Brief: "Fix the login"}
			switch name {
			case "with a target", "with a stored goal":
				id := e.boardTarget(e.wb)
				target, want.Target = &id, &id
				if name == "with a stored goal" {
					e.goal(id)
					params["revision"] = 1
				}
			case "with images only":
				want.Images, want.Brief = []string{e.storeUpload()}, ""
				params["upload_ids"] = []string{wbUploadID}
				delete(params, "brief")
			}

			held, out := e.start(target, params)

			wantOutcome(t, out, wire.StatusApplied, "")
			sid, targetID := e.port.ids[0], out.Result["target_id"]
			if held.Status != wire.StatusHeld || !maps.Equal(held.Result, map[string]any{"session_id": sid}) {
				t.Fatalf("held %+v", held)
			}
			if !maps.Equal(out.Result, map[string]any{"session_id": sid, "target_id": targetID}) || (target != nil && targetID != *target) {
				t.Fatalf("result %v", out.Result)
			}
			got := e.port.startCalls()
			if len(got) != 1 || got[0].Workbench != want.Workbench || got[0].Brief != want.Brief || got[0].PlanFirst || got[0].OpenExisting || !got[0].ForWatchman ||
				!slices.Equal(got[0].Images, want.Images) || (got[0].Target == nil) != (want.Target == nil) {
				t.Fatalf("starts %+v, want %+v", got, want)
			}
			if by := e.scalar(`SELECT armed_by FROM watchman_arming WHERE scope = 'session' AND ref_id = ?`, sid); by != "phone" {
				t.Fatalf("armed_by %q", by)
			}
			if by := e.scalar(`SELECT updated_by FROM watchman_goals WHERE target_id = ?`, targetID); by != originPhone {
				t.Fatalf("updated_by %q", by)
			}
			if bound := e.count(`SELECT target_id FROM terminal_sessions WHERE id = ?`, sid); int64(bound) != targetID {
				t.Fatalf("the session is on target %d", bound)
			}
			if e.learns != 1 {
				t.Fatalf("learner woken %d times", e.learns)
			}
		})
	}
}

// Every refusal known before the launch starts nothing and writes nothing,
// and names no session.
func TestWatchmanStart_RefusalsStartNothing(t *testing.T) {
	type call struct {
		target *int64
		params map[string]any
	}
	set := func(k string, v any) func(*watchmanStartEnv, *call) {
		return func(_ *watchmanStartEnv, c *call) { c.params[k] = v }
	}
	drop := func(k string) func(*watchmanStartEnv, *call) {
		return func(_ *watchmanStartEnv, c *call) { delete(c.params, k) }
	}
	grants := func(granted, allowed, typing, permissions int) func(*watchmanStartEnv, *call) {
		return func(e *watchmanStartEnv, _ *call) { e.setDevice(granted, allowed, typing, permissions) }
	}
	onTarget := func(prepare func(e *watchmanStartEnv, id int64, c *call)) func(*watchmanStartEnv, *call) {
		return func(e *watchmanStartEnv, c *call) {
			id := e.boardTarget(e.wb)
			e.goal(id)
			c.target, c.params["revision"] = &id, 1
			prepare(e, id, c)
		}
	}
	missing := int64(9999)
	for name, c := range map[string]struct {
		prepare      func(*watchmanStartEnv, *call)
		reason, code string
	}{
		"no Watchman":      {func(e *watchmanStartEnv, _ *call) { e.h.d.Watchman = nil }, reasonNotSupported, ""},
		"no permissions":   {grants(1, 1, 1, 0), reasonNotPermitted, ""},
		"no start grant":   {grants(0, 1, 1, 1), reasonDeviceNotAllowed, ""},
		"start toggle off": {grants(1, 0, 1, 1), reasonDeviceNotAllowed, ""},
		"no typing":        {grants(1, 1, 0, 1), reasonDeviceNotAllowed, ""},
		"no workbench":     {set("workbench_id", 9999), reasonNotFound, ""},
		"no target":        {func(_ *watchmanStartEnv, c *call) { c.target = &missing }, reasonNotFound, ""},
		"another board": {onTarget(func(e *watchmanStartEnv, id int64, c *call) {
			e.exec(`UPDATE targets SET project_id = NULL WHERE id = ?`, id)
		}), reasonNotOnBoard, ""},
		"bad entity":       {func(_ *watchmanStartEnv, c *call) { zero := int64(0); c.target = &zero }, reasonInvalidParams, ""},
		"no workbench_id":  {drop("workbench_id"), reasonInvalidParams, ""},
		"no revision":      {drop("revision"), reasonInvalidParams, ""},
		"blank brief":      {set("brief", " \n "), reasonInvalidParams, ""},
		"no brief":         {drop("brief"), reasonInvalidParams, ""},
		"brief is no text": {set("brief", 7), reasonInvalidParams, ""},
		"bad upload_ids":   {set("upload_ids", "x"), reasonInvalidParams, ""},
		"upload not here": {func(e *watchmanStartEnv, c *call) {
			e.h.d.UploadsDir = resolveDir(t)
			c.params["upload_ids"] = []string{wbUploadID}
		}, reasonUploadPending, ""},
		"empty goal":       {set("goal", " "), reasonInvalidParams, ""},
		"no criteria":      {set("criteria", []string{}), reasonInvalidParams, ""},
		"bad auto_merge":   {set("auto_merge", "sometimes"), reasonInvalidParams, ""},
		"negative draft":   {set("drafted_from", -1), reasonInvalidParams, ""},
		"stale, no target": {set("revision", 3), reasonConflict, "stale"},
		"stale, target":    {onTarget(func(e *watchmanStartEnv, id int64, c *call) { e.exec(`UPDATE watchman_goals SET revision = 2`) }), reasonConflict, "stale"},
		"merge unset":      {drop("auto_merge"), reasonConflict, "merge_unset"},
		"reviews unset":    {drop("reviews"), reasonConflict, "reviews_unset"},
		"reviews changed": {func(e *watchmanStartEnv, _ *call) {
			if _, err := db.SetWatchmanProjectSetting(e.db, e.wb, "review_plan", "me", time.Now()); err != nil {
				t.Fatal(err)
			}
		}, reasonConflict, "reviews_changed"},
		"goal reached": {onTarget(func(e *watchmanStartEnv, id int64, c *call) {
			e.exec(`UPDATE watchman_criteria SET verdict = 'met' WHERE target_id = ?`, id)
		}), reasonConflict, "goal_reached"},
		"watchman working": {onTarget(func(e *watchmanStartEnv, id int64, c *call) {
			e.exec(`UPDATE terminal_sessions SET target_id = ? WHERE id = ?`, id, e.sid)
			wantOutcome(t, e.act("watchman_hand_over", e.sid, goalOf(id, 1)), wire.StatusApplied, "")
			c.params["revision"] = 2 // the hand-over saved the goal again
		}), reasonConflict, "watchman_working"},
	} {
		t.Run(name, func(t *testing.T) {
			e := newWatchmanStartEnv(t)
			in := call{params: e.startOf("Fix the login", 0)}
			c.prepare(e, &in)
			before, nudges := e.rows(), e.nudges

			_, out := e.start(in.target, in.params)

			wantOutcome(t, out, wire.StatusFailed, c.reason)
			if c.code != "" {
				wantCode(t, out, c.code)
			}
			if _, has := out.Result["session_id"]; has || out.Message == "" {
				t.Fatalf("outcome %+v", out)
			}
			if n := len(e.port.startCalls()); n != 0 {
				t.Fatalf("%d starts", n)
			}
			if after := e.rows(); !maps.Equal(before, after) || e.nudges != nudges || len(e.nudged) != 0 {
				t.Fatalf("wrote something: %v, was %v; nudged %v", after, before, e.nudged)
			}
		})
	}
}

func TestWatchmanStart_LaunchFailureArmsNothing(t *testing.T) {
	for name, c := range map[string]struct {
		err    error
		reason string
	}{
		"agent missing":   {&AgentNotFoundError{Agent: "claude"}, "claude_not_found"},
		"already started": {ErrStartInProgress, reasonConflict},
		"agent Watchman cannot take": {&workbenchfolders.Refusal{Code: workbenchfolders.CodeAgentUnguarded, Agent: "newagent",
			Detail: "Watchman can't start sessions of New"}, reasonNotSupported},
		"an old terminal host": {&workbenchfolders.Refusal{Code: workbenchfolders.CodeHostOutdated, Agent: "opencode",
			Detail: "Restart Watchtower's terminal host, then start the session."}, reasonConflict},
		"other": {errors.New("host: secret text"), reasonWriteFailed},
	} {
		t.Run(name, func(t *testing.T) {
			e := newWatchmanStartEnv(t)
			e.port.startErr = c.err

			_, out := e.start(nil, e.startOf("Fix the login", 0))

			wantOutcome(t, out, wire.StatusFailed, c.reason)
			var refusal *workbenchfolders.Refusal
			if errors.As(c.err, &refusal) && out.Message != refusal.Detail {
				t.Fatalf("message %q", out.Message)
			}
			if out.Result["session_id"] != nil || strings.Contains(out.Message, "secret") || len(e.nudged) != 0 {
				t.Fatalf("outcome %+v, nudged %v", out, e.nudged)
			}
			e.wantNothingWritten()
		})
	}
}

// afterLaunch runs f once, after the launch, right before the hand-over's
// write.
func (e *watchmanStartEnv) afterLaunch(f func(sid int64)) {
	e.h.d.Watchman.prepared = func() {
		e.h.d.Watchman.prepared = nil
		f(e.port.ids[0])
	}
}

// The goal changes between the check and the write: the session runs on
// without Watchman, and the answer names it.
func TestWatchmanStart_HandOverConflictKeepsTheSession(t *testing.T) {
	e := newWatchmanStartEnv(t)
	target := e.boardTarget(e.wb)
	e.goal(target)
	e.afterLaunch(func(int64) { e.exec(`UPDATE watchman_goals SET revision = 2 WHERE target_id = ?`, target) })

	held, out := e.start(&target, e.startOf("", 1))

	wantCode(t, out, "stale")
	if sid := e.kept(out); held.Result["session_id"] != sid {
		t.Fatalf("held %+v", held)
	}
}

// pluginStart makes e start OpenCode, whose hooks run in a plugin of ours, and
// runs then beside the hand-over once the session's row is there.
func (e *watchmanStartEnv) pluginStart(wait time.Duration, then func(sid int64)) {
	e.t.Helper()
	e.port.kind = "opencode"
	e.h.d.Watchman.pluginWait = wait
	e.port.started = func(sid int64) {
		done := make(chan struct{})
		e.t.Cleanup(func() { <-done })
		go func() {
			defer close(done)
			then(sid)
		}()
	}
}

// set changes the started session's row from beside the action.
func (e *watchmanStartEnv) set(sid int64, assign string) {
	res, err := e.db.Exec(`UPDATE terminal_sessions SET `+assign+` WHERE id = ?`, sid)
	if err != nil {
		e.t.Error(err)
		return
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		e.t.Errorf("%d rows changed, %v", n, err)
	}
}

const (
	runMarked      = `agent_turns = json_object('since', '2026-12-27T00:00:00.000Z')`
	pluginReported = `hook_plugin_at = '2026-12-27T00:00:01.000Z'`
)

// The plugin reports some seconds after the launch, and a setup command before
// the agent may take longer than the wait: only the run's mark starts it.
func TestWatchmanStart_WaitsForThePlugin(t *testing.T) {
	e := newWatchmanStartEnv(t)
	e.pluginStart(20*time.Millisecond, func(sid int64) {
		time.Sleep(300 * time.Millisecond) // the setup, longer than the wait
		e.set(sid, runMarked+`, `+pluginReported)
	})

	_, out := e.start(nil, e.startOf("Fix the login", 0))

	wantOutcome(t, out, wire.StatusApplied, "")
	if n := e.count(`SELECT COUNT(*) FROM watchman_arming WHERE scope = 'session' AND ref_id = ?`, e.port.ids[0]); n != 1 {
		t.Fatalf("%d armings, want the session's", n)
	}
}

// A plugin that never reports in its run: the session runs on without
// Watchman, and the answer names both.
func TestWatchmanStart_SilentPluginArmsNothing(t *testing.T) {
	e := newWatchmanStartEnv(t)
	e.pluginStart(20*time.Millisecond, func(sid int64) { e.set(sid, runMarked) })

	_, out := e.start(nil, e.startOf("Fix the login", 0))

	wantCode(t, out, "not_agent")
	if !strings.HasPrefix(out.Message, "OpenCode can't enforce Watchman's limits") {
		t.Fatalf("message %q", out.Message)
	}
	e.kept(out)
}

// What ends the wait for the plugin before its time.
func TestWatchmanStart_PluginWaitEndsEarly(t *testing.T) {
	t.Run("the run ended", func(t *testing.T) {
		e := newWatchmanStartEnv(t)
		e.pluginStart(time.Hour, func(sid int64) { e.port.end(sid) })
		_, out := e.start(nil, e.startOf("Fix the login", 0))
		wantOutcome(t, out, wire.StatusFailed, reasonSessionNotRunning)
		e.kept(out)
	})
	t.Run("taken back", func(t *testing.T) {
		e := newWatchmanStartEnv(t)
		e.pluginStart(time.Hour, func(int64) {})
		// It runs right after the start read the Take backs so far.
		e.h.d.NudgeSlices = func([]string) { e.h.d.Running.takeBacks.add(e.port.ids[0]) }
		_, out := e.start(nil, e.startOf("Fix the login", 0))
		wantCode(t, out, "taken_back")
		e.kept(out)
	})
	t.Run("deleted", func(t *testing.T) {
		e := newWatchmanStartEnv(t)
		e.pluginStart(time.Hour, func(sid int64) {
			if _, err := e.db.Exec(`DELETE FROM terminal_sessions WHERE id = ?`, sid); err != nil {
				t.Error(err)
			}
		})
		_, out := e.start(nil, e.startOf("Fix the login", 0))
		if out.Status != wire.StatusFailed {
			t.Fatalf("outcome %+v", out)
		}
		e.kept(out)
	})
}

func TestWatchmanStart_GrantRemovedAfterLaunch(t *testing.T) {
	e := newWatchmanStartEnv(t)
	e.afterLaunch(func(int64) { e.setDevice(1, 1, 1, 0) })
	_, out := e.start(nil, e.startOf("Fix the login", 0))
	wantOutcome(t, out, wire.StatusFailed, reasonNotPermitted)
	e.kept(out)
}

func TestWatchmanStart_TakenBackAfterLaunch(t *testing.T) {
	e := newWatchmanStartEnv(t)
	e.afterLaunch(func(sid int64) {
		wantOutcome(t, e.act("watchman_take_back", sid, nil), wire.StatusApplied, "")
	})
	_, out := e.start(nil, e.startOf("Fix the login", 0))
	wantCode(t, out, "taken_back")
	e.kept(out)
}

func TestWatchmanStart_SessionGoneBeforeHandOver(t *testing.T) {
	t.Run("ended", func(t *testing.T) {
		e := newWatchmanStartEnv(t)
		e.afterLaunch(func(sid int64) {
			e.exec(`UPDATE terminal_sessions SET finished_at = '2026-10-02T00:00:00Z' WHERE id = ?`, sid)
		})
		_, out := e.start(nil, e.startOf("Fix the login", 0))
		wantCode(t, out, "finished")
		e.kept(out)
	})
	t.Run("closed", func(t *testing.T) {
		e := newWatchmanStartEnv(t)
		e.afterLaunch(func(sid int64) { e.exec(`DELETE FROM terminal_sessions WHERE id = ?`, sid) })
		_, out := e.start(nil, e.startOf("Fix the login", 0))
		wantOutcome(t, out, wire.StatusFailed, reasonNotFound)
		wantMessage(t, out, sessionGoneMessage)
		e.kept(out)
	})
}

func TestWatchmanStart_HandOverWriteFails(t *testing.T) {
	e := newWatchmanStartEnv(t)
	e.exec(`CREATE TRIGGER no_arming BEFORE INSERT ON watchman_arming BEGIN SELECT RAISE(ABORT, 'secret text'); END`)
	_, out := e.start(nil, e.startOf("Fix the login", 0))
	wantOutcome(t, out, wire.StatusFailed, reasonWriteFailed)
	if strings.Contains(out.Message, "secret") {
		t.Fatalf("message %q", out.Message)
	}
	e.kept(out)
	if n := e.count(`SELECT COUNT(*) FROM targets`); n != 0 {
		t.Fatalf("%d targets left by the failed write", n)
	}
}

// A launch past the deadline: held without a session, then one echo with the
// real end, applied or failed.
func TestWatchmanStart_LateOutcomeEchoes(t *testing.T) {
	for name, startErr := range map[string]error{"started": nil, "refused": ErrStartInProgress} {
		t.Run(name, func(t *testing.T) {
			e := newWatchmanStartEnv(t)
			e.port.startErr = startErr
			release := e.port.blockStarts()
			e.h.d.Timeout = time.Nanosecond
			r := e.request("watchman_start", nil, e.startOf("Fix the login", 0))

			out := e.h.watchmanKinds()["watchman_start"](context.Background(), r)
			wantOutcome(t, out, wire.StatusHeld, "")
			if len(out.Result) != 0 {
				t.Fatalf("held %+v before the launch", out)
			}
			close(release)
			e.h.d.Running.Wait()

			got := e.echoes.of(r)
			if len(got) != 1 {
				t.Fatalf("late echoes %+v", got)
			}
			if startErr != nil {
				wantOutcome(t, got[0], wire.StatusFailed, reasonConflict)
				if got[0].Result["session_id"] != nil {
					t.Fatalf("outcome %+v", got[0])
				}
				return
			}
			wantOutcome(t, got[0], wire.StatusApplied, "")
			if got[0].Result["session_id"] != e.port.ids[0] || e.armings() != 1 {
				t.Fatalf("outcome %+v, %d armings", got[0], e.armings())
			}
		})
	}
}

// watchmanStart gives the relay world a hub with Watchman and a port that
// makes the session's row, and queues a start.
func (rw *relayWorld) watchmanStart() (port *rowPort, a wire.ActionRequest) {
	rw.t.Helper()
	port = &rowPort{linePort: rw.le.lp, db: rw.le.db, folder: rw.t.TempDir()}
	rw.h.d.Sessions, rw.h.d.Watchman = port, &WatchmanDeps{Workspace: rw.t.TempDir()}
	if err := rw.le.store.WithTx(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.Exec(`UPDATE devices SET start_sessions_allowed = 1, start_sessions_granted = 1, permissions_allowed = 1`)
		return err
	}); err != nil {
		rw.t.Fatal(err)
	}
	a = rw.phone.NewAction("watchman_start")
	params := goalOf(0, 0)
	params["workbench_id"], params["brief"] = rw.le.wb, "Fix the login"
	for k, v := range params {
		b, err := json.Marshal(v)
		if err != nil {
			rw.t.Fatal(err)
		}
		a.Params[k] = b
	}
	return port, a
}

func TestWatchmanStart_ExpiredStartsNothing(t *testing.T) {
	rw := newRelayWorld(t)
	port, a := rw.watchmanStart()
	a.CreatedAt = wire.Time{Time: rw.le.clock.Now().Add(-actions.SessionRequestMaxAge - time.Minute)}
	seq := rw.send(a)

	rw.settle()

	if e := rw.phone.Echoes[seq]; e.Status != wire.StatusExpired {
		t.Fatalf("echo %+v", e)
	}
	if n := len(port.startCalls()); n != 0 {
		t.Fatalf("%d starts", n)
	}
}

// Through the relay: the phone reads held with the session's id while the
// hand-over is still being written, then applied in the same record.
func TestWatchmanStart_HeldCarriesTheSession(t *testing.T) {
	rw := newRelayWorld(t)
	port, a := rw.watchmanStart()
	release := make(chan struct{})
	rw.h.d.Watchman.prepared = func() { <-release }
	seq := rw.send(a)

	rw.settle()
	e := rw.phone.Echoes[seq]
	if e.Status != wire.StatusHeld || string(e.Result["session_id"]) != strconv.FormatInt(port.ids[0], 10) {
		t.Fatalf("first echo %+v", e)
	}
	close(release)
	rw.h.d.Running.Wait()
	rw.settle()

	if e = rw.phone.Echoes[seq]; e.Status != wire.StatusApplied || len(e.Result["target_id"]) == 0 ||
		string(e.Result["session_id"]) != strconv.FormatInt(port.ids[0], 10) {
		t.Fatalf("last echo %+v", e)
	}
	if n := rw.nudges(); !slices.Contains(n, "watchman_session") {
		t.Fatalf("nudged %v", n)
	}
}

// Two starts on one target: the second is refused while the first launches
// (the port's lock) and once Watchman has the target (the check).
func TestWatchmanStart_OneStartPerTarget(t *testing.T) {
	e := newWatchmanStartEnv(t)
	target := e.boardTarget(e.wb)
	_, out := e.start(&target, e.startOf("", 0))
	wantOutcome(t, out, wire.StatusApplied, "")

	_, out = e.start(&target, e.startOf("", 1))
	wantCode(t, out, "watchman_working")

	other := e.boardTarget(e.wb)
	params := e.startOf("", 0)
	delete(params, "auto_merge") // the project has them by now
	delete(params, "reviews")
	e.port.startErr = ErrStartInProgress
	_, out = e.start(&other, params)
	wantOutcome(t, out, wire.StatusFailed, reasonConflict)
	if len(e.port.ids) != 1 || e.armings() != 1 {
		t.Fatalf("sessions %v, %d armings", e.port.ids, e.armings())
	}
}

// The session's slices go out at the launch, whatever the hand-over answers:
// only an applied echo nudges by itself.
func TestWatchmanStart_FailedHandOverStillRefreshesSessions(t *testing.T) {
	e := newWatchmanStartEnv(t)
	atWrite := 0
	e.afterLaunch(func(int64) { atWrite = len(e.nudged); e.setDevice(1, 1, 1, 0) })
	_, out := e.start(nil, e.startOf("Fix the login", 0))
	wantOutcome(t, out, wire.StatusFailed, reasonNotPermitted)
	want := nudgeNames("watchman_start")
	if !slices.Equal(e.nudged, want) || !slices.Contains(want, "terminal_session") || atWrite != len(want) {
		t.Fatalf("nudged %v (%d before the write), want %v", e.nudged, atWrite, want)
	}
}

func TestWatchmanStart_NamesTheUntargetedSession(t *testing.T) {
	named := map[int64]string{}
	e := newWatchmanStartEnv(t)
	e.h.d.NameSession = func(id int64, brief string) { named[id] = brief }
	e.storeUpload()
	target := e.boardTarget(e.wb)
	images := e.startOf("", 0)
	images["upload_ids"] = []string{wbUploadID}

	_, out := e.start(nil, e.startOf(" Fix the login ", 0))
	wantOutcome(t, out, wire.StatusApplied, "")
	for _, c := range []struct {
		target *int64
		params map[string]any
	}{{&target, e.startOf("Fix the login", 0)}, {nil, images}} {
		delete(c.params, "auto_merge")
		delete(c.params, "reviews")
		_, out := e.start(c.target, c.params)
		wantOutcome(t, out, wire.StatusApplied, "")
	}
	if !maps.Equal(named, map[int64]string{e.port.ids[0]: "Fix the login"}) {
		t.Fatalf("named %v", named)
	}
}

func TestWatchmanStart_BriefCountsCharacters(t *testing.T) {
	const family = "👨‍👩‍👧‍👦" // one character, seven code points
	for _, onTarget := range []bool{false, true} {
		e := newWatchmanStartEnv(t)
		var target *int64
		if onTarget {
			id := e.boardTarget(e.wb)
			target = &id
		}
		_, out := e.start(target, e.startOf(strings.Repeat(family, StartBriefLimit+1), 0))
		wantOutcome(t, out, wire.StatusFailed, reasonInvalidParams)
		if len(e.port.startCalls()) != 0 {
			t.Fatal("started")
		}
		_, out = e.start(target, e.startOf(strings.Repeat(family, StartBriefLimit), 0))
		wantOutcome(t, out, wire.StatusApplied, "")
	}
}

// The draft before a session exists: from the typed text or the target's,
// the target's stored goal without a model call, and a reached goal only
// after the owner's tap.
func TestWatchmanStartDraft_Answers(t *testing.T) {
	e := newWatchmanStartEnv(t)
	calls := 0
	e.h.d.Watchman.DraftFrom = func(context.Context, watchmangoal.DraftSource) (string, []string, error) {
		calls++
		return "Drafted", []string{"It works"}, nil
	}
	target := e.boardTarget(e.wb)
	draft := func(target *int64, params map[string]any, wantCalls int, want string) {
		t.Helper()
		calls = 0
		before := e.rows()
		params["workbench_id"] = e.wb
		_, out := e.run("watchman_start_draft", target, params)
		wantOutcome(t, out, wire.StatusApplied, "")
		got, err := json.Marshal(out.Result)
		if err != nil || string(got) != want || calls != wantCalls || !maps.Equal(before, e.rows()) {
			t.Fatalf("result %s, want %s; %d calls, want %d", got, want, calls, wantCalls)
		}
	}
	const drafted = `{"clipped":false,"criteria":["It works"],"goal":"Drafted","reached":false,"revision":0,"stored":false}`
	draft(nil, map[string]any{"text": "Fix the login"}, 1, drafted)
	draft(&target, map[string]any{}, 1, drafted)
	e.goal(target)
	draft(&target, map[string]any{"redraft": true}, 0,
		`{"clipped":false,"criteria":["Tests pass"],"goal":"Ship it","reached":false,"revision":1,"stored":true}`)
	e.exec(`UPDATE watchman_goals SET reached_at = '2026-12-10T08:00:00Z' WHERE target_id = ?`, target)
	draft(&target, map[string]any{}, 0, `{"reached":true,"revision":1}`)
	draft(&target, map[string]any{"redraft": true}, 1, strings.Replace(drafted, `"revision":0`, `"revision":1`, 1))
}

func TestWatchmanStartDraft_Failures(t *testing.T) {
	var fail error
	calls := 0
	e := newWatchmanStartEnv(t)
	model := func(context.Context, watchmangoal.DraftSource) (string, []string, error) {
		calls++
		return "", nil, fail
	}
	e.h.d.Watchman.DraftFrom = model
	text := func() map[string]any { return map[string]any{"workbench_id": e.wb, "text": "Fix the login"} }

	for name, err := range map[string]error{"model error": errors.New("provider: secret text"), "timeout": context.DeadlineExceeded,
		"unusable reply": watchmangoal.ErrNoDraft, "AI off": aiconsent.ErrPaused} {
		fail = err
		_, out := e.run("watchman_start_draft", nil, text())
		if out.Reason != reasonWriteFailed || out.Message != watchmanDraftFailedMsg {
			t.Fatalf("%s: %+v", name, out)
		}
	}
	if calls != 4 {
		t.Fatalf("%d model calls, want 4", calls)
	}

	calls = 0
	missing, off := int64(9999), e.boardTarget(e.wb)
	e.exec(`UPDATE targets SET project_id = NULL WHERE id = ?`, off)
	with := func(k string, v any) map[string]any { p := text(); p[k] = v; return p }
	for name, c := range map[string]struct {
		target *int64
		params map[string]any
		reason string
	}{
		"no workbench":  {nil, with("workbench_id", 9999), reasonNotFound},
		"no target":     {&missing, text(), reasonNotFound},
		"another board": {&off, text(), reasonNotOnBoard},
		"blank text":    {nil, with("text", "  "), reasonInvalidParams},
		"text too long": {nil, with("text", strings.Repeat("é", StartBriefLimit+1)), reasonInvalidParams},
		"bad redraft":   {nil, with("redraft", "yes"), reasonInvalidParams},
	} {
		_, out := e.run("watchman_start_draft", c.target, c.params)
		if out.Reason != c.reason || out.Message == "" {
			t.Fatalf("%s: %+v", name, out)
		}
	}
	for _, g := range [][4]int{{0, 1, 1, 1}, {1, 0, 1, 1}, {1, 1, 0, 1}, {1, 1, 1, 0}} {
		e.setDevice(g[0], g[1], g[2], g[3])
		_, out := e.run("watchman_start_draft", nil, text())
		if want := map[bool]string{true: reasonNotPermitted, false: reasonDeviceNotAllowed}[g[3] == 0]; out.Reason != want {
			t.Fatalf("grants %v: %+v", g, out)
		}
	}
	e.h.d.Watchman.DraftFrom = nil
	_, out := e.run("watchman_start_draft", nil, text())
	wantOutcome(t, out, wire.StatusFailed, reasonNotSupported)
	if calls != 0 {
		t.Fatalf("the model was asked %d times", calls)
	}
}

// A draft replayed after a stop runs again, and neither run writes.
func TestWatchmanStartDraft_ReplayRunsAgain(t *testing.T) {
	e := newWatchmanStartEnv(t)
	calls := 0
	e.h.d.Watchman.DraftFrom = func(context.Context, watchmangoal.DraftSource) (string, []string, error) {
		calls++
		return "Drafted", []string{"It works"}, nil
	}
	r := e.request("watchman_start_draft", nil, map[string]any{"workbench_id": e.wb, "text": "Fix the login"})
	for range 2 {
		wantOutcome(t, e.h.watchmanKinds()["watchman_start_draft"](context.Background(), r), wire.StatusApplied, "")
	}
	if calls != 2 {
		t.Fatalf("%d runs, want 2", calls)
	}
	e.wantNothingWritten()
}
