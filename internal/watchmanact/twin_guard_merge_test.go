package watchmanact

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/askanswer"
	"watchtower/internal/db"
	"watchtower/internal/watchman"
)

// mergeCheckEnv is a guardEnv whose bench folder is a checkout of acme/x with
// pull request 48 open, green and without conflicts.
type mergeCheckEnv struct {
	*guardEnv
	origin string
	pr     map[string]any // `gh pr view` of the check's first read
	later  string         // the head the second read sees; "" the same
	base   string         // the base the second read sees; "" the same
	gh     func()         // runs before each gh call
	err    error          // of every gh call
	reads  int
}

func newMergeCheckEnv(t *testing.T) *mergeCheckEnv {
	t.Helper()
	e := &mergeCheckEnv{guardEnv: newGuardEnv(t), origin: "git@github.com:acme/x.git"} // leak-check:allow: test git remote URL, not an email
	e.pr = map[string]any{"number": 48, "state": "OPEN", "title": "Add the export", "headRefOid": headOne, "baseRefName": "main",
		"mergeable": "MERGEABLE", "statusCheckRollup": []any{ciRun("COMPLETED", "SUCCESS")}}
	e.twin.d.Run = e.run48
	e.decideFn = func(context.Context, watchman.Item) (watchman.Decision, error) {
		t.Error("no model takes part in the check of a merge")
		return watchman.Decision{}, errors.New("no model")
	}
	return e
}

func ciRun(status, conclusion string) map[string]any {
	return map[string]any{"__typename": "CheckRun", "name": "Go", "status": status, "conclusion": conclusion}
}

// manyRuns is a list of checks that may be cut, the last with conclusion.
func manyRuns(conclusion string) []any {
	runs := make([]any, rollupLimit)
	for i := range runs {
		runs[i] = ciRun("COMPLETED", "SUCCESS")
	}
	runs[len(runs)-1] = ciRun("COMPLETED", conclusion)
	return runs
}

func (e *mergeCheckEnv) run48(_ context.Context, _, name string, args ...string) ([]byte, error) {
	line := name + " " + strings.Join(args, " ")
	if strings.HasPrefix(line, "git config --get-regexp ") {
		return []byte("remote.origin.url " + e.origin + "\n"), nil
	}
	if name == "gh" && e.gh != nil {
		e.gh()
	}
	switch {
	case e.err != nil:
		return nil, e.err
	case strings.HasPrefix(line, "gh pr view 48 -R acme/x "):
		e.reads++
		pr := map[string]any{}
		for k, v := range e.pr {
			pr[k] = v
		}
		if e.later != "" && !strings.Contains(line, "statusCheckRollup") {
			pr["headRefOid"] = e.later
		}
		if e.base != "" && !strings.Contains(line, "statusCheckRollup") {
			pr["baseRefName"] = e.base
		}
		return json.Marshal(pr)
	case strings.HasPrefix(line, "gh repo view acme/x "):
		return []byte(`{"mergeCommitAllowed":false,"squashMergeAllowed":true,"rebaseMergeAllowed":true,"defaultBranchRef":{"name":"main"}}`), nil
	}
	return nil, fmt.Errorf("unexpected command: %s", line)
}

// merge queues a check of the agent's merge as the hook does.
func (e *mergeCheckEnv) merge(repo string) int64 {
	e.t.Helper()
	id, inserted, err := e.db.QueueGuardCheck(db.GuardCall{WorkbenchID: e.wb, SessionID: e.session, Key: "check", Text: "gh pr merge 48",
		Question: "main_ref — Bash: gh pr merge 48", Limit: "main_ref", MergePR: &db.GuardPR{Repo: repo, Number: 48}}, e.clock())
	e.must(err)
	require.True(e.t, inserted)
	return id
}

func (e *mergeCheckEnv) set(value string) {
	e.t.Helper()
	_, err := db.SetWatchmanProjectSetting(e.db, e.wb, "auto_merge", value, e.clock())
	e.must(err)
}

