package watchmanact

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/watchmangoal"
)

// reached runs one pass in which the model calls every criterion met, and
// reports whether that reached the goal.
func (e *judgeEnv) reached() bool {
	e.t.Helper()
	e.setDue(e.clock)
	require.NoError(e.t, e.pass())
	g := e.goal()
	assert.Equal(e.t, []string{"met", "met"}, verdicts(g))
	assert.Equal(e.t, g.ReachedAt != nil, len(e.reports()) > 0, "a report comes with reached_at")
	assert.Equal(e.t, g.ReachedAt != nil, len(e.notified) > 0)
	return g.ReachedAt != nil
}

func (e *judgeEnv) status(task int64, status string) {
	e.t.Helper()
	e.exec(`UPDATE targets SET status = ? WHERE id = ?`, status, task)
}

func (e *judgeEnv) round(head, status, outcome string) {
	e.t.Helper()
	e.exec(`INSERT INTO review_rounds (project_id, session_id, folder_root, base_sha, tree_sha, status, outcome, head_sha) VALUES (?, ?, ?, 'b', 't', ?, ?, ?)`,
		e.wb, e.session, e.dir, status, outcome, head)
}

func TestGoalReached_AutoMergeOff(t *testing.T) {
	e := newJudgeEnv(t)
	e.task("done")
	task := e.task("in_review")
	e.exec(`UPDATE targets SET branch = 'task/export' WHERE id = ?`, task)
	assert.False(t, e.reached(), "in review without a PR")
	e.gh.pr = openPR("h1")
	assert.False(t, e.reached(), "no review yet")
	e.round("h1", "sent", "changes")
	assert.False(t, e.reached(), "changes asked for")
	e.round("h1", "sent", "approved")
	e.gh.pr = openPR("h2")
	assert.False(t, e.reached(), "the PR moved after the approval")
	e.gh.pr = openPR("h1")
	e.round("h1", "open", "")
	assert.False(t, e.reached(), "a newer round is open")
	e.exec(`DELETE FROM review_rounds WHERE status = 'open'`)
	require.True(t, e.reached(), "in review, an open PR, converged")
	assert.Contains(t, e.reports()[0], "#7")
}

// The report's key carries when the goal was handed over: the arming rows
// are gone once it is reached.
func TestGoalReached_KeyCarriesTheHandOverStart(t *testing.T) {
	e := newJudgeEnv(t)
	armed := time.Date(2026, 12, 10, 5, 35, 0, 0, time.UTC)
	e.must(e.db.UpsertWatchmanArming(db.WatchmanArming{Scope: "session", RefID: e.session, ArmedAt: armed, ArmedBy: "cli"}))
	e.task("done")
	require.True(t, e.reached())
	var key string
	e.must(e.db.QueryRow(`SELECT client_key FROM chat_messages WHERE client_key LIKE 'watchman:reached:%'`).Scan(&key))
	assert.Regexp(t, `^watchman:reached:\d+:\d+:`+strconv.FormatInt(armed.Unix(), 10)+`$`, key)
	assert.Zero(t, e.count(`SELECT COUNT(*) FROM watchman_arming`), "the rows that held the start are gone")
	assert.Zero(t, handedSince(nil))
}

func TestGoalReached_ReviewedTaskNeedsModeOff(t *testing.T) {
	e := newJudgeEnv(t)
	e.autoMerge("umbrella")
	task := e.task("in_review")
	e.exec(`UPDATE targets SET branch = 'task/export' WHERE id = ?`, task)
	e.gh.pr = openPR("h1")
	e.round("h1", "sent", "approved")
	assert.False(t, e.reached())
}

func TestGoalReached_Umbrella(t *testing.T) {
	e := newJudgeEnv(t)
	e.autoMerge("umbrella")
	e.exec(`UPDATE targets SET branch = 'feature/export' WHERE id = ?`, e.target)
	task := e.task("in_progress")
	e.gh.pr = openPR("h1")
	assert.False(t, e.reached())
	e.status(task, "done")
	require.True(t, e.reached(), "the umbrella's PR may stay open")
	assert.Contains(t, e.reports()[0], "feature/export")
}

