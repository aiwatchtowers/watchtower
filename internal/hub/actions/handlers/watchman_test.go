package handlers

import (
	"context"
	"database/sql"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"watchtower/internal/db"
	"watchtower/internal/harness/opencode/opencodetest"
	"watchtower/internal/hub/actions"
	"watchtower/internal/hub/state"
	"watchtower/internal/hub/wire"
	"watchtower/internal/watchmanact"
	"watchtower/internal/watchmangoal"
)

// watchmanEnv is the env with a claude session in a real git worktree and
// the hand-over wired to the real arming effects.
type watchmanEnv struct {
	*env
	repo, workspace string
	wb, sid         int64
	nudges, learns  int
}

func newWatchmanSessionEnv(t *testing.T) *watchmanEnv {
	t.Helper()
	root := t.TempDir()
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(root, "gitconfig"))
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	e := &watchmanEnv{env: newEnv(t), repo: filepath.Join(root, "work"), workspace: filepath.Join(root, "ws")}
	if err := os.MkdirAll(e.workspace, 0o755); err != nil {
		t.Fatal(err)
	}
	e.git(root, "init", "-q", "-b", "main", e.repo)
	e.git(e.repo, "-c", "user.name=Acme", "-c", "user.email=dev@example.com", "commit", "-q", "--allow-empty", "-m", "init")
	e.h.d.Watchman = &WatchmanDeps{Workspace: e.workspace, Nudge: func() { e.nudges++ }, WakeLearner: func() { e.learns++ }}
	var err error
	if e.wb, err = e.db.CreateWorkbench("acme", e.repo); err != nil {
		t.Fatal(err)
	}
	e.sid = e.agentSession()
	e.grant(true, true)
	return e
}