const pinned48 = "gh pr merge 48 -R acme/x --squash --match-head-commit "

// TestWATCHMAN01_GreenMergeGetsAPassForItsHead pins WATCHMAN-01 (ask #3232):
// under auto_merge = all a green pull request without conflicts is merged on
// Watchman's pass, for the one command pinned to the head he read.
func TestWATCHMAN01_GreenMergeGetsAPassForItsHead(t *testing.T) {
	e := newMergeCheckEnv(t)
	owners := e.parkMerge("gh pr merge 48", &db.GuardPR{Repo: "acme/x", Number: 48})
	another := e.parkMerge("gh pr merge 49", &db.GuardPR{Repo: "acme/x", Number: 49})
	id := e.merge("acme/x")
	require.Equal(t, 1, e.run())

	it := e.full(id)
	wantOutcome(t, it, OutcomeAnswered)
	assert.Equal(t, []string{"allow", "watchman"}, []string{it.Choice, it.PassBy})
	assert.Equal(t, MergePassKey(pinned48+headOne), it.GuardKey, "never the call as it was made")
	assert.Equal(t, headOne, it.MergePR.Head)
	assert.Equal(t, e.clock().Add(GuardPassFor), it.PassUntil.UTC())
	assert.Equal(t, []string{"Watchman: you may merge pull request #48. Run this once within 30 minutes, exactly as written and as a command of its own: " +
		pinned48 + headOne}, e.lines())
	open := func(id int64) bool {
		ok, err := e.db.GuardStopOpen(context.Background(), id, e.clock())
		e.must(err)
		return ok
	}
	assert.False(t, open(owners), "the owner is not asked any more")
	assert.True(t, open(another))

	state, err := e.db.TakeGuardPass(e.session, []string{MergePassKey(pinned48 + headOne)}, db.GuardByWatchman, e.clock())
	e.must(err)
	assert.True(t, state.Passed)
	home, err := e.db.HomeFolderID(context.Background(), e.wb)
	e.must(err)
	merged, err := e.db.WatchmanMergedPRNumbers(context.Background(), e.wb, home)
	e.must(err)
	assert.Equal(t, map[int64]bool{48: true}, merged)
}