func TestGoalReached_All(t *testing.T) {
	e := newJudgeEnv(t)
	e.autoMerge("all")
	e.exec(`UPDATE targets SET branch = 'feature/export' WHERE id = ?`, e.target)
	e.task("done")
	assert.False(t, e.reached(), "no PR for the umbrella")
	e.gh.pr = openPR(e.commit)
	assert.False(t, e.reached(), "the umbrella's PR is open")
	e.gh.pr.State = "MERGED"
	e.gh.remote = "newer"
	assert.False(t, e.reached(), "work came after the merge")
	e.gh.remote = ""
	e.gh.pr.BaseRef = "release"
	assert.False(t, e.reached(), "merged into another branch")
	e.gh.pr.BaseRef = "main"
	require.True(t, e.reached())
	assert.Contains(t, e.reports()[0], "Nothing is left to merge")
}

// GitHub does not answer: the run fails before the model call and is tried
// again, it never settles the goal as "not reached" for good.
func TestGoalReached_GitHubDownKeepsTheGoalDue(t *testing.T) {
	e := newJudgeEnv(t)
	e.autoMerge("all")
	e.exec(`UPDATE targets SET branch = 'feature/export' WHERE id = ?`, e.target)
	e.task("done")
	e.gh.listErr = errors.New("offline")
	require.Error(t, e.pass())
	assert.Empty(t, e.users)
	g := e.goal()
	assert.NotNil(t, g.JudgeDueAt)
	assert.Equal(t, 1, g.JudgeFailures)
}

func TestGoalReached_DismissedCountsBlockedHolds(t *testing.T) {
	for _, mode := range []string{"off", "umbrella", "all"} {
		t.Run(mode, func(t *testing.T) {
			e := newJudgeEnv(t)
			e.autoMerge(mode)
			e.task("done")
			task := e.task("blocked")
			for _, s := range []string{"blocked", "snoozed", "todo", "in_progress"} {
				e.status(task, s)
				assert.False(t, e.reached(), s)
			}
			e.status(task, "dismissed")
			assert.True(t, e.reached())
		})
	}
}

func TestGoalReached_SetsReachedAt(t *testing.T) {
	e := newJudgeEnv(t)
	require.True(t, e.reached())
	g := e.goal()
	assert.Equal(t, e.clock.UTC(), *g.ReachedAt)
	assert.Nil(t, g.JudgeDueAt)
	// A reached goal is not judged again until the owner edits it.
	calls := len(e.users)
	e.must(e.db.UpdateTargetStatus(int(e.target), "done"))
	assert.Nil(t, e.goal().JudgeDueAt)
	require.NoError(t, e.pass())
	assert.Len(t, e.users, calls)
}

func TestGoalReached_OneCriterionOpenHolds(t *testing.T) {
	e := newJudgeEnv(t)
	e.says(e.mark(0, "met", "", ev{Kind: "commit", Ref: e.commit}), e.mark(1, "open", ""))
	require.NoError(t, e.pass())
	assert.Nil(t, e.goal().ReachedAt)
	assert.Empty(t, e.notified)
}

func TestGoalReached_TaskReopenedMidRunHolds(t *testing.T) {
	e := newJudgeEnv(t)
	task := e.task("done")
	raw := e.allMet()
	e.reply = func(context.Context) (string, error) { e.status(task, "in_progress"); return raw, nil }
	require.NoError(t, e.pass())
	g := e.goal()
	assert.Equal(t, []string{"met", "met"}, verdicts(g))
	assert.Nil(t, g.ReachedAt)
	assert.NotNil(t, g.JudgeDueAt)
	assert.Equal(t, 1, e.armedRows())
}

