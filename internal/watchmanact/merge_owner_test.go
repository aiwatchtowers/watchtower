package watchmanact

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
)

// --- auto_merge: the merge gate and the owner's merge (#2730) --------------

const ownerMergesBilling = "Watchman: Merging into feature/billing is the owner's on this project: do not merge it; the owner will."

// autoMerge stores the project's auto_merge.
func (e *mergeEnv) autoMerge(value string) {
	e.t.Helper()
	_, err := db.SetWatchmanProjectSetting(e.db, e.wb, "auto_merge", value, e.now())
	e.must(err)
}

// task puts the session's branch under the umbrella feature/billing, past the
// agent's grace.
func (e *mergeEnv) task() {
	e.t.Helper()
	root := e.umbrella()
	_, err := e.db.Exec(`UPDATE targets SET branch = 'feature/billing' WHERE id = ?`, root)
	e.must(err)
	e.advance(mergeGrace)
}

// ask stores the owner's gesture on the item.
func (e *mergeEnv) ask(ask string) {
	e.t.Helper()
	ok, err := e.db.RequestWatchmanOwnerMergeCheck(e.itemID, ask, e.now())
	e.must(err)
	require.True(e.t, ok, "the gesture %q was refused", ask)
}

// set changes the fake GitHub under its lock.
func (e *mergeEnv) set(f func(*fakeGH)) {
	e.gh.mu.Lock()
	defer e.gh.mu.Unlock()
	f(e.gh)
}

// wantAtGate asserts the item waits for the owner's merge, nothing called.
func (e *mergeEnv) wantAtGate() db.WatchmanItem {
	e.t.Helper()
	e.wantQueued(e.itemID, ownerMergeDefer)
	e.wantNoMerge()
	it := e.full(e.itemID)
	require.NotNil(e.t, it.OwnerMergeSince, "owner-merge marker")
	require.NotNil(e.t, it.OwnerMergeCard, "owner-merge card")
	assert.NotContains(e.t, it.Error, db.WatchmanMergeCallPrefix, "no merge-call mark")
	return it
}

// wantOffGate asserts none of the four owner-merge columns is set.
func (e *mergeEnv) wantOffGate() {
	e.t.Helper()
	var set int
	e.must(e.db.QueryRow(`SELECT (owner_merge_since IS NOT NULL) + (owner_merge_card IS NOT NULL) +
		(owner_merge_ask IS NOT NULL) + (owner_merge_ask_at IS NOT NULL) FROM watchman_items WHERE id = ?`, e.itemID).Scan(&set))
	assert.Zero(e.t, set, "owner-merge columns set")
}

// stoppedPR is a green PR #7 stopped at the gate under off.
func stoppedPR(t *testing.T) *mergeEnv {
	e := newMergeEnv(t)
	e.autoMerge("off")
	e.run()
	e.wantAtGate()
	e.advance(ownerMergeDefer)
	return e
}

// stoppedTask is a task branch stopped at the gate under off.
func stoppedTask(t *testing.T) *mergeEnv {
	e := newMergeEnv(t)
	e.task()
	e.autoMerge("off")
	e.run()
	e.wantAtGate()
	e.advance(ownerMergeDefer)
	return e
}

// notLanded answers "I merged it" on a stopped task with "not there yet".
func (e *mergeEnv) notLanded() {
	e.t.Helper()
	e.ask("check")
	e.run()
	it := e.wantAtGate()
	require.NotEmpty(e.t, it.OwnerMergeCard.NotLandedAt)
	e.advance(ownerMergeDefer)
}

func redCI() []rollupEntry {
	return []rollupEntry{{TypeName: "CheckRun", Name: "lint", Status: "COMPLETED", Conclusion: "FAILURE"}}
}

func TestOwnerMergeCard_PRWithCI(t *testing.T) {
	e := newMergeEnv(t)
	e.gh.pr.Title = "Add export"
	e.autoMerge("off")
	e.run()
	assert.Equal(t, db.OwnerMergeCard{PR: 7, Base: "main", Branch: "task/export", Title: "Add export", HasCI: true},
		*e.wantAtGate().OwnerMergeCard)
	assert.Empty(t, e.lines(), "the agent never merges a PR: no line")
}

func TestOwnerMergeCard_PRWithoutCI(t *testing.T) {
	e := newMergeEnv(t)
	e.gh.pr.Title, e.gh.pr.Rollup = "Add export", nil
	e.autoMerge("off")
	e.advance(mergeGrace)
	e.run()
	assert.Equal(t, db.OwnerMergeCard{PR: 7, Base: "main", Branch: "task/export", Title: "Add export"},
		*e.wantAtGate().OwnerMergeCard)
}

func TestOwnerMergeCard_Task(t *testing.T) {
	e := newMergeEnv(t)
	e.task()
	_, err := e.db.Exec(`UPDATE watchman_items SET question = 'wt/42-x' WHERE id = ?`, e.itemID)
	e.must(err)
	_, err = e.db.Exec(`UPDATE targets SET text = 'Invoice export' WHERE id = ?`, e.target)
	e.must(err)
	e.autoMerge("off")
	e.run()
	assert.Equal(t, db.OwnerMergeCard{Base: "feature/billing", Branch: "wt/42-x", Title: "Invoice export"},
		*e.wantAtGate().OwnerMergeCard)
}