// TestWATCHMAN01_MergeNotGreenGetsNoPass pins WATCHMAN-01: nothing but a
// green pull request without conflicts gets a pass.
func TestWATCHMAN01_MergeNotGreenGetsNoPass(t *testing.T) {
	const wait, refuse, owner = "wait", "refuse", "owner"
	pending := []any{ciRun("IN_PROGRESS", "")}
	for name, c := range map[string]struct {
		change func(e *mergeCheckEnv)
		age    time.Duration
		repo   string
		want   string
		line   string
	}{
		"CI runs":              {change: func(e *mergeCheckEnv) { e.pr["statusCheckRollup"] = pending }, want: wait},
		"CI runs for a day":    {change: func(e *mergeCheckEnv) { e.pr["statusCheckRollup"] = pending }, age: mergeWaitMax, want: refuse, line: "did not finish within a day"},
		"CI is red":            {change: func(e *mergeCheckEnv) { e.pr["statusCheckRollup"] = []any{ciRun("COMPLETED", "FAILURE")} }, want: refuse, line: "Fix it, push"},
		"no CI yet":            {change: func(e *mergeCheckEnv) { e.pr["statusCheckRollup"] = nil }, want: wait},
		"no CI at all":         {change: func(e *mergeCheckEnv) { e.pr["statusCheckRollup"] = nil }, age: mergeGrace, want: owner},
		"a conflict":           {change: func(e *mergeCheckEnv) { e.pr["mergeable"] = "CONFLICTING" }, want: refuse, line: "conflicts with main"},
		"mergeable unknown":    {change: func(e *mergeCheckEnv) { e.pr["mergeable"] = "UNKNOWN" }, want: wait},
		"unknown for a day":    {change: func(e *mergeCheckEnv) { e.pr["mergeable"] = "UNKNOWN" }, age: mergeWaitMax, want: refuse, line: "can be merged"},
		"a draft":              {change: func(e *mergeCheckEnv) { e.pr["isDraft"] = true }, want: refuse, line: "is a draft"},
		"merged already":       {change: func(e *mergeCheckEnv) { e.pr["state"] = "MERGED" }, want: refuse, line: "is merged already"},
		"still learning":       {change: func(e *mergeCheckEnv) { e.unlearn(false) }, want: owner, line: "still learning"},
		"too many checks":      {change: func(e *mergeCheckEnv) { e.pr["statusCheckRollup"] = manyRuns("SUCCESS") }, want: owner, line: "more CI checks"},
		"too many, one is red": {change: func(e *mergeCheckEnv) { e.pr["statusCheckRollup"] = manyRuns("FAILURE") }, want: refuse, line: "Fix it, push"},
		"a fork":               {change: func(e *mergeCheckEnv) { e.pr["isCrossRepository"] = true }, want: owner, line: "from a fork"},
		"another repository":   {repo: "other/y", want: owner, line: "other/y is no repository of this workbench"},
		"another host":         {change: func(e *mergeCheckEnv) { e.origin = "git@git.example.com:acme/x.git" }, want: owner}, // leak-check:allow: test git remote URL, not an email
		"auto_merge umbrella":  {change: func(e *mergeCheckEnv) { e.set("umbrella") }, want: owner, line: "does not cover it"},
		"auto_merge off":       {change: func(e *mergeCheckEnv) { e.set("off") }, want: owner, line: "does not cover it"},
		"retargeted meanwhile": {change: func(e *mergeCheckEnv) { e.base = "release" }, want: wait},
		"pushed between reads": {change: func(e *mergeCheckEnv) { e.later = headTwo }, want: wait},
	} {
		t.Run(name, func(t *testing.T) {
			e := newMergeCheckEnv(t)
			if c.change != nil {
				c.change(e)
			}
			if c.repo == "" {
				c.repo = "acme/x"
			}
			id := e.merge(c.repo)
			e.pass(c.age)
			require.Equal(t, 1, e.run())
			it := e.full(id)
			assert.Empty(t, it.PassBy)
			assert.Nil(t, it.PassUntil)
			if c.want == wait {
				assert.Equal(t, "queued", it.State)
				assert.Zero(t, it.Attempts, "a wait spends no attempt")
				assert.Empty(t, e.lines())
				return
			}
			require.Len(t, e.lines(), 1)
			assert.Contains(t, e.lines()[0], c.line)
			if c.want == refuse {
				wantOutcome(t, it, OutcomeAnswered)
				assert.Equal(t, "deny", it.Choice)
				assert.Empty(t, e.ownerItems())
				return
			}
			wantOutcome(t, it, OutcomeParked)
			assert.Equal(t, "main_ref", it.ParkReason)
			assert.Equal(t, "gh pr merge 48", it.GuardText, "the owner sees the call")
			assert.Equal(t, []string{it.Question}, e.ownerItems())
			open, err := e.db.GuardStopOpen(context.Background(), id, e.clock())
			e.must(err)
			assert.True(t, open)
		})
	}
}

// CI that ends while the check waits is seen by a later pass, also of a
// restarted daemon: the check is a row.
func TestGuardMergeCheck_WaitsForCI(t *testing.T) {
	e := newMergeCheckEnv(t)
	e.pr["statusCheckRollup"] = []any{ciRun("QUEUED", "")}
	id := e.merge("acme/x")
	require.Equal(t, 1, e.run())
	assert.Zero(t, e.run(), "not before its time")
	e.pr["statusCheckRollup"] = []any{ciRun("COMPLETED", "SUCCESS")}
	e.pass(ciDefer)
	require.Equal(t, 1, e.run())
	assert.Equal(t, "watchman", e.full(id).PassBy)
	assert.Len(t, e.lines(), 1)
}

