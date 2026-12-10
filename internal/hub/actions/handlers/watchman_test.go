package handlers

import (
	"context"
	"database/sql"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"watchtower/internal/db"
	"watchtower/internal/hub/actions"
	"watchtower/internal/hub/state"
	"watchtower/internal/hub/wire"
	"watchtower/internal/watchmanact"
)

// watchmanEnv is the env with a claude session in a real git worktree and
// the hand-over wired to the real arming effects.
type watchmanEnv struct {
	*env
	repo, workspace string
	wb, sid         int64
	nudges, learns  int
}

func newWatchmanEnv(t *testing.T) *watchmanEnv {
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
	res, err := e.db.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path, claude_session_id)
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

func goalOf(target int64, revision int) map[string]any {
	return map[string]any{"target_id": target, "goal": "Ship it", "criteria": []string{"Tests pass"}, "revision": revision}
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
	e := newWatchmanEnv(t)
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

func TestHubWatchmanHandOver_InstallsHooks(t *testing.T) {
	e := newWatchmanEnv(t)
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
	e := newWatchmanEnv(t)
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
	e := newWatchmanEnv(t)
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
	e.wantNothingWritten()

	e.h.d.Watchman = nil
	wantOutcome(t, e.act("watchman_hand_over", e.sid, goalOf(0, 0)), wire.StatusFailed, reasonNotSupported)
}

// The hand-over is committed when the sidecar or the hooks fail: it stands,
// and the phone gets a fixed sentence, never a path or an error's text.
func TestHubWatchmanHandOver_WarnsWhenEffectsFail(t *testing.T) {
	e := newWatchmanEnv(t)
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

	bare := newWatchmanEnv(t)
	bare.git(bare.repo, "config", "core.worktree", bare.repo)
	out = bare.act("watchman_hand_over", bare.sid, goalOf(0, 0))
	wantOutcome(t, out, wire.StatusApplied, "")
	if out.Result["warning"] != watchmanNoGuardWarning {
		t.Fatalf("warning %q", out.Result["warning"])
	}
}

func TestHubWatchmanTakeBack_StoresUndoCopy(t *testing.T) {
	e := newWatchmanEnv(t)
	e.handOver()
	e.grant(false, false) // taking back needs no grant
	wantOutcome(t, e.act("watchman_take_back", e.sid, nil), wire.StatusApplied, "")
	if e.armings() != 0 || e.scalar(`SELECT armed_by FROM watchman_takebacks WHERE session_id = ?`, e.sid) != "phone" {
		t.Fatal("the row stayed or the undo copy is missing")
	}
	// Run again (the hub stopped before it stored the outcome): applied, and
	// the undo copy of the first run stays.
	wantOutcome(t, e.act("watchman_take_back", e.sid, nil), wire.StatusApplied, "")
	if e.count(`SELECT COUNT(*) FROM watchman_takebacks`) != 1 || e.nudges != 2 {
		t.Fatalf("the repeat touched the undo copy or ran effects (%d nudges)", e.nudges)
	}

	e.grant(true, true)
	wantOutcome(t, e.act("watchman_undo_take_back", e.sid, nil), wire.StatusApplied, "")
	if e.armings() != 1 || e.nudges != 3 {
		t.Fatalf("armings %d, nudges %d after Undo", e.armings(), e.nudges)
	}
	// A second Undo finds the session with Watchman: applied, nothing runs.
	wantOutcome(t, e.act("watchman_undo_take_back", e.sid, nil), wire.StatusApplied, "")
	if e.nudges != 3 {
		t.Fatal("the repeated Undo ran effects")
	}
}

func TestHubWatchmanTakeBack_ArmedThroughTarget(t *testing.T) {
	e := newWatchmanEnv(t)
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
	e := newWatchmanEnv(t)
	e.handOver()
	wantOutcome(t, e.act("watchman_take_back", e.sid, nil), wire.StatusApplied, "")
	err := e.db.WithTx(func(tx *sql.Tx) error {
		return db.SaveWatchmanTakebackTx(tx, e.sid, db.WatchmanTakeback{Scope: "session", RefID: e.sid, ArmedBy: "phone",
			TakenAt: time.Now().Add(-db.WatchmanTakebackKeep - time.Second)})
	})
	if err != nil {
		t.Fatal(err)
	}
	wantCode(t, e.act("watchman_undo_take_back", e.sid, nil), "too_late")
	if e.armings() != 0 {
		t.Fatal("armed again")
	}
}

func TestHubWatchmanGoalSet_OriginPhoneAndStale(t *testing.T) {
	e := newWatchmanEnv(t)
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
	e := newWatchmanEnv(t)
	for kind, want := range map[string]string{
		"watchman_hand_over": "permissions", "watchman_undo_take_back": "permissions", "watchman_goal_set": "typing",
		"watchman_take_back": "", "watchman_goal_draft": "", "watchman_unknown": "never",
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
	if len(watchmanGrants) != 5 {
		t.Errorf("%d kinds in watchmanGrants", len(watchmanGrants))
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
	e := newWatchmanEnv(t)
	r := e.request("watchman_hand_over", &e.sid, goalOf(0, 0)) // sent with the grant
	e.grant(true, false)
	wantOutcome(t, e.h.watchmanKinds()["watchman_hand_over"](context.Background(), r), wire.StatusFailed, reasonNotPermitted)
	e.wantNothingWritten()
}

// A hand-over whose effects outlive the deadline is held, not failed: it runs
// on, and the phone gets its real outcome late.
func TestHubWatchmanHandOver_LateOutcome(t *testing.T) {
	e := newWatchmanEnv(t)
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