// off after this item's call: the call is reconciled, not stopped.
func TestWatchmanMerge_OffAfterCallMarkReconciles(t *testing.T) {
	e := newMergeEnv(t)
	e.gh.queued = true
	e.run()
	require.Len(t, e.gh.mergeCalls(), 1)
	e.autoMerge("off")
	e.advance(ciDefer)
	e.run()
	e.wantQueued(e.itemID, ciDefer)
	e.wantOffGate()
	e.set(func(g *fakeGH) { g.pr.State = "MERGED" })
	e.advance(ciDefer)
	e.run()
	it := e.item(e.itemID)
	wantOutcome(t, it, OutcomeMerged)
	assert.Equal(t, "mc1", it.Rationale, "Watchman's own merge")
	assert.Len(t, e.gh.mergeCalls(), 1)
}

// off after another item's call on the branch: that call is reconciled first.
func TestWatchmanMerge_OffAfterOtherCallReconciles(t *testing.T) {
	e := newMergeEnv(t)
	peer, ok, err := queueItemAt(e.db, db.WatchmanItem{WorkbenchID: e.wb, SessionID: e.session, TargetID: e.target, Kind: "merge",
		RefKind: "round", RefID: 4242, Question: "task/export"}, e.now())
	e.must(err)
	require.True(t, ok)
	_, err = e.db.Exec(`UPDATE watchman_items SET state = 'done', outcome = 'parked', park_reason = ?, error = ?, approved_head = 'h1' WHERE id = ?`,
		reasonMergeStuck, mergeMark(7, e.now()), peer)
	e.must(err)
	e.autoMerge("off")
	e.set(func(g *fakeGH) { g.pr.State = "MERGED" })
	e.run()
	wantOutcome(t, e.item(peer), OutcomeMerged)
	assert.Equal(t, "mc1", e.item(peer).Rationale)
	e.wantQueued(e.itemID, ciDefer)
	e.wantOffGate()
	e.wantNoMerge()
}

// The setting flips between the gate's read and the call mark: the mark is
// refused, no merge is called, the item waits with its card.
func TestWatchmanMerge_OffAtCallMarkMakesNoCall(t *testing.T) {
	e := newMergeEnv(t)
	prev := beforeMergeCall
	beforeMergeCall = func() { e.autoMerge("off") }
	t.Cleanup(func() { beforeMergeCall = prev })
	e.run()
	assert.Equal(t, 7, e.wantAtGate().OwnerMergeCard.PR)
}

// off → on → off between two passes: the marker stayed, so the agent is not
// told a second time.
func TestWatchmanMerge_OnAgainMidWaitNoSecondLine(t *testing.T) {
	e := stoppedTask(t)
	e.autoMerge("all")
	e.autoMerge("off")
	e.run()
	e.wantAtGate()
	assert.Equal(t, []string{ownerMergesBilling}, e.lines())
}

func TestWatchmanMerge_OffNoCIDefersNotParks(t *testing.T) {
	e := newMergeEnv(t)
	e.gh.pr.Rollup = nil
	e.autoMerge("off")
	e.run()
	e.wantQueued(e.itemID, ciDefer) // CI still has its time to report
	e.wantOffGate()
	e.advance(mergeGrace)
	for range 3 {
		e.run()
		e.wantAtGate()
		e.advance(ownerMergeDefer)
	}
	// Switched back on, a repo with no CI parks as it always did.
	e.autoMerge("all")
	e.run()
	wantOutcome(t, e.item(e.itemID), OutcomeParked)
	assert.Equal(t, reasonNoCI, e.item(e.itemID).ParkReason)
	e.wantOffGate()
	e.wantNoMerge()
}

// on after the no-CI check, before the gate: never merged without CI.
func TestWatchmanMerge_NoCINeverMergedWhenSwitchedOnMidPass(t *testing.T) {
	e := newMergeEnv(t)
	e.gh.pr.Rollup = nil
	e.autoMerge("off")
	e.advance(mergeGrace)
	prev, n := beforeRoundOwed, 0
	beforeRoundOwed = func() {
		if n++; n == 2 { // the check right before the gate
			e.autoMerge("all")
		}
	}
	t.Cleanup(func() { beforeRoundOwed = prev })
	e.run()
	wantOutcome(t, e.item(e.itemID), OutcomeParked)
	assert.Equal(t, reasonNoCI, e.item(e.itemID).ParkReason)
	e.wantNoMerge()
}

func TestWatchmanMerge_OffOwnerMergedSettles(t *testing.T) {
	t.Run("PR", func(t *testing.T) {
		e := stoppedPR(t)
		e.set(func(g *fakeGH) { g.pr.State = "MERGED" })
		e.run()
		it := e.item(e.itemID)
		wantOutcome(t, it, OutcomeMerged)
		assert.Equal(t, "PR #7 into main", it.Choice)
		assert.Equal(t, "merged by the owner", it.Rationale)
		assert.NotContains(t, it.Error, db.WatchmanMergeCallPrefix)
		e.wantOffGate()
		e.wantNoMerge()
	})
	t.Run("umbrella", func(t *testing.T) {
		e := stoppedTask(t)
		e.set(func(g *fakeGH) { g.inUmb = true })
		e.run()
		it := e.item(e.itemID)
		wantOutcome(t, it, OutcomeMerged)
		assert.Equal(t, "task/export into feature/billing", it.Choice)
		assert.Equal(t, "merged by the owner", it.Rationale)
		assert.Equal(t, "done", e.targetStatus(e.target))
		e.wantOffGate()
	})
}

func TestWatchmanMerge_OnAgainMerges(t *testing.T) {
	e := stoppedPR(t)
	e.autoMerge("all")
	e.run()
	it := e.item(e.itemID)
	wantOutcome(t, it, OutcomeMerged)
	assert.Equal(t, "mc1", it.Rationale)
	assert.Len(t, e.gh.mergeCalls(), 1)
	e.wantOffGate()
}