// The verdicts answer for the task list the run read: another one is judged
// again before the goal can end, whichever writer changed it.
func TestGoalReached_TaskListChangedMidRunHolds(t *testing.T) {
	for name, tc := range map[string]struct {
		change func(e *judgeEnv, done, extra int64)
		tasks  int // the goal's tasks after it
	}{
		// The list differs and the trigger fired.
		"moved out": {tasks: 1, change: func(e *judgeEnv, _, extra int64) {
			e.must(e.db.WithTx(func(tx *sql.Tx) error { return e.db.MoveWorkbenchTargetTx(tx, e.wb, extra, sql.NullInt64{}) }))
		}},
		"deleted": {tasks: 1, change: func(e *judgeEnv, _, extra int64) {
			e.must(e.db.DeleteTarget(int(extra)))
		}},
		// A write past the triggers: only the list tells.
		"list only": {tasks: 1, change: func(e *judgeEnv, _, extra int64) {
			e.exec(`UPDATE targets SET parent_id = NULL WHERE id = ?`, extra)
		}},
		// The list reads the same again: only the trigger tells.
		"trigger only": {tasks: 2, change: func(e *judgeEnv, done, _ int64) {
			e.must(e.db.UpdateTargetStatus(int(done), "in_progress"))
			e.must(e.db.UpdateTargetStatus(int(done), "done"))
		}},
	} {
		t.Run(name, func(t *testing.T) {
			e := newJudgeEnv(t)
			// The triggers stamp the real time, as in TestJudge_TriggerMidRunStaysDue.
			e.clock = time.Now()
			e.setDue(e.clock)
			done, extra := e.task("done"), e.task("done")
			raw := e.allMet()
			e.reply = func(context.Context) (string, error) { tc.change(e, done, extra); return raw, nil }
			require.NoError(t, e.pass())

			tasks, err := db.WatchmanGoalTasks(context.Background(), e.db, e.target)
			require.NoError(t, err)
			require.Len(t, tasks, tc.tasks)
			g := e.goal()
			assert.Equal(t, []string{"met", "met"}, verdicts(g))
			assert.Nil(t, g.ReachedAt)
			require.NotNil(t, g.JudgeDueAt, "judged again on the new list")
			assert.Empty(t, e.reports())
			assert.Equal(t, 1, e.armedRows())

			// The next run reads the new list and ends the goal.
			e.reply = nil
			assert.True(t, e.reached())
		})
	}
}

func (e *judgeEnv) armedRows() int { return e.count(`SELECT count(*) FROM watchman_arming`) }

func TestGoalReached_UndoRearmWins(t *testing.T) {
	e := newJudgeEnv(t)
	raw := e.allMet()
	e.reply = func(context.Context) (string, error) {
		// Take back and Undo while the judge works: armed again, later.
		e.disarm()
		e.must(e.db.UpsertWatchmanArming(db.WatchmanArming{Scope: "session", RefID: e.session, ArmedAt: time.Now().Add(time.Second), ArmedBy: "owner"}))
		return raw, nil
	}
	require.NoError(t, e.pass())
	assert.NotNil(t, e.goal().ReachedAt)
	assert.Equal(t, 1, e.armedRows(), "the owner's newer arming stays")
	assert.Zero(t, e.synced)
}