func TestGuardMergeCheck_GitHubFails(t *testing.T) {
	e := newMergeCheckEnv(t)
	e.err = errors.New("HTTP 502")
	id := e.merge("acme/x")
	for i := 1; i < MaxAttempts; i++ {
		require.Equal(t, 1, e.run())
		require.Equal(t, "queued", e.full(id).State)
		require.Equal(t, i, e.full(id).Attempts)
		e.pass(guardMergeSoon)
	}
	require.Equal(t, 1, e.run())
	it := e.full(id)
	wantOutcome(t, it, OutcomeAnswered)
	assert.Equal(t, "deny", it.Choice)
	assert.Empty(t, it.PassBy)
	assert.Contains(t, it.Error, "502")
	require.Len(t, e.lines(), 1)
	assert.Contains(t, e.lines()[0], "could not read pull request #48")
	assert.Empty(t, e.ownerItems())
}

// Only failures in a row end the check: a read that works clears the earlier.
func TestGuardMergeCheck_FailuresInARow(t *testing.T) {
	e := newMergeCheckEnv(t)
	e.pr["statusCheckRollup"] = []any{ciRun("QUEUED", "")}
	id := e.merge("acme/x")
	for range MaxAttempts + 1 {
		e.err = errors.New("HTTP 502")
		require.Equal(t, 1, e.run())
		e.pass(guardMergeSoon)
		e.err = nil
		require.Equal(t, 1, e.run())
		it := e.full(id)
		require.Equal(t, "queued", it.State)
		require.Zero(t, it.Attempts)
		e.pass(ciDefer)
	}
}

// The daemon stops in the middle of the read: the check waits as it was, and
// the next daemon answers it.
func TestGuardMergeCheck_StoppingDaemonReleases(t *testing.T) {
	e := newMergeCheckEnv(t)
	id := e.merge("acme/x")
	ctx, cancel := context.WithCancel(context.Background())
	e.gh = cancel
	e.err = context.Canceled
	e.twin.RunOnce(ctx)
	e.twin.Wait()
	it := e.full(id)
	assert.Equal(t, "queued", it.State)
	assert.Zero(t, it.Attempts)
	assert.Empty(t, e.lines())

	e.gh, e.err = nil, nil
	e.pass(ReleaseBackoff)
	require.Equal(t, 1, e.run())
	assert.Equal(t, "watchman", e.full(id).PassBy)
}

// A line that reached no session is typed later with the same command.
func TestGuardMergeCheck_LostLineKeepsItsCommand(t *testing.T) {
	e := newMergeCheckEnv(t)
	e.port.outcome = askanswer.DeliverNoSession
	id := e.merge("acme/x")
	require.Equal(t, 1, e.run())
	require.Equal(t, askanswer.DeliveryNoSession, e.full(id).Delivery)
	lost, err := e.db.UntoldGuardAnswers(e.session, e.clock())
	e.must(err)
	require.Len(t, lost, 1)
	require.NotNil(t, lost[0].MergePR)
	assert.Contains(t, guardMergeLine(*lost[0].MergePR), ": "+pinned48+headOne)
}

// A pass that ran out before its line was typed is not given again: CI may
// have changed. The agent hears once that it has to run the merge again.
func TestGuardMergeCheck_LostPassIsNotRenewed(t *testing.T) {
	e := newMergeCheckEnv(t)
	e.port.outcome = askanswer.DeliverNoSession
	id := e.merge("acme/x")
	require.Equal(t, 1, e.run())
	until := *e.full(id).PassUntil
	e.pass(GuardPassFor + time.Second)
	text, told := e.twin.lostGuardAnswers(e.session, e.clock())
	assert.Equal(t, " "+guardMergeAgainLine(db.GuardPR{Number: 48}), text)
	assert.Equal(t, until, *e.full(id).PassUntil)
	told(askanswer.DeliveryTyped)
	text, _ = e.twin.lostGuardAnswers(e.session, e.clock())
	assert.Empty(t, text)
}