func TestWatchmanMerge_OffTellsAgentNotToMergeOnce(t *testing.T) {
	e := stoppedTask(t)
	e.run()
	it := e.wantAtGate()
	assert.Equal(t, []string{ownerMergesBilling}, e.lines())
	assert.Empty(t, it.FixHead)
	assert.Zero(t, it.FixRequests)
}

func TestWatchmanMerge_OffStillFixesCI(t *testing.T) {
	e := newMergeEnv(t)
	e.autoMerge("off")
	e.gh.pr.Rollup = redCI()
	e.run()
	it := e.full(e.itemID)
	assert.Equal(t, "waiting_fix", it.State)
	assert.Equal(t, "h1", it.FixHead)
	assert.Len(t, e.lines(), 1)
	e.wantOffGate()
}

func TestWatchmanMerge_UmbrellaModeStopsAtMain(t *testing.T) {
	t.Run("PR into main", func(t *testing.T) {
		e := newMergeEnv(t)
		e.autoMerge("umbrella")
		e.run()
		e.wantAtGate()
	})
	t.Run("the umbrella into main", func(t *testing.T) {
		e := newMergeEnv(t)
		_, _, other := e.umbrellaSession()
		_, err := e.db.Exec(`UPDATE targets SET status = 'done' WHERE id = ?`, other)
		e.must(err)
		e.autoMerge("umbrella")
		e.run()
		e.wantAtGate()
	})
	t.Run("task into its umbrella", func(t *testing.T) {
		e := newMergeEnv(t)
		e.task()
		e.autoMerge("umbrella")
		e.run()
		it := e.full(e.itemID)
		assert.Equal(t, "waiting_fix", it.State, "the agent is asked to merge, as before")
		assert.Equal(t, notInUmbrellaLine("feature/billing"), it.FixReason)
		e.wantOffGate()
	})
}

// The setting cannot be read: nothing is merged and no attempt is spent,
// however often; a card and a gesture already there stay.
func TestWatchmanMerge_SettingsReadErrorMergesNothing(t *testing.T) {
	for name, setup := range map[string]func(*mergeEnv){
		"PR":          func(*mergeEnv) {},
		"PR no CI":    func(e *mergeEnv) { e.gh.pr.Rollup = nil; e.advance(mergeGrace) },
		"task branch": func(e *mergeEnv) { e.task() },
	} {
		t.Run(name, func(t *testing.T) {
			e := newMergeEnv(t)
			setup(e)
			e.breakSettings()
			for range MaxAttempts + 1 {
				e.run()
				e.wantQueued(e.itemID, ownerMergeDefer)
				e.wantNoMerge()
				e.advance(ownerMergeDefer)
			}
			assert.Empty(t, e.lines(), "the agent is not asked to merge either")
		})
	}
	t.Run("keeps the card", func(t *testing.T) {
		e := stoppedTask(t)
		e.breakSettings()
		e.ask("check")
		e.run()
		it := e.wantAtGate()
		assert.Equal(t, "check", it.OwnerMergeAsk.Ask, "not judged: the gesture waits for a pass that can")
	})
}

// gitTask is a checkout whose task branch wt/42-x (head) is one commit off
// feature/billing, with an origin the umbrella is pushed to.
func gitTask(t *testing.T) (dir, head string) {
	t.Helper()
	dir = t.TempDir()
	gitInit(t, dir)
	write := func(name, text string) {
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600))
		gitCmd(t, dir, "add", name)
		gitCmd(t, dir, "commit", "-q", "-m", name)
	}
	gitCmd(t, dir, "checkout", "-q", "-b", "feature/billing")
	write("base.txt", "base\n")
	gitCmd(t, dir, "checkout", "-q", "-b", "wt/42-x")
	write("export.txt", "one\n")
	write("export2.txt", "two\n")
	head = gitOutput(t, dir, "rev-parse", "HEAD")
	gitCmd(t, dir, "checkout", "-q", "feature/billing")
	write("other.txt", "another lane\n")
	return dir, head
}

// realGit runs git in dir; its failures carry git's exit code.
func realGit(ctx context.Context, dir, name string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	return cmd.Output()
}

// The owner squashed or rebased the task: its head is no ancestor, but
// merging it again would change nothing.
func TestWatchmanMerge_OwnerSquashLandsByContent(t *testing.T) {
	dir, head := gitTask(t)
	landed := func() bool {
		t.Helper()
		in, err := landedByContent(context.Background(), realGit, dir, "feature/billing", head)
		require.NoError(t, err)
		return in
	}
	assert.False(t, landed(), "not merged yet")
	gitCmd(t, dir, "merge", "-q", "--squash", "wt/42-x")
	gitCmd(t, dir, "commit", "-q", "-m", "Billing export (squashed)")
	in, err := IsAncestor(context.Background(), realGit, dir, head, "feature/billing")
	require.NoError(t, err)
	require.False(t, in, "a squash leaves the head out of the history")
	assert.True(t, landed())

	// The pass settles it as the owner's.
	e := stoppedTask(t)
	e.set(func(g *fakeGH) { g.merged = "t1" }) // the umbrella's own tree
	e.run()
	it := e.item(e.itemID)
	wantOutcome(t, it, OutcomeMerged)
	assert.Equal(t, "merged by the owner", it.Rationale)
}