func (e *judgeEnv) newSession(target int64) int64 {
	e.t.Helper()
	res, err := e.db.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path, agent_session_id, target_id)
		VALUES (?, 'claude', 'another', '/tmp/acme2', 'uuid2', ?)`, e.wb, target)
	e.must(err)
	id, _ := res.LastInsertId()
	return id
}

// otherTarget is a target outside the goal's tree.
func (e *judgeEnv) otherTarget() int64 {
	e.t.Helper()
	res, err := e.db.Exec(`INSERT INTO targets (text, level, custom_label, period_start, period_end, source_type, project_id)
		VALUES ('Other', 'custom', 'project', '2026-12-01', '2026-12-01', 'chat', ?)`, e.wb)
	e.must(err)
	id, _ := res.LastInsertId()
	return id
}

func (e *judgeEnv) armRow(scope string, id int64) {
	e.t.Helper()
	e.must(e.db.UpsertWatchmanArming(db.WatchmanArming{Scope: scope, RefID: id, ArmedAt: time.Now(), ArmedBy: "owner"}))
}

func TestGoalReached_DisarmsEverySessionOfTarget(t *testing.T) {
	e := newJudgeEnv(t)
	e.armRow("session", e.newSession(e.target))
	e.armRow("session", e.newSession(e.task("done")))
	foreign := e.newSession(e.otherTarget())
	e.armRow("session", foreign)
	require.True(t, e.reached())
	rows, err := e.db.ListWatchmanArming()
	require.NoError(t, err)
	require.Len(t, rows, 1, "only the other target's session stays armed")
	assert.Equal(t, foreign, rows[0].RefID)
	assert.Equal(t, 1, e.synced)
}

// A session moved to another target while the judge works takes its hand-over
// along: that arming is the other target's now.
func TestGoalReached_ReboundSessionStaysArmed(t *testing.T) {
	e := newJudgeEnv(t)
	moved := e.newSession(e.target)
	e.armRow("session", moved)
	other := e.otherTarget()
	raw := e.allMet()
	e.reply = func(context.Context) (string, error) {
		e.exec(`UPDATE terminal_sessions SET target_id = ? WHERE id = ?`, other, moved)
		return raw, nil
	}
	require.NoError(t, e.pass())
	require.NotNil(t, e.goal().ReachedAt)
	rows, err := e.db.ListWatchmanArming()
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Equal(t, moved, rows[0].RefID)
}

// A new review round of the task opens while the judge works.
func TestGoalReached_ReviewReopenedMidRunHolds(t *testing.T) {
	e := newJudgeEnv(t)
	task := e.task("in_review")
	e.exec(`UPDATE targets SET branch = 'task/export' WHERE id = ?`, task)
	e.gh.pr = openPR("h1")
	e.round("h1", "sent", "approved")
	raw := e.allMet()
	e.reply = func(context.Context) (string, error) { e.round("h1", "open", ""); return raw, nil }
	require.NoError(t, e.pass())
	g := e.goal()
	assert.Equal(t, []string{"met", "met"}, verdicts(g))
	assert.Nil(t, g.ReachedAt)
	assert.NotNil(t, g.JudgeDueAt)
	assert.Empty(t, e.reports())
}

// Work handed over through a target above stays Watchman's: the report does
// not say it is the owner's again.
func TestGoalReached_ArmedAboveReportsItStays(t *testing.T) {
	e := newJudgeEnv(t)
	above := e.otherTarget()
	e.exec(`UPDATE targets SET parent_id = ? WHERE id = ?`, above, e.target)
	e.disarm()
	e.armRow("target", above)
	require.True(t, e.reached())
	assert.Equal(t, 1, e.armedRows())
	assert.NotContains(t, e.reports()[0], "yours again")
	assert.Contains(t, e.reports()[0], "still handed to me")
}

// Handed over only through a target above: the report's start is that
// target's arming, which reaching the goal leaves in place.
func TestGoalReached_KeyCarriesTheCoveringAncestorsStart(t *testing.T) {
	e := newJudgeEnv(t)
	above := e.otherTarget()
	e.exec(`UPDATE targets SET parent_id = ? WHERE id = ?`, above, e.target)
	e.disarm()
	armed := time.Date(2026, 12, 10, 5, 35, 0, 0, time.UTC)
	e.must(e.db.UpsertWatchmanArming(db.WatchmanArming{Scope: "target", RefID: above, ArmedAt: armed, ArmedBy: "cli"}))
	e.task("done")
	require.True(t, e.reached())
	var key string
	e.must(e.db.QueryRow(`SELECT client_key FROM chat_messages WHERE client_key LIKE 'watchman:reached:%'`).Scan(&key))
	assert.Regexp(t, `^watchman:reached:\d+:\d+:`+strconv.FormatInt(armed.Unix(), 10)+`$`, key)
}

// The target above is taken back and armed again while the judge works: the
// report's start is the hand-over the judge saw, not the newer one.
func TestGoalReached_KeyCarriesTheAncestorsStartAsJudged(t *testing.T) {
	e := newJudgeEnv(t)
	above := e.otherTarget()
	e.exec(`UPDATE targets SET parent_id = ? WHERE id = ?`, above, e.target)
	e.disarm()
	armed := time.Date(2026, 12, 10, 5, 35, 0, 0, time.UTC)
	e.must(e.db.UpsertWatchmanArming(db.WatchmanArming{Scope: "target", RefID: above, ArmedAt: armed, ArmedBy: "cli"}))
	e.task("done")
	raw := e.allMet()
	e.reply = func(context.Context) (string, error) {
		e.exec(`DELETE FROM watchman_arming`)
		e.must(e.db.UpsertWatchmanArming(db.WatchmanArming{Scope: "target", RefID: above, ArmedAt: armed.Add(time.Hour), ArmedBy: "owner"}))
		return raw, nil
	}
	require.True(t, e.reached())
	var key string
	e.must(e.db.QueryRow(`SELECT client_key FROM chat_messages WHERE client_key LIKE 'watchman:reached:%'`).Scan(&key))
	assert.Regexp(t, `^watchman:reached:\d+:\d+:`+strconv.FormatInt(armed.Unix(), 10)+`$`, key)
}

func TestGoalReached_DisarmsTargetScopeRow(t *testing.T) {
	e := newJudgeEnv(t)
	e.armRow("target", e.target)
	require.True(t, e.reached())
	assert.Zero(t, e.armedRows())
}

// TestWATCHMAN08_GoalReachedDisarmsOnly pins WATCHMAN-08: reaching a goal
// hands the arming back and reports; it merges nothing and finishes nothing.
func TestWATCHMAN08_GoalReachedDisarmsOnly(t *testing.T) {
	e := newJudgeEnv(t)
	task := e.task("in_review")
	e.exec(`UPDATE targets SET branch = 'task/export' WHERE id = ?`, task)
	e.gh.pr = openPR("h1")
	e.round("h1", "sent", "approved")
	require.True(t, e.reached())
	assert.Zero(t, e.armedRows())
	for _, verb := range []string{"gh pr merge", "gh pr create", "gh pr ready", "gh pr close", "git push", "git merge "} {
		assert.Zero(t, e.gh.called(verb), verb)
	}
	assert.Equal(t, "OPEN", e.gh.pr.State)
	assert.Equal(t, 1, e.count(`SELECT count(*) FROM terminal_sessions WHERE id = ? AND finished_at IS NULL`, e.session))
	assert.Equal(t, 1, e.count(`SELECT count(*) FROM targets WHERE id = ? AND status = 'in_review'`, task))
	assert.Zero(t, e.count(`SELECT count(*) FROM watchman_items`))
	require.Len(t, e.reports(), 1)
	r := e.reports()[0]
	for _, want := range []string{"Goal reached", "Ship the export", "tests pass", "export works", e.commit[:10], "finish the session", "new goal"} {
		assert.Contains(t, r, want)
	}
}

// TestWATCHMAN04_GoalReachedHandsBack: after the goal the session is the
// owner's, so the twin leaves its next question alone.
func TestWATCHMAN04_GoalReachedHandsBack(t *testing.T) {
	e := newJudgeEnv(t)
	sub := e.addSession("claude", 0, e.session)
	require.True(t, e.reached())
	ask, item := e.question("Which database?")
	e.session = sub // and so is a sub-session's, covered through it before
	subAsk, subItem := e.question("Which driver?")
	assert.Zero(t, e.run())
	e.wantUntouched(ask, item)
	e.wantUntouched(subAsk, subItem)
	assert.Zero(t, e.decideCalls())
}

func TestGoalReached_EmptyPlanCriteriaDecide(t *testing.T) {
	e := newJudgeEnv(t)
	e.says(e.mark(0, "met", "", ev{Kind: "commit", Ref: e.commit}), e.mark(1, "not_met", "broken"))
	require.NoError(t, e.pass())
	assert.Nil(t, e.goal().ReachedAt)
	e.reply = nil
	assert.True(t, e.reached())
}

func TestGoalReached_RestoresHooks(t *testing.T) {
	r := newArmingRig(t)
	r.handOver(t)
	require.Equal(t, HooksDir(r.ws), r.hooksPath())
	var target int64
	require.NoError(t, r.d.QueryRow(`SELECT target_id FROM watchman_goals`).Scan(&target))
	g, err := watchmangoal.Get(context.Background(), r.d, target)
	require.NoError(t, err)
	gitT(t, r.work, "commit", "-q", "--allow-empty", "-m", "the work")
	gitT(t, r.work, "update-ref", "refs/remotes/origin/main", "HEAD")
	head := gitT(t, r.work, "rev-parse", "HEAD")
	e := &judgeEnv{twinEnv: &twinEnv{t: t}}
	gen := &replyGenerator{reply: e.answer(judgedCriterion{ID: g.Criteria[0].ID, Verdict: "met", Evidence: []ev{{Kind: "commit", Ref: head}}})}
	nudges := r.nudges
	gh := &fakeGH{def: "main"}
	at := time.Now().Add(time.Hour)
	require.NoError(t, RunDueJudges(context.Background(), JudgeDeps{DB: r.d, Gen: gen, Run: gh.run, Read: GitRead,
		ArmedRoots: r.deps.ArmedRoots, Sync: r.deps.Sync}, at))
	g, err = watchmangoal.Get(context.Background(), r.d, target)
	require.NoError(t, err)
	require.NotNil(t, g.ReachedAt, "%+v", g)
	assert.Empty(t, r.hooksPath())
	assert.Empty(t, r.sidecarSessions(t))
	assert.Equal(t, nudges+1, r.nudges)
	_, err = os.Stat(r.work)
	require.NoError(t, err)
}

func TestGoalReached_NotifiesAfterCommit(t *testing.T) {
	e := newJudgeEnv(t)
	deps := e.deps()
	calls := 0
	deps.Notify = func(id int64) {
		calls++
		assert.Equal(t, e.target, id)
		assert.NotNil(t, e.goal().ReachedAt, "told only after the commit")
		assert.Zero(t, e.armedRows())
	}
	// The report cannot be written: the whole end rolls back, nobody is told.
	e.exec(`CREATE TRIGGER no_chat BEFORE INSERT ON chat_messages BEGIN SELECT RAISE(ABORT, 'full'); END`)
	require.Error(t, RunDueJudges(context.Background(), deps, e.clock))
	g := e.goal()
	assert.Zero(t, calls)
	assert.Zero(t, e.synced)
	assert.Nil(t, g.ReachedAt)
	assert.Equal(t, []string{"open", "open"}, verdicts(g))
	assert.Equal(t, 1, e.armedRows())
	assert.Equal(t, 1, g.JudgeFailures)

	e.exec(`DROP TRIGGER no_chat`)
	e.setDue(e.clock)
	require.NoError(t, RunDueJudges(context.Background(), deps, e.clock))
	assert.Equal(t, 1, calls)
	e.clock = e.clock.Add(time.Hour)
	require.NoError(t, RunDueJudges(context.Background(), deps, e.clock))
	assert.Equal(t, 1, calls, "told once")
}

// The journal holds the umbrella's landing and no merge item since, yet a
// commit was pushed to the umbrella after it: the goal is not reached until
// the umbrella's head is the head the landing merged.
func TestGoalReached_PushAfterJournalLandingHolds(t *testing.T) {
	e := newJudgeEnv(t)
	e.autoMerge("all")
	e.exec(`UPDATE targets SET branch = 'feature/export' WHERE id = ?`, e.target)
	task := e.task("done")
	id, ok, err := queueItemAt(e.db, db.WatchmanItem{WorkbenchID: e.wb, SessionID: e.session, TargetID: task, Kind: "merge",
		RefKind: "round", RefID: 1, Question: "feature/export"}, e.clock)
	e.must(err)
	require.True(t, ok)
	e.exec(`UPDATE watchman_items SET state = 'done', outcome = ?, choice = 'PR #12 into main', decided_at = ? WHERE id = ?`,
		OutcomeMerged, e.clock.UTC().Format(time.RFC3339), id)
	landed := openPR("h0")
	landed.Number, landed.State = 12, "MERGED"
	e.gh.pr = landed
	e.gh.byNumber = map[int]*prRaw{12: landed}
	e.gh.remote = "h1" // pushed after the landing, no merge item for it
	assert.False(t, e.reached(), "unlanded work sits on the umbrella")
	e.gh.remote = "h0"
	require.True(t, e.reached())
}

// A task's branch is found on its session even when more than
// judgeSessionsMax newer sessions worked on the goal: the prompt's trimmed
// list does not decide whether a review converged.
func TestGoalReached_TaskBranchFromAnOldSession(t *testing.T) {
	e := newJudgeEnv(t)
	task := e.task("in_review")
	e.exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path, agent_session_id, target_id, worktree_branch, last_active_at)
		VALUES (?, 'claude', 'Task', '/tmp/acme', 'uuid-task', ?, 'task/export', '2026-01-01T00:00:00Z')`, e.wb, task)
	for i := range judgeSessionsMax + 1 {
		e.exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path, agent_session_id, target_id, last_active_at)
			VALUES (?, 'claude', 'Other', '/tmp/acme', ?, ?, '2026-12-10T00:00:00Z')`, e.wb, "uuid-"+strconv.Itoa(i), e.target)
	}
	e.exec(`UPDATE terminal_sessions SET last_active_at = '2026-12-10T00:00:00Z' WHERE id = ?`, e.session)
	e.gh.pr = openPR("h1")
	e.round("h1", "sent", "approved")
	require.True(t, e.reached(), "the oldest session still names the task's branch")
}