// The owner turns auto_merge off while GitHub is read: no pass, and the
// next look makes the check his stop. The stop he had stays open.
func TestWATCHMAN01_SettingChangedDuringTheCheck(t *testing.T) {
	e := newMergeCheckEnv(t)
	owners := e.parkMerge("gh pr merge 48", &db.GuardPR{Repo: "acme/x", Number: 48})
	id := e.merge("acme/x")
	e.gh = func() { e.set("off") }
	require.Equal(t, 1, e.run())
	assert.Equal(t, "queued", e.full(id).State)
	open, err := e.db.GuardStopOpen(context.Background(), owners, e.clock())
	e.must(err)
	assert.True(t, open)
	e.pass(ReleaseBackoff)
	require.Equal(t, 1, e.run())
	wantOutcome(t, e.full(id), OutcomeParked)
	assert.Empty(t, e.full(id).PassBy)
}

// CI of the same head turns red after the pass: the check that sees it ends
// the pass.
func TestWATCHMAN01_ARefusalEndsTheEarlierPass(t *testing.T) {
	e := newMergeCheckEnv(t)
	first := e.merge("acme/x")
	require.Equal(t, 1, e.run())
	require.NotNil(t, e.full(first).PassUntil)
	e.pr["statusCheckRollup"] = []any{ciRun("COMPLETED", "FAILURE")}
	second := e.merge("acme/x")
	require.Equal(t, 1, e.run())
	require.Equal(t, "deny", e.full(second).Choice)
	state, err := e.db.TakeGuardPass(e.session, []string{MergePassKey(pinned48 + headOne)}, db.GuardByWatchman, e.clock())
	e.must(err)
	assert.False(t, state.Passed)
}

// TestSubSession_MergeCheckThroughParentGoesToTheOwner: a sub-session covered
// only through its parent gets no pass for a merge into the default branch
// (spec 4.3a, D34), whether the right was missing before the check or went
// while GitHub was read.
func TestSubSession_MergeCheckThroughParentGoesToTheOwner(t *testing.T) {
	disown := func(e *mergeCheckEnv, sub int64) {
		_, err := e.db.Exec(`DELETE FROM watchman_arming WHERE scope = 'session' AND ref_id = ?`, sub)
		e.must(err)
	}
	setup := func(t *testing.T) (e *mergeCheckEnv, sub, id int64) {
		e = newMergeCheckEnv(t)
		sub, _ = e.throughParent("claude")
		e.session = sub
		id = e.merge("acme/x")
		return e, sub, id
	}
	t.Run("never in its own right", func(t *testing.T) {
		e, _, id := setup(t)
		require.Equal(t, 1, e.run())
		it := e.full(id)
		wantOutcome(t, it, OutcomeParked)
		assert.Contains(t, it.Rationale, "through its parent")
		assert.Nil(t, it.PassUntil)
		assert.Zero(t, e.reads, "GitHub is not asked")
	})
	t.Run("the right goes during the check", func(t *testing.T) {
		e, sub, id := setup(t)
		e.must(e.db.UpsertWatchmanArming(db.WatchmanArming{Scope: "session", RefID: sub, ArmedAt: time.Now(), ArmedBy: "cli"}))
		e.gh = func() { disown(e, sub) }
		e.run()
		assert.Nil(t, e.full(id).PassUntil, "no pass")
		e.pass(time.Hour)
		e.run()
		wantOutcome(t, e.full(id), OutcomeParked)
	})
	t.Run("in its own right", func(t *testing.T) {
		e, sub, id := setup(t)
		e.must(e.db.UpsertWatchmanArming(db.WatchmanArming{Scope: "session", RefID: sub, ArmedAt: time.Now(), ArmedBy: "cli"}))
		require.Equal(t, 1, e.run())
		assert.Equal(t, "allow", e.full(id).Choice)
	})
}