// A conflicting merge has not landed, and a merge driver the checkout
// configures is never run for the check, nor can it fake a landing.
func TestWatchmanMerge_ContentCheckRunsNoMergeDriver(t *testing.T) {
	dir, head := gitTask(t)
	ran := filepath.Join(t.TempDir(), "ran")
	require.NoError(t, os.WriteFile(filepath.Join(dir, ".gitattributes"), []byte("export.txt merge=Ours.x\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "export.txt"), []byte("the umbrella's\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "export2.txt"), []byte("two\n"), 0o600))
	gitCmd(t, dir, "add", ".")
	gitCmd(t, dir, "commit", "-q", "-m", "conflicting export")
	gitCmd(t, dir, "config", "merge.Ours.x.driver", "touch '"+ran+"'") // exit 0: keeps ours
	in, err := landedByContent(context.Background(), realGit, dir, "feature/billing", head)
	require.NoError(t, err)
	assert.False(t, in)
	assert.NoFileExists(t, ran, "the repository's merge driver ran")
}

// A content check that cannot run (an old git) is "not landed", never a
// failed attempt.
func TestWatchmanMerge_ContentCheckFailureSpendsNoAttempt(t *testing.T) {
	e := stoppedTask(t)
	run := e.twin.d.Run
	e.twin.d.Run = func(ctx context.Context, dir, name string, args ...string) ([]byte, error) {
		if strings.Contains(strings.Join(args, " "), "merge-tree") {
			return nil, exitCode(129)
		}
		return run(ctx, dir, name, args...)
	}
	e.run()
	e.wantAtGate()
}

func TestWatchmanMerge_MarkerClearedWhenCIRed(t *testing.T) {
	e := stoppedPR(t)
	e.set(func(g *fakeGH) { g.pr.Rollup = redCI() })
	e.run()
	assert.Equal(t, "waiting_fix", e.full(e.itemID).State)
	e.wantOffGate()
}

func TestWatchmanMerge_MarkerClearedWhenConflict(t *testing.T) {
	e := stoppedPR(t)
	e.set(func(g *fakeGH) { g.pr.Mergeable = "CONFLICTING" })
	e.run()
	assert.Equal(t, "waiting_fix", e.full(e.itemID).State)
	e.wantOffGate()
}

func TestWatchmanMerge_MarkerClearedOnSwitchBack(t *testing.T) {
	e := stoppedTask(t)
	e.autoMerge("umbrella")
	e.run()
	it := e.full(e.itemID)
	assert.Equal(t, "waiting_fix", it.State)
	assert.Equal(t, notInUmbrellaLine("feature/billing"), it.FixReason)
	e.wantOffGate()
}

func TestWatchmanMerge_MarkerClearedWhenHeadMoved(t *testing.T) {
	t.Run("PR", func(t *testing.T) {
		e := stoppedPR(t)
		e.set(func(g *fakeGH) { g.pr.HeadOID = "h2" })
		e.run()
		wantOutcome(t, e.item(e.itemID), OutcomeSuperseded)
		e.wantOffGate()
	})
	t.Run("task", func(t *testing.T) {
		e := stoppedTask(t)
		e.set(func(g *fakeGH) { g.local = "h2" })
		e.run()
		wantOutcome(t, e.item(e.itemID), OutcomeSuperseded)
		e.wantOffGate()
	})
}

// Every other way a pass leaves the item somewhere else than the gate drops
// the card with the gesture.
func TestWatchmanMerge_MarkerClearedOnEveryOtherExit(t *testing.T) {
	for name, c := range map[string]struct {
		start func(*testing.T) *mergeEnv
		leave func(*mergeEnv)
		state string
	}{
		"CI pending": {stoppedPR, func(e *mergeEnv) {
			e.set(func(g *fakeGH) {
				g.pr.Rollup = []rollupEntry{{TypeName: "CheckRun", Name: "test", Status: "IN_PROGRESS"}}
			})
		}, "queued"},
		"CI gone": {stoppedPR, func(e *mergeEnv) { e.set(func(g *fakeGH) { g.pr.Rollup = nil }) }, "queued"},
		"draft":   {stoppedPR, func(e *mergeEnv) { e.set(func(g *fakeGH) { g.pr.IsDraft = true }) }, "queued"},
		"PR gone": {stoppedPR, func(e *mergeEnv) { e.set(func(g *fakeGH) { g.pr = nil }) }, "queued"},
		"PR gone, reopened": {stoppedPR, func(e *mergeEnv) {
			e.advance(mergeGrace)
			e.set(func(g *fakeGH) { g.pr = nil })
		}, "queued"},
		"PR closed":     {stoppedPR, func(e *mergeEnv) { e.set(func(g *fakeGH) { g.pr.State = "CLOSED" }) }, "done"},
		"PR retargeted": {stoppedPR, func(e *mergeEnv) { e.set(func(g *fakeGH) { g.pr.BaseRef = "release" }) }, "done"},
		"not owed": {stoppedPR, func(e *mergeEnv) {
			_, err := e.db.CreateReviewRound(db.ReviewRound{ProjectID: e.wb, SessionID: sql.NullInt64{Int64: e.session, Valid: true},
				Source: db.ReviewSourceFolder, FolderRoot: "/tmp/acme", BaseSHA: "b1", BaseLabel: "main", TreeSHA: "t2", HeadSHA: "h2"})
			e.must(err)
		}, "done"},
		"another item's call": {stoppedPR, func(e *mergeEnv) {
			peer, _, err := queueItemAt(e.db, db.WatchmanItem{WorkbenchID: e.wb, SessionID: e.session, TargetID: e.target, Kind: "merge",
				RefKind: "round", RefID: 4242, Question: "task/export"}, e.now())
			e.must(err)
			_, err = e.db.Exec(`UPDATE watchman_items SET state = 'done', outcome = 'parked', park_reason = ?, error = ?, approved_head = 'h1' WHERE id = ?`,
				reasonMergeStuck, mergeMark(7, e.now()), peer)
			e.must(err)
		}, "queued"},
		"umbrella gone from origin": {stoppedTask, func(e *mergeEnv) { e.set(func(g *fakeGH) { g.fetchErr = errRefGone }) }, "done"},
	} {
		t.Run(name, func(t *testing.T) {
			e := c.start(t)
			e.ask("check")
			c.leave(e)
			e.run()
			assert.Equal(t, c.state, e.full(e.itemID).State)
			e.wantOffGate()
			e.wantNoMerge()
		})
	}
	t.Run("a leaf of the umbrella reopened", func(t *testing.T) {
		e := newMergeEnv(t)
		_, _, other := e.umbrellaSession()
		_, err := e.db.Exec(`UPDATE targets SET status = 'done' WHERE id = ?`, other)
		e.must(err)
		e.autoMerge("off")
		e.run()
		e.wantAtGate()
		_, err = e.db.Exec(`UPDATE targets SET status = 'todo' WHERE id = ?`, other)
		e.must(err)
		e.advance(ownerMergeDefer)
		e.run()
		wantOutcome(t, e.item(e.itemID), OutcomeDeferredToEnd)
		e.wantOffGate()
	})
}

// A failed GitHub read judged nothing: the card stays for the retry.
func TestWatchmanMerge_FailedReadKeepsCard(t *testing.T) {
	e := stoppedPR(t)
	e.ask("check")
	e.set(func(g *fakeGH) { g.listErr = errors.New("network down") })
	e.run()
	it := e.full(e.itemID)
	assert.Zero(t, it.Attempts, "an offline wait spends none")
	require.NotNil(t, it.OwnerMergeSince)
	assert.Equal(t, "check", it.OwnerMergeAsk.Ask)
}

// "Settle anyway" closes the item on the owner's word: no git command runs.
func TestWatchmanMerge_SettleAnywayWithoutCheck(t *testing.T) {
	e := stoppedTask(t)
	e.notLanded()
	e.ask("settle")
	before := e.gh.called("git ")
	e.run()
	it := e.item(e.itemID)
	wantOutcome(t, it, OutcomeMerged)
	assert.Equal(t, "settled by the owner without a check", it.Rationale)
	assert.Equal(t, "task/export into feature/billing", it.Choice)
	assert.Equal(t, "done", e.targetStatus(e.target))
	assert.Equal(t, before, e.gh.called("git "), "git commands of the settling pass")
	e.wantOffGate()
}

// A settle forced into the row where it is not allowed is not served: the
// pass checks the card itself, clears the gesture and waits on.
func TestWatchmanMerge_SettleRefusedByPassOnPR(t *testing.T) {
	for name, c := range map[string]struct {
		start func(*testing.T) *mergeEnv
		card  string
	}{
		"PR":                    {stoppedPR, `{"pr":7,"base":"main","not_landed_at":"2026-12-09T10:00:00Z"}`},
		"PR with a task card":   {stoppedPR, `{"pr":0,"base":"main","not_landed_at":"2026-12-09T10:00:00Z"}`},
		"task, pr unknown":      {stoppedTask, `{"pr":-1,"not_landed_at":"2026-12-09T10:00:00Z"}`},
		"task, never checked":   {stoppedTask, `{"pr":0,"base":"feature/billing"}`},
		"task, unreadable card": {stoppedTask, `{"pr":`},
	} {
		t.Run(name, func(t *testing.T) {
			e := c.start(t)
			_, err := e.db.Exec(`UPDATE watchman_items SET owner_merge_card = ?, owner_merge_ask = 'settle', owner_merge_ask_at = 'x#1' WHERE id = ?`,
				c.card, e.itemID)
			e.must(err)
			e.run()
			it := e.wantAtGate()
			assert.Equal(t, db.OwnerMergeAsk{}, it.OwnerMergeAsk)
		})
	}
}

// A check is answered once; the same gesture made again during the pass is
// the next pass's, which runs at once.
func TestWatchmanMerge_AskServedOnceAcrossPasses(t *testing.T) {
	e := stoppedTask(t)
	e.ask("check")
	fetch, again := e.twin.d.Fetch, true
	e.twin.d.Fetch = func(ctx context.Context, dir, branch string) error {
		if again {
			again = false
			e.ask("check")
		}
		return fetch(ctx, dir, branch)
	}
	e.run()
	it := e.full(e.itemID)
	assert.Equal(t, "check", it.OwnerMergeAsk.Ask, "made during the pass: still to be served")
	assert.True(t, it.NotBefore.Equal(e.now()), "not_before = %v, want now", it.NotBefore)
	first := it.OwnerMergeCard.NotLandedAt
	assert.NotEmpty(t, first)
	e.advance(time.Minute)
	e.run()
	it = e.wantAtGate()
	assert.Equal(t, db.OwnerMergeAsk{}, it.OwnerMergeAsk)
	assert.NotEqual(t, first, it.OwnerMergeCard.NotLandedAt, "the second check answered too")
	second := it.OwnerMergeCard.NotLandedAt
	e.advance(ownerMergeDefer)
	e.run()
	assert.Equal(t, second, e.wantAtGate().OwnerMergeCard.NotLandedAt, "no gesture, no new answer")
}

// A gesture made while the pass takes the item off the gate is not lost
// silently: the next pass runs at once and finds the merge.
func TestWatchmanMerge_AskDuringOffGatePassRunsNextAtOnce(t *testing.T) {
	e := stoppedPR(t)
	e.set(func(g *fakeGH) {
		g.pr.Rollup = []rollupEntry{{TypeName: "CheckRun", Name: "test", Status: "IN_PROGRESS"}}
		g.onList = func() {
			e.ask("check")
			e.set(func(g *fakeGH) { g.onList = nil })
		}
	})
	e.run()
	e.wantQueued(e.itemID, 0)
	e.wantOffGate()
	e.set(func(g *fakeGH) { g.pr.State = "MERGED" })
	e.run()
	wantOutcome(t, e.item(e.itemID), OutcomeMerged)
}

func TestWatchmanMerge_NotLandedSurvivesNextPass(t *testing.T) {
	e := stoppedTask(t)
	e.notLanded()
	e.run() // a timed pass
	assert.NotEmpty(t, e.wantAtGate().OwnerMergeCard.NotLandedAt)
	e.ask("settle")
	e.run()
	wantOutcome(t, e.item(e.itemID), OutcomeMerged)
}

// The owner's merges are his precedents (WATCHMAN-03): a PR he merged at the
// gate is not among Watchman's.
func TestWatchmanMerge_OwnerMergeIsOwnersPrecedent(t *testing.T) {
	mine := func(e *mergeEnv) map[int64]bool {
		e.t.Helper()
		var folder int64
		e.must(e.db.QueryRow(`SELECT id FROM workbench_folders WHERE workbench_id = ? ORDER BY id LIMIT 1`, e.wb).Scan(&folder))
		got, err := e.db.WatchmanMergedPRNumbers(context.Background(), e.wb, folder)
		e.must(err)
		return got
	}
	e := stoppedPR(t)
	e.set(func(g *fakeGH) { g.pr.State = "MERGED" })
	e.ask("check")
	e.run()
	wantOutcome(t, e.item(e.itemID), OutcomeMerged)
	assert.False(t, isMergeMark(e.item(e.itemID).Error), "no merge-call mark")
	assert.Empty(t, mine(e))

	own := newMergeEnv(t) // the same PR merged by Watchman is its own
	own.run()
	assert.Equal(t, map[int64]bool{7: true}, mine(own))
}

// "Not there yet" records only when, and clears the gesture.
func TestWatchmanMerge_NotLandedChangesNothing(t *testing.T) {
	e := stoppedTask(t)
	snapshot := func() map[string]any {
		it := e.full(e.itemID)
		it.NotBefore = nil
		if it.OwnerMergeCard != nil {
			it.OwnerMergeCard.NotLandedAt = ""
		}
		b, err := json.Marshal(it)
		e.must(err)
		var m map[string]any
		e.must(json.Unmarshal(b, &m))
		return m
	}
	before := snapshot()
	e.ask("check")
	e.run()
	it := e.wantAtGate()
	assert.Equal(t, e.now().Format(time.RFC3339), it.OwnerMergeCard.NotLandedAt)
	assert.Equal(t, before, snapshot())
	assert.Len(t, e.lines(), 1, "the agent is not told again")
	assert.Equal(t, "in_progress", e.targetStatus(e.target))
}

// --- the owner's merge waits without parking or a stale merge request ------

// breakSettings makes every auto_merge read fail.
func (e *mergeEnv) breakSettings() {
	e.t.Helper()
	_, err := e.db.Exec(`ALTER TABLE watchman_project_settings RENAME TO watchman_project_settings_gone`)
	e.must(err)
}

// A merge asked of a live session under all, then switched to off: the fix
// wait ends at the gate, the session is told not to merge, and the old
// request's deadline never parks the item.
func TestWatchmanMerge_OffEndsMergeRequestWait(t *testing.T) {
	e := newMergeEnv(t)
	e.task()
	e.run()
	require.Equal(t, "waiting_fix", e.full(e.itemID).State)
	e.autoMerge("off")
	e.advance(fixWaitMax)
	e.run()
	it := e.wantAtGate()
	assert.Empty(t, it.FixHead)
	assert.Empty(t, it.FixReason)
	assert.Nil(t, it.FixRequestedAt)
	assert.Equal(t, []string{fixLine(notInUmbrellaLine("feature/billing"), "task/export"), ownerMergesBilling}, e.lines())
	e.advance(fixWaitMax)
	e.run()
	e.wantAtGate()
	assert.Len(t, e.lines(), 2)
}

// The merge request's failed start is not tried again once the merge is the
// owner's, nor while the setting cannot be read.
func TestWatchmanMerge_OffStartsNoMergeSession(t *testing.T) {
	start := func(t *testing.T) *fixStartEnv {
		e := newFixStartEnv(t)
		e.task()
		e.startErr = errors.New("no terminal")
		e.run()
		require.Len(t, e.briefs, 1)
		require.Equal(t, "waiting_fix", e.full(e.itemID).State)
		e.startErr = nil
		e.advance(StartRetryAfter)
		return e
	}
	t.Run("off", func(t *testing.T) {
		e := start(t)
		e.autoMerge("off")
		e.run()
		e.wantAtGate()
		assert.Len(t, e.briefs, 1)
	})
	t.Run("settings unreadable", func(t *testing.T) {
		e := start(t)
		e.breakSettings()
		e.run()
		e.wantQueued(e.itemID, ownerMergeDefer)
		assert.Len(t, e.briefs, 1)
		assert.NotEmpty(t, e.full(e.itemID).FixHead, "still the same request")
	})
	t.Run("all", func(t *testing.T) {
		e := start(t)
		e.run()
		assert.Len(t, e.briefs, 2, "retried as before")
	})
}

// Under off a fix of the PR itself keeps its retries.
func TestWatchmanMerge_OffRetriesGenuineFixStart(t *testing.T) {
	for name, set := range map[string]func(*prRaw){
		"conflict": func(*prRaw) {},
		"CI":       func(pr *prRaw) { pr.Mergeable, pr.Rollup = "MERGEABLE", redCI() },
	} {
		t.Run(name, func(t *testing.T) {
			e := newFixStartEnv(t)
			set(e.gh.pr)
			e.autoMerge("off")
			e.startErr = errors.New("no terminal")
			e.run()
			require.Len(t, e.briefs, 1)
			e.startErr = nil
			e.advance(StartRetryAfter)
			e.run()
			assert.Len(t, e.briefs, 2)
			assert.Equal(t, "waiting_fix", e.full(e.itemID).State)
		})
	}
}

// A session started to make the merge is told to stop too, and switched back
// to all much later the merge is asked again, not parked on the old request.
func TestWatchmanMerge_OffStopsStartedMergeSessionThenOnAsksAgain(t *testing.T) {
	e := newFixStartEnv(t)
	e.task()
	e.run()
	require.Len(t, e.briefs, 1) // session 601
	_, err := e.db.Exec(`INSERT INTO terminal_sessions (id, project_id, kind, title, folder_path, claude_session_id, agent_state, agent_state_at)
		SELECT 601, project_id, kind, 'Fix', folder_path, 'uuid601', agent_state, agent_state_at FROM terminal_sessions WHERE id = ?`, e.session)
	e.must(err)
	e.port.mu.Lock()
	e.port.live[601] = true
	e.port.mu.Unlock()
	e.autoMerge("off")
	e.advance(mergeDefer)
	e.run()
	e.wantAtGate()
	e.port.mu.Lock()
	var told []int64
	for _, l := range e.port.lines {
		if l.Text == ownerMergesBilling {
			told = append(told, l.SessionID)
		}
	}
	e.port.mu.Unlock()
	assert.Equal(t, []int64{601}, told)

	e.live[601] = false
	e.autoMerge("all")
	e.advance(2 * fixWaitMax)
	e.run()
	assert.Len(t, e.briefs, 2, "asked again")
	assert.Equal(t, "waiting_fix", e.full(e.itemID).State)
}

// The owner merged with resolved conflicts and deleted the task branch: the
// check still answers "not there yet", and Settle anyway closes the item.
func TestWatchmanMerge_OwnerDeletedBranchStillSettles(t *testing.T) {
	e := stoppedTask(t)
	e.set(func(g *fakeGH) { g.noLocal = true })
	for range MaxAttempts {
		e.run()
		e.wantAtGate()
		e.advance(ownerMergeDefer)
	}
	e.notLanded()
	e.ask("settle")
	e.run()
	wantOutcome(t, e.item(e.itemID), OutcomeMerged)
	assert.Equal(t, db.WatchmanSettledByOwner, e.item(e.itemID).Rationale)
}

// Under all a missing branch fails the pass as before, and a git failure is
// never read as a missing branch.
func TestWatchmanMerge_MissingBranchIsNotAGitFailure(t *testing.T) {
	t.Run("missing under all", func(t *testing.T) {
		e := newMergeEnv(t)
		e.task()
		e.gh.noLocal = true
		e.run()
		assert.Equal(t, 1, e.full(e.itemID).Attempts)
		assert.Empty(t, e.lines())
	})
	t.Run("git failure at the gate", func(t *testing.T) {
		e := stoppedTask(t)
		run := e.twin.d.Run
		e.twin.d.Run = func(ctx context.Context, dir, name string, args ...string) ([]byte, error) {
			if name == "git" && strings.Contains(strings.Join(args, " "), "refs/heads/task/export") {
				return nil, exitCode(128)
			}
			return run(ctx, dir, name, args...)
		}
		e.ask("check")
		e.run()
		it := e.full(e.itemID)
		assert.Equal(t, "check", it.OwnerMergeAsk.Ask, "not judged")
		assert.Empty(t, it.OwnerMergeCard.NotLandedAt)
	})
}

// Neither a long offline period nor scattered failures park a merge that
// waits for the owner; the card and the gesture outlive them.
func TestWatchmanMerge_OfflineNeverParksOwnersWait(t *testing.T) {
	down := errors.New("network down")
	for name, c := range map[string]struct {
		start func(*testing.T) *mergeEnv
		fail  func(*mergeEnv) (restore func())
	}{
		"PR read": {stoppedPR, func(e *mergeEnv) func() {
			e.set(func(g *fakeGH) { g.listErr = down })
			return func() { e.set(func(g *fakeGH) { g.listErr = nil }) }
		}},
		"umbrella fetch": {stoppedTask, func(e *mergeEnv) func() {
			e.set(func(g *fakeGH) { g.fetchErr = down })
			return func() { e.set(func(g *fakeGH) { g.fetchErr = nil }) }
		}},
		"default branch": {stoppedTask, func(e *mergeEnv) func() {
			run := e.twin.d.Run
			e.twin.d.Run = func(ctx context.Context, dir, name string, args ...string) ([]byte, error) {
				if name == "gh" {
					return nil, down
				}
				return run(ctx, dir, name, args...)
			}
			return func() { e.twin.d.Run = run }
		}},
	} {
		t.Run(name, func(t *testing.T) {
			e := c.start(t)
			e.ask("check")
			restore := c.fail(e)
			for range MaxAttempts + 2 {
				e.run()
				it := e.full(e.itemID)
				e.wantQueued(e.itemID, mergeRetry)
				require.NotNil(t, it.OwnerMergeCard)
				assert.Equal(t, "check", it.OwnerMergeAsk.Ask)
				e.advance(mergeRetry)
			}
			restore()
			e.run()
			assert.NotEmpty(t, e.wantAtGate().OwnerMergeCard.NotLandedAt, "the check is answered")
		})
	}
	t.Run("settle", func(t *testing.T) {
		e := stoppedTask(t)
		e.notLanded()
		e.ask("settle")
		run := e.twin.d.Run
		e.twin.d.Run = func(context.Context, string, string, ...string) ([]byte, error) { return nil, down }
		for range MaxAttempts + 1 {
			e.run()
			e.wantQueued(e.itemID, mergeRetry)
			e.advance(mergeRetry)
		}
		e.twin.d.Run = run
		e.run()
		assert.Equal(t, db.WatchmanSettledByOwner, e.item(e.itemID).Rationale)
	})
}

// A merge Watchman called after the gate is no longer the owner's wait: a
// failed read after it spends attempts as before.
func TestWatchmanMerge_FailureAfterCallFromGateSpendsAttempt(t *testing.T) {
	e := stoppedPR(t)
	e.autoMerge("all")
	e.set(func(g *fakeGH) { g.mergeErr = errors.New("timeout") })
	run := e.twin.d.Run
	e.twin.d.Run = func(ctx context.Context, dir, name string, args ...string) ([]byte, error) {
		if len(args) > 1 && args[0] == "pr" && args[1] == "view" {
			return nil, errors.New("network down")
		}
		return run(ctx, dir, name, args...)
	}
	e.run()
	it := e.full(e.itemID)
	assert.Equal(t, 1, it.Attempts)
	assert.Contains(t, it.Error, db.WatchmanMergeCallPrefix)
	e.wantOffGate()
}

// Past a day, pending CI and a draft park only when Watchman merges.
func TestWatchmanMerge_AgeLimitsSpareOwnersMerge(t *testing.T) {
	for name, c := range map[string]struct {
		set    func(*prRaw)
		wait   time.Duration
		reason string
	}{
		"CI pending": {func(pr *prRaw) {
			pr.Rollup = []rollupEntry{{TypeName: "CheckRun", Name: "test", Status: "IN_PROGRESS"}}
		}, ciDefer, reasonNoCI},
		"draft": {func(pr *prRaw) { pr.IsDraft = true }, mergeDefer, reasonPROpenFailed},
	} {
		t.Run(name, func(t *testing.T) {
			e := newMergeEnv(t)
			c.set(e.gh.pr)
			e.autoMerge("off")
			e.advance(mergeWaitMax)
			for range 2 {
				e.run()
				e.wantQueued(e.itemID, c.wait)
				e.wantOffGate()
				e.advance(c.wait)
			}
			e.autoMerge("all")
			e.run()
			wantOutcome(t, e.item(e.itemID), OutcomeParked)
			assert.Equal(t, c.reason, e.item(e.itemID).ParkReason)
		})
	}
}

// The umbrella changed after the owner's "Settle anyway": he confirmed
// another branch, so nothing settles and the new card starts unchecked.
func TestWatchmanMerge_SettleRefusedWhenUmbrellaChanged(t *testing.T) {
	e := stoppedTask(t)
	e.notLanded()
	e.ask("settle")
	_, err := e.db.Exec(`UPDATE targets SET branch = 'feature/invoices' WHERE branch = 'feature/billing'`)
	e.must(err)
	e.run()
	it := e.wantAtGate()
	assert.Equal(t, "feature/invoices", it.OwnerMergeCard.Base)
	assert.Empty(t, it.OwnerMergeCard.NotLandedAt)
	assert.Equal(t, db.OwnerMergeAsk{}, it.OwnerMergeAsk)
}

// GitHub has not computed mergeability yet: the card waits shortly, one
// already shown stays, and an UNKNOWN that lasts shows the card anyway.
func TestWatchmanMerge_UnknownMergeabilityHoldsCardShortly(t *testing.T) {
	unknown := func(g *fakeGH) { g.pr.Mergeable = "UNKNOWN" }
	t.Run("no card until known", func(t *testing.T) {
		e := newMergeEnv(t)
		e.autoMerge("off")
		e.set(unknown)
		e.run()
		e.wantQueued(e.itemID, unknownRetry)
		e.wantOffGate()
		e.set(func(g *fakeGH) { g.pr.Mergeable = "MERGEABLE" })
		e.advance(unknownRetry)
		e.run()
		e.wantAtGate()
	})
	t.Run("shown after the bound", func(t *testing.T) {
		e := newMergeEnv(t)
		e.autoMerge("off")
		e.set(unknown)
		for range int(unknownMax / unknownRetry) {
			e.run()
			e.wantOffGate()
			e.advance(unknownRetry)
		}
		e.run()
		e.wantAtGate()
	})
	t.Run("a shown card stays", func(t *testing.T) {
		e := stoppedPR(t)
		e.set(unknown)
		e.run()
		e.wantQueued(e.itemID, unknownRetry)
		assert.NotNil(t, e.full(e.itemID).OwnerMergeCard)
	})
	t.Run("a check is answered at once", func(t *testing.T) {
		e := stoppedPR(t)
		e.set(unknown)
		e.ask("check")
		e.run()
		assert.NotEmpty(t, e.wantAtGate().OwnerMergeCard.NotLandedAt)
	})
	t.Run("Watchman merges as before", func(t *testing.T) {
		e := newMergeEnv(t)
		e.set(unknown)
		e.run()
		assert.Len(t, e.gh.mergeCalls(), 1)
	})
}

// An unreadable setting is logged once per item until a read succeeds.
func TestWatchmanMerge_SettingsReadErrorLoggedOnce(t *testing.T) {
	var buf bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(prev) })
	e := newMergeEnv(t)
	e.task()
	e.autoMerge("off")
	logged := func() int { return strings.Count(buf.String(), "not merging: ") }
	e.breakSettings()
	for range 3 {
		e.run()
		e.advance(ownerMergeDefer)
	}
	assert.Equal(t, 1, logged())
	_, err := e.db.Exec(`ALTER TABLE watchman_project_settings_gone RENAME TO watchman_project_settings`)
	e.must(err)
	e.run()
	e.wantAtGate()
	e.advance(ownerMergeDefer)
	e.breakSettings()
	e.run()
	assert.Equal(t, 2, logged(), "a new failure after a good read")
}