func (e *watchmanEnv) git(dir string, args ...string) string {
	e.t.Helper()
	out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput()
	if err != nil {
		e.t.Fatalf("git %v: %v: %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func (e *watchmanEnv) agentSession() int64 {
	e.t.Helper()
	res, err := e.db.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path, agent_session_id)
		VALUES (?, 'claude', 'acme', ?, 'sid-acme')`, e.wb, e.repo)
	if err != nil {
		e.t.Fatal(err)
	}
	id, _ := res.LastInsertId()
	return id
}

// grant links the phone with the two grants the watchman kinds read.
func (e *watchmanEnv) grant(typing, permissions bool) {
	e.t.Helper()
	err := e.store.WithTx(context.Background(), func(tx *sql.Tx) error {
		return state.LinkDevice(tx, state.Device{ID: e.device.String(), Name: "phone", Scope: "private", LinkedAt: time.Now(),
			TypingAllowed: typing, PermissionsAllowed: permissions})
	})
	if err != nil {
		e.t.Fatal(err)
	}
}

func (e *watchmanEnv) act(kind string, entity int64, params map[string]any) actions.Outcome {
	e.t.Helper()
	return e.h.watchmanKinds()[kind](context.Background(), e.request(kind, &entity, params))
}

// goalOf is a hand-over's params, with who merges and the review choices a
// new one needs.
func goalOf(target int64, revision int) map[string]any {
	return map[string]any{"target_id": target, "goal": "Ship it", "criteria": []string{"Tests pass"}, "revision": revision,
		"auto_merge": "all", "reviews": map[string]string{"design": "me", "spec": "me", "plan": "watchman"}}
}

// reviewRows is the env's stored review choices, "key=value" in key order.
func (e *watchmanEnv) reviewRows() string {
	e.t.Helper()
	return e.scalar(`SELECT COALESCE((SELECT group_concat(key || '=' || value, ' ') FROM
		(SELECT key, value FROM watchman_project_settings WHERE workbench_id = ? AND key LIKE 'review%' ORDER BY key)), '')`, e.wb)
}

// handOver hands the env's session over and returns its new target.
func (e *watchmanEnv) handOver() int64 {
	e.t.Helper()
	out := e.act("watchman_hand_over", e.sid, goalOf(0, 0))
	wantOutcome(e.t, out, wire.StatusApplied, "")
	if out.Result["warning"] != nil {
		e.t.Fatalf("warning %v", out.Result["warning"])
	}
	return out.Result["target_id"].(int64)
}

// takeBack takes the env's session back and returns the params of its undo.
func (e *watchmanEnv) takeBack() map[string]any {
	e.t.Helper()
	out := e.act("watchman_take_back", e.sid, nil)
	wantOutcome(e.t, out, wire.StatusApplied, "")
	if out.Result["taken_at"] == nil || out.Result["warning"] != nil {
		e.t.Fatalf("result %v", out.Result)
	}
	return map[string]any{"taken_at": out.Result["taken_at"]}
}

// hold sends kind with a deadline that passes while it is prepared, and
// returns once it is ready to write: finish lets it write and returns its
// late outcome.
func (e *watchmanEnv) hold(kind string, params map[string]any) (finish func() actions.Outcome) {
	e.t.Helper()
	echoes := &lineEchoes{}
	ready, release := make(chan struct{}), make(chan struct{})
	var held atomic.Bool
	e.h.d.Watchman.prepared = func() {
		if held.CompareAndSwap(false, true) { // only the held one waits
			close(ready)
			<-release
		}
	}
	timeout := e.h.d.Timeout
	e.h.d.LateEcho, e.h.d.Timeout = echoes.add, time.Nanosecond
	e.h.StartRunning()
	out := e.act(kind, e.sid, params)
	e.h.d.Timeout = timeout
	wantOutcome(e.t, out, wire.StatusHeld, "")
	<-ready
	return func() actions.Outcome {
		e.t.Helper()
		close(release)
		e.h.d.Running.Wait()
		if len(echoes.items) != 1 {
			e.t.Fatalf("%d late echoes", len(echoes.items))
		}
		return echoes.items[0].o
	}
}

func (e *watchmanEnv) armings() int { return e.count(`SELECT COUNT(*) FROM watchman_arming`) }

// wantNothingWritten: no goal, target, arming or turn-on, and no effect ran.
func (e *watchmanEnv) wantNothingWritten() {
	e.t.Helper()
	for _, table := range []string{"watchman_arming", "watchman_goals", "watchman_criteria", "watchman_workbenches",
		"watchman_project_settings", "watchman_instructions", "targets"} {
		if n := e.count(`SELECT COUNT(*) FROM ` + table); n != 0 {
			e.t.Fatalf("%d rows in %s", n, table)
		}
	}
	if _, err := os.Stat(watchmanact.SidecarPath(e.workspace)); !os.IsNotExist(err) || e.nudges+e.learns != 0 {
		e.t.Fatalf("effects ran: sidecar %v, nudges %d, learns %d", err, e.nudges, e.learns)
	}
}

func wantCode(t *testing.T, out actions.Outcome, code string) {
	t.Helper()
	wantOutcome(t, out, wire.StatusFailed, reasonConflict)
	if out.Result["code"] != code || out.Message == "" {
		t.Fatalf("outcome %+v, want code %s", out, code)
	}
}

func TestHubWatchmanHandOver_OriginPhone(t *testing.T) {
	e := newWatchmanSessionEnv(t)
	params := goalOf(0, 0)
	params["instruction"], params["auto_merge"] = "Be brief", "off"
	out := e.act("watchman_hand_over", e.sid, params)
	wantOutcome(t, out, wire.StatusApplied, "")
	target := out.Result["target_id"].(int64)
	if out.Result["target_created"] != true || out.Result["revision"] != 1 {
		t.Fatalf("result %v", out.Result)
	}
	if by := e.scalar(`SELECT armed_by FROM watchman_arming WHERE scope = 'session' AND ref_id = ?`, e.sid); by != "phone" {
		t.Fatalf("armed_by %q", by)
	}
	if by := e.scalar(`SELECT updated_by FROM watchman_goals WHERE target_id = ?`, target); by != "owner_phone" {
		t.Fatalf("updated_by %q", by)
	}
	if text := e.scalar(`SELECT text FROM watchman_instructions WHERE scope = 'session' AND ref_id = ?`, e.sid); text != "Be brief" {
		t.Fatalf("instruction %q", text)
	}
	s, err := db.WatchmanEffectiveSettings(e.db, e.wb)
	if err != nil || s.Values["auto_merge"].Value != "off" {
		t.Fatalf("auto_merge %+v, %v", s.Values["auto_merge"], err)
	}
	// The workbench's first hand-over turns Watchman on and wakes the learner.
	if e.count(`SELECT COUNT(*) FROM watchman_workbenches`) != 1 || e.learns != 1 {
		t.Fatalf("not turned on, learner woken %d times", e.learns)
	}
}

// The phone's new hand-over on a project that has not chosen who merges,
// without a choice of its own, is merge_unset and writes nothing; reported
// before the review choices.
func TestHubWatchmanHandOver_MergeUnset(t *testing.T) {
	for name, reviews := range map[string]any{"reviews sent": goalOf(0, 0)["reviews"], "reviews missing": nil} {
		t.Run(name, func(t *testing.T) {
			e := newWatchmanSessionEnv(t)
			params := goalOf(0, 0)
			delete(params, "auto_merge")
			if reviews == nil {
				delete(params, "reviews")
			}
			out := e.act("watchman_hand_over", e.sid, params)
			wantCode(t, out, "merge_unset")
			wantMessage(t, out, "Choose who merges first")
			e.wantNothingWritten()
		})
	}
	t.Run("the project's own choice", func(t *testing.T) {
		e := newWatchmanSessionEnv(t)
		if _, err := db.SetWatchmanProjectSetting(e.db, e.wb, "auto_merge", "off", time.Now()); err != nil {
			t.Fatal(err)
		}
		params := goalOf(0, 0)
		delete(params, "auto_merge")
		wantOutcome(t, e.act("watchman_hand_over", e.sid, params), wire.StatusApplied, "")
	})
}

// WATCHMAN-09 on the phone's path: a new hand-over needs the three choices,
// stored or sent, and never changes a stored one.
func TestHubWatchmanHandOver_Reviews(t *testing.T) {
	t.Run("sent and stored", func(t *testing.T) {
		e := newWatchmanSessionEnv(t)
		e.handOver()
		if got := e.reviewRows(); got != "review_design=me review_plan=watchman review_spec=me" {
			t.Fatalf("stored %q", got)
		}
		// All stored: the next hand-over sends none.
		for _, none := range []any{nil, map[string]string{}} {
			params := goalOf(0, 0)
			params["reviews"] = none
			wantOutcome(t, e.act("watchman_hand_over", e.agentSession(), params), wire.StatusApplied, "")
		}
	})
	t.Run("missing", func(t *testing.T) {
		for _, reviews := range []any{nil, map[string]string{"design": "me", "spec": "me"}} {
			e := newWatchmanSessionEnv(t)
			params := goalOf(0, 0)
			params["auto_merge"], params["reviews"] = "off", reviews
			if reviews == nil {
				delete(params, "reviews") // an app that does not know them
			}
			out := e.act("watchman_hand_over", e.sid, params)
			wantCode(t, out, "reviews_unset")
			wantMessage(t, out, "Choose who approves the design, the spec and the plan first")
			e.wantNothingWritten()
		}
	})
	t.Run("set elsewhere", func(t *testing.T) {
		e := newWatchmanSessionEnv(t)
		if _, err := db.SetWatchmanProjectSetting(e.db, e.wb, "review_plan", "me", time.Now()); err != nil {
			t.Fatal(err)
		}
		out := e.act("watchman_hand_over", e.sid, goalOf(0, 0))
		wantCode(t, out, "reviews_changed")
		wantMessage(t, out, "Who approves was set elsewhere. Check it, then hand over again")
		if got := e.reviewRows(); got != "review_plan=me" {
			t.Fatalf("stored %q", got)
		}
		if n := e.armings() + e.count(`SELECT COUNT(*) FROM targets`) + e.count(`SELECT COUNT(*) FROM watchman_goals`) +
			e.count(`SELECT COUNT(*) FROM watchman_workbenches`) + e.nudges + e.learns; n != 0 {
			t.Fatalf("%d rows or effects", n)
		}
	})
	t.Run("no grant", func(t *testing.T) {
		e := newWatchmanSessionEnv(t)
		e.grant(true, false)
		wantOutcome(t, e.act("watchman_hand_over", e.sid, goalOf(0, 0)), wire.StatusFailed, reasonNotPermitted)
		e.wantNothingWritten()
	})
	t.Run("not a choice", func(t *testing.T) {
		for _, reviews := range []any{"me", []string{"me"}, map[string]any{"design": 1}, map[string]any{"design": nil},
			map[string]string{"design": "acme"}, map[string]string{"code": "me"}} {
			e := newWatchmanSessionEnv(t)
			params := goalOf(0, 0)
			params["reviews"] = reviews
			wantOutcome(t, e.act("watchman_hand_over", e.sid, params), wire.StatusFailed, reasonInvalidParams)
			e.wantNothingWritten()
		}
	})
}

func TestHubWatchmanHandOver_InstallsHooks(t *testing.T) {
	e := newWatchmanSessionEnv(t)
	e.handOver()
	if got := e.git(e.repo, "config", "--worktree", "--get", "core.hooksPath"); got != watchmanact.HooksDir(e.workspace) {
		t.Fatalf("core.hooksPath %q", got)
	}
	sc, err := watchmanact.ReadSidecar(watchmanact.SidecarPath(e.workspace))
	if err != nil || len(sc.Sessions) != 1 || sc.Sessions[0] != e.sid || e.nudges != 1 {
		t.Fatalf("sidecar %+v, %v; nudges %d", sc, err, e.nudges)
	}
}

// The second hand-over carries the revision of the first one's reader: it is
// refused, and the goal and everything else stays.
func TestHubWatchmanHandOver_StaleRevision(t *testing.T) {
	e := newWatchmanSessionEnv(t)
	out := e.act("watchman_hand_over", e.sid, goalOf(0, 3))
	wantCode(t, out, "stale")
	e.wantNothingWritten() // the turn-on too

	target := e.handOver()
	wantCode(t, e.act("watchman_hand_over", e.sid, goalOf(target, 0)), "stale")
	wantCode(t, e.act("watchman_hand_over", e.sid, goalOf(0, 1)), "stale") // the target it was read on
	if e.scalar(`SELECT revision FROM watchman_goals WHERE target_id = ?`, target) != "1" || e.nudges != 1 {
		t.Fatal("a stale hand-over changed the goal or ran its effects")
	}
}

func TestHubWatchmanHandOver_Refusals(t *testing.T) {
	e := newWatchmanSessionEnv(t)
	for name, change := range map[string]func(map[string]any){
		"no target_id":    func(p map[string]any) { delete(p, "target_id") },
		"no revision":     func(p map[string]any) { delete(p, "revision") },
		"no criteria":     func(p map[string]any) { delete(p, "criteria") },
		"empty criteria":  func(p map[string]any) { p["criteria"] = []string{" "} },
		"no goal":         func(p map[string]any) { p["goal"] = "" },
		"long goal":       func(p map[string]any) { p["goal"] = strings.Repeat("g", 501) },
		"auto_merge":      func(p map[string]any) { p["auto_merge"] = "sometimes" },
		"instruction int": func(p map[string]any) { p["instruction"] = 7 },
	} {
		p := goalOf(0, 0)
		change(p)
		out := e.act("watchman_hand_over", e.sid, p)
		if out.Status != wire.StatusFailed || out.Reason != reasonInvalidParams || out.Message == "" {
			t.Errorf("%s: %+v", name, out)
		}
	}
	wantCode(t, e.act("watchman_hand_over", e.session(e.wb), goalOf(0, 0)), "not_agent")
	finished := e.agentSession()
	e.exec(`UPDATE terminal_sessions SET finished_at = '2026-12-01T00:00:00Z' WHERE id = ?`, finished)
	wantCode(t, e.act("watchman_hand_over", finished, goalOf(0, 0)), "finished")
	out := e.act("watchman_hand_over", 9999, goalOf(0, 0))
	wantOutcome(t, out, wire.StatusFailed, reasonNotFound)
	// OpenCode: refused while its plugin did not report since the launch.
	silent := e.agentSession()
	e.exec(`UPDATE terminal_sessions SET kind = 'opencode' WHERE id = ?`, silent)
	out = e.act("watchman_hand_over", silent, goalOf(0, 0))
	wantCode(t, out, "not_agent")
	if !strings.HasPrefix(out.Message, "OpenCode can't enforce Watchman's limits") {
		t.Errorf("message = %q", out.Message)
	}
	// An agent nothing checks is refused for that first: no restart cures it.
	opencodetest.Unguarded(t)
	out = e.act("watchman_hand_over", silent, goalOf(0, 0))
	wantCode(t, out, "not_agent")
	if out.Message != watchmangoal.ErrUnguarded.Error() {
		t.Errorf("message = %q", out.Message)
	}
	e.wantNothingWritten()

	e.h.d.Watchman = nil
	wantOutcome(t, e.act("watchman_hand_over", e.sid, goalOf(0, 0)), wire.StatusFailed, reasonNotSupported)
}

// The hand-over is committed when the sidecar or the hooks fail: it stands,
// and the phone gets a fixed sentence, never a path or an error's text.
func TestHubWatchmanHandOver_WarnsWhenEffectsFail(t *testing.T) {
	e := newWatchmanSessionEnv(t)
	if err := os.MkdirAll(watchmanact.SidecarPath(e.workspace)+".lock", 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(watchmanact.HooksDir(e.workspace)), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(watchmanact.HooksDir(e.workspace), nil, 0o600); err != nil { // a file where the folder goes
		t.Fatal(err)
	}
	out := e.act("watchman_hand_over", e.sid, goalOf(0, 0))
	wantOutcome(t, out, wire.StatusApplied, "")
	if want := watchmanSidecarWarning + "\n" + watchmanHooksWarning; out.Result["warning"] != want {
		t.Fatalf("warning %q, want %q", out.Result["warning"], want)
	}
	if e.armings() != 1 || e.nudges != 1 {
		t.Fatalf("armings %d, nudges %d", e.armings(), e.nudges)
	}

	bare := newWatchmanSessionEnv(t)
	bare.git(bare.repo, "config", "core.worktree", bare.repo)
	out = bare.act("watchman_hand_over", bare.sid, goalOf(0, 0))
	wantOutcome(t, out, wire.StatusApplied, "")
	if out.Result["warning"] != watchmanNoGuardWarning {
		t.Fatalf("warning %q", out.Result["warning"])
	}
}

func TestHubWatchmanTakeBack_StoresUndoCopy(t *testing.T) {
	e := newWatchmanSessionEnv(t)
	e.handOver()
	e.grant(false, false) // taking back needs no grant
	undo := e.takeBack()
	if e.armings() != 0 || e.scalar(`SELECT armed_by FROM watchman_takebacks WHERE session_id = ?`, e.sid) != "phone" {
		t.Fatal("the row stayed or the undo copy is missing")
	}
	// Run again (the hub stopped before it stored the outcome): applied, and
	// the undo copy of the first run stays.
	out := e.act("watchman_take_back", e.sid, nil)
	wantOutcome(t, out, wire.StatusApplied, "")
	if out.Result["taken_at"] != nil {
		t.Fatalf("a Take back that took nothing offers an undo: %v", out.Result)
	}
	if e.count(`SELECT COUNT(*) FROM watchman_takebacks`) != 1 || e.nudges != 2 {
		t.Fatalf("the repeat touched the undo copy or ran effects (%d nudges)", e.nudges)
	}

	e.grant(true, true)
	wantOutcome(t, e.act("watchman_undo_take_back", e.sid, undo), wire.StatusApplied, "")
	if e.armings() != 1 || e.nudges != 3 {
		t.Fatalf("armings %d, nudges %d after Undo", e.armings(), e.nudges)
	}
	// A second Undo finds the session with Watchman: applied, nothing runs.
	wantOutcome(t, e.act("watchman_undo_take_back", e.sid, undo), wire.StatusApplied, "")
	if e.nudges != 3 {
		t.Fatal("the repeated Undo ran effects")
	}
}

func TestHubWatchmanTakeBack_ArmedThroughTarget(t *testing.T) {
	e := newWatchmanSessionEnv(t)
	target := e.handOver()
	e.exec(`INSERT INTO watchman_arming (scope, ref_id, armed_at, armed_by) VALUES ('target', ?, '2026-12-01T00:00:00Z', 'cli')`, target)
	out := e.act("watchman_take_back", e.sid, nil)
	wantOutcome(t, out, wire.StatusApplied, "")
	if out.Result["warning"] != watchmanStillCoveredMsg {
		t.Fatalf("result %v", out.Result)
	}
	wantCode(t, e.act("watchman_take_back", e.sid, nil), "through_target")
	if e.armings() != 1 {
		t.Fatal("the target's arming row went")
	}
}

func TestHubWatchmanUndoTakeBack_TooLate(t *testing.T) {
	e := newWatchmanSessionEnv(t)
	e.handOver()
	e.takeBack()
	old := time.Now().Add(-db.WatchmanTakebackKeep - time.Second)
	undo := map[string]any{"taken_at": old.Format(time.RFC3339Nano)}
	err := e.db.WithTx(func(tx *sql.Tx) error {
		return db.SaveWatchmanTakebackTx(tx, e.sid, db.WatchmanTakeback{Scope: "session", RefID: e.sid, ArmedBy: "phone",
			TakenAt: old})
	})
	if err != nil {
		t.Fatal(err)
	}
	wantCode(t, e.act("watchman_undo_take_back", e.sid, undo), "too_late")
	if e.armings() != 0 {
		t.Fatal("armed again")
	}
}

func TestHubWatchmanGoalSet_OriginPhoneAndStale(t *testing.T) {
	e := newWatchmanSessionEnv(t)
	target := e.handOver()
	next := map[string]any{"goal": "Ship it today", "criteria": []string{"Tests pass", "Docs updated"}, "revision": 1}
	out := e.act("watchman_goal_set", target, next)
	wantOutcome(t, out, wire.StatusApplied, "")
	if out.Result["revision"] != 2 || e.scalar(`SELECT updated_by FROM watchman_goals WHERE target_id = ?`, target) != "owner_phone" {
		t.Fatalf("result %v", out.Result)
	}
	// Sent again as a new action, it reads as any other stale write.
	wantCode(t, e.act("watchman_goal_set", target, next), "stale")
	if n := e.count(`SELECT COUNT(*) FROM watchman_criteria WHERE target_id = ?`, target); n != 2 {
		t.Fatalf("%d criteria", n)
	}

	next["criteria"] = []string{}
	wantOutcome(t, e.act("watchman_goal_set", target, next), wire.StatusFailed, reasonInvalidParams)
	next["criteria"] = []string{"Tests pass"}
	wantOutcome(t, e.act("watchman_goal_set", 9999, next), wire.StatusFailed, reasonNotFound)
	e.exec(`UPDATE targets SET project_id = NULL WHERE id = ?`, target)
	wantOutcome(t, e.act("watchman_goal_set", target, next), wire.StatusFailed, reasonNotOnBoard)
}

// Every action against every grant: what gives the twin more needs one.
func TestWatchmanActGrant(t *testing.T) {
	e := newWatchmanSessionEnv(t)
	for kind, want := range map[string]string{
		"watchman_hand_over": "permissions", "watchman_undo_take_back": "permissions", "watchman_goal_set": "typing",
		"watchman_goal_edit": "permissions", "watchman_instruction_edit": "permissions",
		"watchman_take_back": "", "watchman_goal_draft": "", "watchman_feedback": "permissions", "watchman_unknown": "never",
		"watchman_start": "permissions", "watchman_start_draft": "permissions",
	} {
		for _, c := range []struct{ typing, permissions bool }{{false, false}, {true, false}, {false, true}, {true, true}} {
			e.grant(c.typing, c.permissions)
			out, ok := e.h.watchmanGrant(e.request(kind, nil, nil))
			allowed := want == "" || want == "typing" && c.typing || want == "permissions" && c.permissions
			if ok != allowed || !ok && (out.Reason != reasonNotPermitted || out.Message == "") {
				t.Errorf("%s with %+v: %v %+v", kind, c, ok, out)
			}
		}
	}
	if len(watchmanKindGrants) != 10 {
		t.Errorf("%d kinds in watchmanKindGrants", len(watchmanKindGrants))
	}
	e.grant(false, false)
	e.h.d.ServerHost = true
	out, _ := e.h.watchmanGrant(e.request("watchman_hand_over", nil, nil))
	if !strings.HasSuffix(out.Message, "watchtower hub allow "+e.device.String()+" permissions") {
		t.Errorf("server hub: %q", out.Message)
	}
}

// The grant is read when the action is applied: one taken away after the
// phone sent it refuses the action, and nothing is written.
func TestHubWatchmanHandOver_NoGrantNotPermitted(t *testing.T) {
	e := newWatchmanSessionEnv(t)
	r := e.request("watchman_hand_over", &e.sid, goalOf(0, 0)) // sent with the grant
	e.grant(true, false)
	wantOutcome(t, e.h.watchmanKinds()["watchman_hand_over"](context.Background(), r), wire.StatusFailed, reasonNotPermitted)
	e.wantNothingWritten()
}

// A hand-over whose effects outlive the deadline is held, not failed: it runs
// on, and the phone gets its real outcome late.
func TestHubWatchmanHandOver_LateOutcome(t *testing.T) {
	e := newWatchmanSessionEnv(t)
	echoes := &lineEchoes{}
	e.h.d.LateEcho, e.h.d.Timeout = echoes.add, time.Nanosecond
	e.h.StartRunning()
	release := make(chan struct{})
	e.h.d.Watchman.Nudge = func() { <-release }
	out := e.act("watchman_hand_over", e.sid, goalOf(0, 0))
	close(release)
	e.h.d.Running.Wait()
	wantOutcome(t, out, wire.StatusHeld, "")
	if len(echoes.items) != 1 {
		t.Fatalf("%d late echoes", len(echoes.items))
	}
	wantOutcome(t, echoes.items[0].o, wire.StatusApplied, "")
	if e.armings() != 1 {
		t.Fatal("not armed")
	}
}

// A Take back supersedes the hand-over the hub accepted before it and still
// prepares, though it found nothing to take back; it does not wait for it. A
// hand-over sent after it works.
func TestHubWatchmanTakeBack_SupersedesHeldHandOver(t *testing.T) {
	e := newWatchmanSessionEnv(t)
	finish := e.hold("watchman_hand_over", goalOf(0, 0))
	wantOutcome(t, e.act("watchman_take_back", e.sid, nil), wire.StatusApplied, "")
	wantCode(t, finish(), "taken_back")
	e.wantNothingWritten()
	e.handOver()
	if e.armings() != 1 {
		t.Fatal("the later hand-over did not arm")
	}
}

// A Take back on the Mac or in the terminal does not pass the hub: it beats a
// held hand-over of a session that was armed already.
func TestHubWatchmanHandOver_TakenBackElsewhere(t *testing.T) {
	e := newWatchmanSessionEnv(t)
	target := e.handOver()
	finish := e.hold("watchman_hand_over", goalOf(target, 1))
	deps := e.h.watchmanDeps(actions.Request{Action: wire.ActionRequest{Kind: "watchman_take_back"}})
	if _, err := watchmangoal.TakeBack(context.Background(), deps, e.sid, "owner_ui"); err != nil {
		t.Fatal(err)
	}
	wantCode(t, finish(), "taken_back")
	if e.armings() != 0 || e.scalar(`SELECT revision FROM watchman_goals WHERE target_id = ?`, target) != "1" {
		t.Fatal("the hand-over wrote after the Take back")
	}
}

// An edit of a session Watchman has (only_armed) that arrives after a Take
// back arms nothing and leaves the goal and the instruction as they were.
func TestHubWatchmanHandOver_OnlyArmed(t *testing.T) {
	e := newWatchmanSessionEnv(t)
	target := e.handOver()
	edit := func(revision int, text string) map[string]any {
		p := goalOf(target, revision)
		p["instruction"], p["only_armed"] = text, true
		return p
	}
	wantOutcome(t, e.act("watchman_hand_over", e.sid, edit(1, "Keep it short")), wire.StatusApplied, "")
	if got, _ := e.h.d.DB.WatchmanInstruction("session", e.sid); got != "Keep it short" || e.armings() != 1 {
		t.Fatalf("instruction %q, %d armed", got, e.armings())
	}
	revision := e.scalar(`SELECT revision FROM watchman_goals WHERE target_id = ?`, target)
	e.takeBack()
	wantCode(t, e.act("watchman_hand_over", e.sid, edit(2, "Too late")), "taken_back")
	if got, _ := e.h.d.DB.WatchmanInstruction("session", e.sid); got != "Keep it short" || e.armings() != 0 ||
		e.scalar(`SELECT revision FROM watchman_goals WHERE target_id = ?`, target) != revision {
		t.Fatalf("the edit wrote after the Take back: instruction %q, %d armed", got, e.armings())
	}
	bad := goalOf(target, 2)
	bad["only_armed"] = "yes"
	wantOutcome(t, e.act("watchman_hand_over", e.sid, bad), wire.StatusFailed, reasonInvalidParams)
}

// A goal edit is its own kind, so a hub that does not know it refuses it
// instead of reading it as a hand-over: it writes the goal of a session
// Watchman has and never arms one taken back.
func TestHubWatchmanGoalEdit_NeverArms(t *testing.T) {
	e := newWatchmanSessionEnv(t)
	target := e.handOver()
	out := e.act("watchman_goal_edit", e.sid, goalOf(target, 1))
	wantOutcome(t, out, wire.StatusApplied, "")
	if out.Result["revision"] != 2 || e.armings() != 1 {
		t.Fatalf("result %v, %d armed", out.Result, e.armings())
	}
	e.takeBack()
	wantCode(t, e.act("watchman_goal_edit", e.sid, goalOf(target, 2)), "taken_back")
	if e.armings() != 0 || e.scalar(`SELECT revision FROM watchman_goals WHERE target_id = ?`, target) != "2" {
		t.Fatal("the edit wrote after the Take back")
	}
	bad := goalOf(target, 2)
	bad["instruction"] = "Keep it short"
	wantOutcome(t, e.act("watchman_goal_edit", e.sid, bad), wire.StatusFailed, reasonInvalidParams)
}

// A legacy session (armed, no goal yet) gets its first goal through a goal
// edit; one drafted from its target says so, as a hand-over does (F8). A
// malformed drafted_from is refused like a hand-over's.
func TestHubWatchmanGoalEdit_DraftedFrom(t *testing.T) {
	e := newWatchmanSessionEnv(t)
	target := e.handOver()
	if _, err := e.db.Exec(`DELETE FROM watchman_goals WHERE target_id = ?`, target); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []any{"318", -1} {
		params := goalOf(target, 0)
		params["drafted_from"] = bad
		wantOutcome(t, e.act("watchman_goal_edit", e.sid, params), wire.StatusFailed, reasonInvalidParams)
	}
	params := goalOf(target, 0)
	params["drafted_from"] = target
	wantOutcome(t, e.act("watchman_goal_edit", e.sid, params), wire.StatusApplied, "")
	if got := e.scalar(`SELECT COUNT(*) FROM watchman_criterion_events e JOIN watchman_criteria c ON c.id = e.criterion_id
		WHERE e.target_id = ? AND e.by = 'owner_edit' AND e.evidence LIKE '%"drafted"%'`, target); got != "1" {
		t.Errorf("drafted events: %s", got)
	}
}

// drafted_criteria narrows the draft mark to the criteria the draft wrote: one
// the owner typed beside them is not the draft's. A malformed list is refused.
func TestHubWatchmanGoalEdit_DraftedCriteria(t *testing.T) {
	e := newWatchmanSessionEnv(t)
	target := e.handOver()
	if _, err := e.db.Exec(`DELETE FROM watchman_goals WHERE target_id = ?`, target); err != nil {
		t.Fatal(err)
	}
	bad := goalOf(target, 0)
	bad["drafted_from"], bad["drafted_criteria"] = target, "Tests pass"
	wantOutcome(t, e.act("watchman_goal_edit", e.sid, bad), wire.StatusFailed, reasonInvalidParams)
	params := goalOf(target, 0)
	params["criteria"] = []string{"Tests pass", "Typed by hand"}
	params["drafted_from"], params["drafted_criteria"] = target, []string{"Tests pass"}
	wantOutcome(t, e.act("watchman_goal_edit", e.sid, params), wire.StatusApplied, "")
	if got := e.scalar(`SELECT group_concat(c.text) FROM watchman_criterion_events e JOIN watchman_criteria c ON c.id = e.criterion_id
		WHERE e.target_id = ? AND e.by = 'owner_edit' AND e.evidence LIKE '%"drafted"%'`, target); got != "Tests pass" {
		t.Errorf("drafted criteria: %q", got)
	}
}

// An instruction edit writes the session's instruction and nothing of its
// goal: the revision, reached_at and the judge's due time stay, so another
// editor of the goal is not refused as stale. A session taken back gets none.
func TestHubWatchmanInstructionEdit_LeavesTheGoal(t *testing.T) {
	e := newWatchmanSessionEnv(t)
	target := e.handOver()
	e.exec(`UPDATE watchman_goals SET reached_at = '2026-12-01T10:00:00Z', judge_due_at = NULL WHERE target_id = ?`, target)
	goalRow := func() string {
		return e.scalar(`SELECT revision || '|' || IFNULL(reached_at, '') || '|' || IFNULL(judge_due_at, '') || '|' || updated_at
			FROM watchman_goals WHERE target_id = ?`, target)
	}
	before := goalRow()
	edit := map[string]any{"instruction": "Keep it short"}
	wantOutcome(t, e.act("watchman_instruction_edit", e.sid, edit), wire.StatusApplied, "")
	if got, _ := e.h.d.DB.WatchmanInstruction("session", e.sid); got != "Keep it short" || goalRow() != before {
		t.Fatalf("instruction %q, goal %s, was %s", got, goalRow(), before)
	}
	wantOutcome(t, e.act("watchman_instruction_edit", e.sid, map[string]any{"instruction": ""}), wire.StatusApplied, "")
	if got, _ := e.h.d.DB.WatchmanInstruction("session", e.sid); got != "" {
		t.Fatalf("an empty instruction left %q", got)
	}
	e.takeBack()
	wantCode(t, e.act("watchman_instruction_edit", e.sid, edit), "taken_back")
	if got, _ := e.h.d.DB.WatchmanInstruction("session", e.sid); got != "" || e.armings() != 0 {
		t.Fatalf("the edit wrote after the Take back: %q", got)
	}
	// A finished session keeps its row (the Mac's Undo may need it), but an
	// edit of it is refused as HandOver refuses it.
	finished := e.agentSession()
	e.exec(`INSERT INTO watchman_arming (scope, ref_id, armed_at, armed_by) VALUES ('session', ?, '2026-12-01T00:00:00Z', 'phone')`, finished)
	e.exec(`UPDATE terminal_sessions SET finished_at = '2026-12-01T00:00:00Z' WHERE id = ?`, finished)
	wantCode(t, e.act("watchman_instruction_edit", finished, edit), "finished")
	if got, _ := e.h.d.DB.WatchmanInstruction("session", finished); got != "" {
		t.Fatalf("the edit wrote on a finished session: %q", got)
	}
	// Clearing is only "": a null is a client bug, never a silent clear.
	for _, bad := range []map[string]any{{"instruction": 3}, {"instruction": nil}, {}} {
		wantOutcome(t, e.act("watchman_instruction_edit", e.sid, bad), wire.StatusFailed, reasonInvalidParams)
	}
}

// A NUL in the instruction is the client's mistake, as in a hand-over:
// invalid_params, never write_failed's "try again"; nothing is written.
func TestHubWatchmanInstructionEdit_NULIsInvalidParams(t *testing.T) {
	e := newWatchmanSessionEnv(t)
	target := e.handOver()
	bad := map[string]any{"instruction": "keep\x00it"}
	wantOutcome(t, e.act("watchman_instruction_edit", e.sid, bad), wire.StatusFailed, reasonInvalidParams)
	handOver := goalOf(target, 1)
	handOver["instruction"] = "keep\x00it"
	wantOutcome(t, e.act("watchman_hand_over", e.sid, handOver), wire.StatusFailed, reasonInvalidParams)
	if got, _ := e.h.d.DB.WatchmanInstruction("session", e.sid); got != "" {
		t.Fatalf("a NUL instruction was written: %q", got)
	}
}

// The later hand-over arms while the superseded one still prepares.
func TestHubWatchmanTakeBack_LaterHandOverStands(t *testing.T) {
	e := newWatchmanSessionEnv(t)
	finish := e.hold("watchman_hand_over", goalOf(0, 0))
	wantOutcome(t, e.act("watchman_take_back", e.sid, nil), wire.StatusApplied, "")
	target := e.handOver()
	wantCode(t, finish(), "taken_back")
	if e.armings() != 1 || e.scalar(`SELECT revision FROM watchman_goals WHERE target_id = ?`, target) != "1" {
		t.Fatal("the superseded hand-over changed the later one")
	}
}

// A held undo of a Take back does not arm after the next one, which found
// nothing armed and so left the same undo copy.
func TestHubWatchmanTakeBack_SupersedesHeldUndo(t *testing.T) {
	e := newWatchmanSessionEnv(t)
	e.handOver()
	finish := e.hold("watchman_undo_take_back", e.takeBack())
	wantOutcome(t, e.act("watchman_take_back", e.sid, nil), wire.StatusApplied, "")
	wantCode(t, finish(), "taken_back")
	if e.armings() != 0 {
		t.Fatal("armed again")
	}
}

// The held hand-over outlives its hub: a Take back accepted by the next hub
// of the process supersedes it too.
func TestHubWatchmanTakeBack_SupersedesAcrossHubRestart(t *testing.T) {
	e := newWatchmanSessionEnv(t)
	finish := e.hold("watchman_hand_over", goalOf(0, 0))
	first := e.h
	first.StopRunning()
	e.h = Register(actions.NewDispatcher(), first.d)
	e.h.StartRunning()
	wantOutcome(t, e.act("watchman_take_back", e.sid, nil), wire.StatusApplied, "")
	wantCode(t, finish(), "taken_back")
	e.wantNothingWritten()
}

// Whatever the interleaving, a session taken back after its hand-over was
// accepted ends taken back: both run at once, past their deadlines.
func TestHubWatchmanTakeBack_RacesHandOver(t *testing.T) {
	e := newWatchmanSessionEnv(t)
	e.h.d.LateEcho, e.h.d.Timeout = (&lineEchoes{}).add, time.Nanosecond
	e.h.d.Watchman.Nudge, e.h.d.Watchman.WakeLearner = nil, nil
	e.h.StartRunning()
	for i := range 20 {
		var target int64
		if err := e.db.QueryRow(`SELECT COALESCE(target_id, 0) FROM terminal_sessions WHERE id = ?`, e.sid).Scan(&target); err != nil {
			t.Fatal(err)
		}
		e.act("watchman_hand_over", e.sid, goalOf(target, e.count(`SELECT COALESCE(MAX(revision), 0) FROM watchman_goals`)))
		e.act("watchman_take_back", e.sid, nil)
		e.h.d.Running.Wait()
		if e.armings() != 0 {
			t.Fatalf("round %d: armed after the Take back", i)
		}
	}
}

// The grant and the link are read again when the change is ready to write.
func TestHubWatchman_GrantReadAgainBeforeWrite(t *testing.T) {
	revoke := func(e *watchmanEnv) { e.grant(false, false) }
	unlink := func(e *watchmanEnv) {
		err := e.store.WithTx(context.Background(), func(tx *sql.Tx) error {
			_, err := tx.Exec(`DELETE FROM devices`)
			return err
		})
		if err != nil {
			e.t.Fatal(err)
		}
	}
	closed := func(e *watchmanEnv) { _ = e.store.Close() } // its hub stopped
	for name, c := range map[string]struct {
		change func(*watchmanEnv)
		reason string
	}{"revoked": {revoke, reasonNotPermitted}, "unlinked": {unlink, reasonNotPermitted}, "hub stopped": {closed, reasonWriteFailed}} {
		t.Run(name, func(t *testing.T) {
			e := newWatchmanSessionEnv(t)
			e.h.d.Watchman.prepared = func() { c.change(e) }
			wantOutcome(t, e.act("watchman_hand_over", e.sid, goalOf(0, 0)), wire.StatusFailed, c.reason)
			e.wantNothingWritten()

			e = newWatchmanSessionEnv(t)
			e.handOver()
			undo := e.takeBack()
			e.h.d.Watchman.prepared = func() { c.change(e) }
			wantOutcome(t, e.act("watchman_undo_take_back", e.sid, undo), wire.StatusFailed, c.reason)
			if e.armings() != 0 {
				t.Fatal("armed again")
			}

			e = newWatchmanSessionEnv(t)
			target := e.handOver()
			e.h.d.Watchman.prepared = func() { c.change(e) }
			goal := map[string]any{"goal": "Ship it today", "criteria": []string{"Tests pass"}, "revision": 1}
			wantOutcome(t, e.act("watchman_goal_set", target, goal), wire.StatusFailed, c.reason)
			if e.scalar(`SELECT revision FROM watchman_goals WHERE target_id = ?`, target) != "1" {
				t.Fatal("the goal was written")
			}
		})
	}
}

// An action of an earlier link has no grant, whatever the new link holds.
func TestWatchmanActGrant_EarlierLink(t *testing.T) {
	e := newWatchmanSessionEnv(t)
	r := e.request("watchman_hand_over", &e.sid, goalOf(0, 0))
	d, _, err := e.store.Device(e.device.String())
	if err != nil {
		t.Fatal(err)
	}
	r.LinkedAt = d.LinkedAt
	if o, ok := e.h.watchmanGrant(r); !ok {
		t.Fatalf("its own link: %+v", o)
	}
	r.LinkedAt = d.LinkedAt.Add(-time.Minute)
	if _, ok := e.h.watchmanGrant(r); ok {
		t.Fatal("allowed under an earlier link")
	}
}

// The effects cover every armed session; the phone hears only about the
// hooks of the one it acted on.
func TestHubWatchmanHandOver_WarnsOnlyAboutItsOwnHooks(t *testing.T) {
	e := newWatchmanSessionEnv(t)
	bad := filepath.Join(t.TempDir(), "bare")
	e.git(e.repo, "init", "-q", "-b", "main", bad)
	e.git(bad, "config", "core.worktree", bad)
	broken := t.TempDir()
	if err := os.WriteFile(filepath.Join(broken, ".git"), []byte("gitdir: gone\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ folder, want string }{{bad, watchmanNoGuardWarning}, {broken, watchmanHooksWarning}} {
		other := e.agentSession()
		e.exec(`UPDATE terminal_sessions SET folder_path = ? WHERE id = ?`, c.folder, other)
		out := e.act("watchman_hand_over", other, goalOf(0, 0))
		wantOutcome(t, out, wire.StatusApplied, "")
		if out.Result["warning"] != c.want {
			t.Fatalf("its own hooks: %v, want %q", out.Result["warning"], c.want)
		}
	}
	e.handOver() // fails on any warning
	undo := e.takeBack()
	out := e.act("watchman_undo_take_back", e.sid, undo)
	wantOutcome(t, out, wire.StatusApplied, "")
	if out.Result["warning"] != nil {
		t.Fatalf("undo warns about another session: %v", out.Result)
	}
	// With the healthy session armed the other one still hears about its own.
	other := e.agentSession()
	e.exec(`UPDATE terminal_sessions SET folder_path = ? WHERE id = ?`, bad, other)
	if out := e.act("watchman_hand_over", other, goalOf(0, 0)); out.Result["warning"] != watchmanNoGuardWarning {
		t.Fatalf("result %v", out.Result)
	}
}

// The undo names its Take back: one made on the Mac since is not reversed.
func TestHubWatchmanUndoTakeBack_NewerTakeBackIsStale(t *testing.T) {
	e := newWatchmanSessionEnv(t)
	e.handOver()
	undo := e.takeBack()
	err := e.db.WithTx(func(tx *sql.Tx) error {
		return db.SaveWatchmanTakebackTx(tx, e.sid, db.WatchmanTakeback{Scope: "session", RefID: e.sid, ArmedBy: "desktop", TakenAt: time.Now()})
	})
	if err != nil {
		t.Fatal(err)
	}
	wantCode(t, e.act("watchman_undo_take_back", e.sid, undo), "stale")
	for _, p := range []map[string]any{nil, {"taken_at": "today"}, {"taken_at": 7}} {
		wantOutcome(t, e.act("watchman_undo_take_back", e.sid, p), wire.StatusFailed, reasonInvalidParams)
	}
	if e.armings() != 0 || e.count(`SELECT COUNT(*) FROM watchman_takebacks`) != 1 {
		t.Fatal("the newer Take back was touched")
	}
}

// Another device hands the session over right after the Take back: that is
// no arming through a target, and the phone is not sent to one.
func TestHubWatchmanTakeBack_ArmedAgainDirectly(t *testing.T) {
	e := newWatchmanSessionEnv(t)
	e.handOver()
	e.h.d.Watchman.Nudge = func() { // after the commit, before the handler reads the arming
		e.exec(`INSERT INTO watchman_arming (scope, ref_id, armed_at, armed_by) VALUES ('session', ?, '2026-12-01T00:00:00Z', 'desktop')`, e.sid)
	}
	out := e.act("watchman_take_back", e.sid, nil)
	wantOutcome(t, out, wire.StatusApplied, "")
	if out.Result["warning"] != watchmanArmedAgainMsg || e.armings() != 1 {
		t.Fatalf("result %v, armings %d", out.Result, e.armings())
	}
}

// decision plants a finished Watchman item of the env's session.
func (e *watchmanEnv) decision(kind, outcome string) int64 {
	e.t.Helper()
	res, err := e.db.Exec(`INSERT INTO watchman_items (workbench_id, session_id, kind, ref_kind, ref_id, state, outcome, question, choice, created_at)
		VALUES (?, ?, ?, 'session', (SELECT COALESCE(MAX(id), 0) + 1 FROM watchman_items), 'done', ?, 'Which cache?', 'Global', '2026-12-10T08:00:00Z')`,
		e.wb, e.sid, kind, outcome)
	if err != nil {
		e.t.Fatal(err)
	}
	id, _ := res.LastInsertId()
	return id
}

func (e *watchmanEnv) feedbackOf(item int64) string {
	e.t.Helper()
	return e.scalar(`SELECT feedback || '|' || feedback_text || '|' || (feedback_at IS NOT NULL) FROM watchman_items WHERE id = ?`, item)
}

// OK and Correct… from the phone write the Desktop's columns once; the same
// verdict again is applied (a retried echo), another one loses to the first.
func TestHubWatchmanFeedback_FirstJudgementWins(t *testing.T) {
	e := newWatchmanSessionEnv(t)
	ok, corrected := e.decision("ask", "answered"), e.decision("review_code", "changes")

	out := e.act("watchman_feedback", ok, map[string]any{"verdict": "ok", "text": "ignored"})
	wantOutcome(t, out, wire.StatusApplied, "")
	if out.Result["feedback"] != "ok" || out.Result["feedback_text"] != "" || e.feedbackOf(ok) != "ok||1" {
		t.Fatalf("ok: %v, %s", out.Result, e.feedbackOf(ok))
	}
	wantOutcome(t, e.act("watchman_feedback", ok, map[string]any{"verdict": "ok"}), wire.StatusApplied, "")

	out = e.act("watchman_feedback", corrected, map[string]any{"verdict": "corrected", "text": "  Keep it local\n"})
	wantOutcome(t, out, wire.StatusApplied, "")
	if e.feedbackOf(corrected) != "corrected|Keep it local|1" {
		t.Fatalf("corrected: %s", e.feedbackOf(corrected))
	}
	wantOutcome(t, e.act("watchman_feedback", corrected, map[string]any{"verdict": "corrected", "text": "Keep it local"}), wire.StatusApplied, "")

	// Judged on the Mac first (or by an earlier phone action): the phone's
	// other verdict is refused with what stands.
	out = e.act("watchman_feedback", ok, map[string]any{"verdict": "corrected", "text": "Global"})
	wantOutcome(t, out, wire.StatusFailed, reasonConflict)
	if out.Result["code"] != "judged" || out.Result["feedback"] != "ok" {
		t.Errorf("judged: %v", out.Result)
	}
	out = e.act("watchman_feedback", corrected, map[string]any{"verdict": "corrected", "text": "Other"})
	wantOutcome(t, out, wire.StatusFailed, reasonConflict)
	if out.Result["code"] != "judged" || out.Result["feedback_text"] != "Keep it local" {
		t.Errorf("judged: %v", out.Result)
	}
	if e.feedbackOf(ok) != "ok||1" || e.feedbackOf(corrected) != "corrected|Keep it local|1" {
		t.Errorf("rewritten: %s, %s", e.feedbackOf(ok), e.feedbackOf(corrected))
	}
}

func TestHubWatchmanFeedback_Refusals(t *testing.T) {
	e := newWatchmanSessionEnv(t)
	item := e.decision("ask", "answered")
	for _, params := range []map[string]any{
		nil, {"verdict": "maybe"}, {"verdict": "corrected"}, {"verdict": "corrected", "text": " \n"}, {"verdict": "ok", "text": 3},
	} {
		wantOutcome(t, e.act("watchman_feedback", item, params), wire.StatusFailed, reasonInvalidParams)
	}
	wantOutcome(t, e.h.watchmanKinds()["watchman_feedback"](context.Background(), e.request("watchman_feedback", nil, map[string]any{"verdict": "ok"})),
		wire.StatusFailed, reasonInvalidParams)

	parked := e.decision("ask", "parked")
	out := e.act("watchman_feedback", parked, map[string]any{"verdict": "ok"})
	wantOutcome(t, out, wire.StatusFailed, reasonConflict)
	if out.Result["code"] != "not_judgeable" {
		t.Errorf("parked: %v", out.Result)
	}
	gone := e.decision("ask", "answered")
	if _, err := e.db.Exec(`DELETE FROM watchman_items WHERE id = ?`, gone); err != nil {
		t.Fatal(err)
	}
	wantOutcome(t, e.act("watchman_feedback", gone, map[string]any{"verdict": "ok"}), wire.StatusFailed, reasonNotFound)

	// The grant is read when it is applied.
	e.grant(true, false)
	wantOutcome(t, e.act("watchman_feedback", item, map[string]any{"verdict": "ok"}), wire.StatusFailed, reasonNotPermitted)
	if e.feedbackOf(item) != "||0" {
		t.Errorf("written without the grant: %s", e.feedbackOf(item))
	}
}

// The phone that sent the judgement is stored with it: the Mac's courier types
// a correction only while that phone may type into sessions (#2732 H3).
func TestHubWatchmanFeedback_RecordsTheDevice(t *testing.T) {
	e := newWatchmanSessionEnv(t)
	item := e.decision("ask", "answered")
	wantOutcome(t, e.act("watchman_feedback", item, map[string]any{"verdict": "corrected", "text": "Keep it local"}), wire.StatusApplied, "")
	if got := e.scalar(`SELECT feedback_device FROM watchman_items WHERE id = ?`, item); got != e.device.String() {
		t.Errorf("feedback_device = %q, want %q", got, e.device.String())
	}
}

// A replayed Correct… (a lost echo sent again) writes nothing: the Mac's
// mark that it reached the session stays, so it is never sent twice (F1).
func TestHubWatchmanFeedback_ReplayKeepsTheSentMark(t *testing.T) {
	e := newWatchmanSessionEnv(t)
	item := e.decision("ask", "answered")
	params := map[string]any{"verdict": "corrected", "text": "Keep it local"}
	wantOutcome(t, e.act("watchman_feedback", item, params), wire.StatusApplied, "")
	e.exec(`UPDATE watchman_items SET correction_sent_at = '2026-12-10T09:00:00Z' WHERE id = ?`, item)
	before := e.scalar(`SELECT feedback_at FROM watchman_items WHERE id = ?`, item)
	wantOutcome(t, e.act("watchman_feedback", item, params), wire.StatusApplied, "")
	if got := e.scalar(`SELECT correction_sent_at || '|' || feedback_at FROM watchman_items WHERE id = ?`, item); got != "2026-12-10T09:00:00Z|"+before {
		t.Errorf("replay rewrote the item: %s", got)
	}
}

// A correction is bounded as a session line is, and the stored text the
// result echoes is clipped on its own, a long one typed on the Mac too: a
// result that outgrew the echo would hold the phone's queue (F5).
func TestHubWatchmanFeedback_BoundedTexts(t *testing.T) {
	e := newWatchmanSessionEnv(t)
	item := e.decision("ask", "answered")
	long := strings.Repeat("a", MaxInputLength+1)
	out := e.act("watchman_feedback", item, map[string]any{"verdict": "corrected", "text": long})
	wantOutcome(t, out, wire.StatusFailed, reasonInvalidParams)
	if out.Message != watchmanCorrectionTooLongMsg || e.feedbackOf(item) != "||0" {
		t.Fatalf("result %v, stored %s", out.Result, e.feedbackOf(item))
	}
	heavy := strings.Repeat("👨‍👩‍👧‍👦", MaxInputLength) // within the characters, 100 KB
	wantOutcome(t, e.act("watchman_feedback", item, map[string]any{"verdict": "corrected", "text": heavy}), wire.StatusFailed, reasonInvalidParams)

	edge := strings.Repeat("b", MaxInputLength)
	out = e.act("watchman_feedback", item, map[string]any{"verdict": "corrected", "text": edge})
	wantOutcome(t, out, wire.StatusApplied, "")
	if got, _ := out.Result["feedback_text"].(string); len(got) > watchmanEchoTextBytes || got == "" {
		t.Errorf("applied echo of %d bytes", len(got))
	}

	// Corrected on the Mac with no cap: the phone's other verdict is told
	// what stands, clipped.
	mac := e.decision("ask", "answered")
	e.exec(`UPDATE watchman_items SET feedback = 'corrected', feedback_text = ?, feedback_at = '2026-12-10T09:00:00Z' WHERE id = ?`,
		strings.Repeat("ё", 200_000), mac)
	out = e.act("watchman_feedback", mac, map[string]any{"verdict": "ok"})
	wantOutcome(t, out, wire.StatusFailed, reasonConflict)
	got, _ := out.Result["feedback_text"].(string)
	if len(got) > watchmanEchoTextBytes || !strings.HasPrefix(got, "ёё") || !utf8.ValidString(got) {
		t.Errorf("judged echo of %d bytes", len(got))
	}
}

// drafted_from rides on a hand-over: a draft of the goal's own target is
// noted on its criteria, anything else is ignored, a bad one refused.
func TestHubWatchmanHandOver_DraftedFrom(t *testing.T) {
	e := newWatchmanSessionEnv(t)
	for _, bad := range []any{"318", -1} {
		params := goalOf(0, 0)
		params["drafted_from"] = bad
		wantOutcome(t, e.act("watchman_hand_over", e.sid, params), wire.StatusFailed, reasonInvalidParams)
	}
	target := e.handOver()
	e.takeBack()
	if _, err := e.db.Exec(`DELETE FROM watchman_goals WHERE target_id = ?`, target); err != nil {
		t.Fatal(err)
	}
	params := goalOf(target, 0)
	params["drafted_from"] = target
	wantOutcome(t, e.act("watchman_hand_over", e.sid, params), wire.StatusApplied, "")
	if got := e.scalar(`SELECT COUNT(*) FROM watchman_criterion_events e JOIN watchman_criteria c ON c.id = e.criterion_id
		WHERE e.target_id = ? AND e.by = 'owner_edit' AND e.evidence LIKE '%"drafted"%'`, target); got != "1" {
		t.Errorf("drafted events: %s", got)
	}
}

// drafted_criteria rides on a hand-over as on a goal edit: a non-list is
// refused, [] marks no criterion drafted, and absent marks every new one.
func TestHubWatchmanHandOver_DraftedCriteria(t *testing.T) {
	e := newWatchmanSessionEnv(t)
	bad := goalOf(0, 0)
	bad["drafted_criteria"] = "Tests pass"
	wantOutcome(t, e.act("watchman_hand_over", e.sid, bad), wire.StatusFailed, reasonInvalidParams)
	if e.armings() != 0 {
		t.Fatal("a refused hand-over armed")
	}
	target := e.handOver()
	drafted := func() string {
		return e.scalar(`SELECT COALESCE(group_concat(c.text), '') FROM watchman_criterion_events e JOIN watchman_criteria c ON c.id = e.criterion_id
			WHERE e.target_id = ? AND e.by = 'owner_edit' AND e.evidence LIKE '%"drafted"%'`, target)
	}
	for _, c := range []struct {
		name string
		list any // nil = absent
		want string
	}{{"empty list", []string{}, ""}, {"absent", nil, "Tests pass,Typed by hand"}} {
		e.takeBack()
		e.exec(`DELETE FROM watchman_goals WHERE target_id = ?`, target)
		params := goalOf(target, 0)
		params["criteria"] = []string{"Tests pass", "Typed by hand"}
		params["drafted_from"] = target
		if c.list != nil {
			params["drafted_criteria"] = c.list
		}
		wantOutcome(t, e.act("watchman_hand_over", e.sid, params), wire.StatusApplied, "")
		if got := drafted(); got != c.want {
			t.Errorf("%s: drafted criteria %q, want %q", c.name, got, c.want)
		}
	}
}
