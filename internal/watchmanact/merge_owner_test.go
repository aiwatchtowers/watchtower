package watchmanact

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/askanswer"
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
	assert.Equal(t, db.OwnerMergeCard{PR: 7, PRURL: "https://github.com/acme/app/pull/7", Base: "main", Branch: "task/export", Title: "Add export", HasCI: true},
		*e.wantAtGate().OwnerMergeCard)
	assert.Empty(t, e.lines(), "the agent never merges a PR: no line")
}

func TestOwnerMergeCard_PRWithoutCI(t *testing.T) {
	e := newMergeEnv(t)
	e.gh.pr.Title, e.gh.pr.Rollup = "Add export", nil
	e.autoMerge("off")
	e.advance(mergeGrace)
	e.run()
	assert.Equal(t, db.OwnerMergeCard{PR: 7, PRURL: "https://github.com/acme/app/pull/7", Base: "main", Branch: "task/export", Title: "Add export"},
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

// The owner takes the work back between the pass's last look and the call mark:
// no merge is called and the item ends.
func TestWatchmanMerge_TakenBackAtTheCallMark(t *testing.T) {
	e := newMergeEnv(t)
	prev := beforeMergeCall
	beforeMergeCall = func() { _, err := e.db.ClearWatchmanArming(); e.must(err) }
	t.Cleanup(func() { beforeMergeCall = prev })
	e.run()
	e.wantNoMerge()
	it := e.item(e.itemID)
	wantOutcome(t, it, OutcomeSuperseded)
	assert.Empty(t, it.Error)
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

// The umbrella target moved to another repository, its branch named the same,
// after the owner saw the card: his word was about the other place, so nothing
// is settled.
func TestWatchmanMerge_SettleAnywayAfterTheUmbrellaMoved(t *testing.T) {
	e := stoppedTask(t)
	e.notLanded()
	_, err := e.db.Exec(`UPDATE targets SET workbench_folder_id = ? WHERE branch = 'feature/billing'`, e.addFolder("/tmp/other"))
	e.must(err)
	e.set(func(g *fakeGH) { g.repos = map[string]string{"/tmp/other": "/tmp/other/.git"} })
	e.ask("settle")
	e.run()
	it := e.full(e.itemID)
	assert.NotEqual(t, OutcomeMerged, it.Outcome)
	assert.NotEqual(t, db.WatchmanSettledByOwner, it.Rationale)
	assert.NotEqual(t, "done", e.targetStatus(e.target))
}

// The daemon restarted, so nobody remembers the umbrella's folder is the
// task's repository, and git cannot say it: "Settle anyway" waits, however many
// passes fail, with the reason on the card, and settles once git answers.
func TestWatchmanMerge_SettleAnywayKeptWhenTheRepositoryCannotBeRead(t *testing.T) {
	e := stoppedTask(t)
	_, err := e.db.Exec(`UPDATE targets SET workbench_folder_id = ? WHERE branch = 'feature/billing'`, e.addFolder("/tmp/other"))
	e.must(err)
	e.notLanded()
	e.ask("settle")
	e.twin = NewTwin(e.twin.d)
	e.set(func(g *fakeGH) { g.repoErr = errors.New("git is locked") })
	for range MaxAttempts + 1 {
		e.run()
		it := e.full(e.itemID)
		require.Equal(t, "queued", it.State, "park reason %q", it.ParkReason)
		assert.Zero(t, it.Attempts)
		assert.Equal(t, "settle", it.OwnerMergeAsk.Ask, "the owner's word is kept")
		require.NotNil(t, it.OwnerMergeCard)
		assert.True(t, it.OwnerMergeCard.SettleHeld, "the card says why nothing happened")
		assert.NotEmpty(t, it.OwnerMergeCard.NotLandedAt)
		e.advance(mergeRetry)
	}
	e.set(func(g *fakeGH) { g.repoErr = nil })
	e.run()
	it := e.item(e.itemID)
	wantOutcome(t, it, OutcomeMerged)
	assert.Equal(t, db.WatchmanSettledByOwner, it.Rationale)
	assert.Equal(t, "done", e.targetStatus(e.target))
	e.wantOffGate()
}

// daemon.log names a failed gh or git command by id and class, never by its
// words: git's stderr holds folder paths, a remote's URL a token (FILES-01).
func TestWatchmanMerge_FailedReadLogsNoGitText(t *testing.T) {
	const canary = "fatal: /planted-dir/planted-file: https://user:planted-token@example.com"
	for name, c := range map[string]struct {
		line  string
		start func(*testing.T) *mergeEnv
	}{
		"settle, the repository unread": {"waiting for the owner's merge", func(t *testing.T) *mergeEnv {
			e := stoppedTask(t)
			_, err := e.db.Exec(`UPDATE targets SET workbench_folder_id = ? WHERE branch = 'feature/billing'`, e.addFolder("/tmp/other"))
			e.must(err)
			e.notLanded()
			e.ask("settle")
			e.twin = NewTwin(e.twin.d)
			e.set(func(g *fakeGH) { g.repoErr = errors.New(canary) })
			return e
		}},
		"check, gh failed": {"waiting for the owner's merge", func(t *testing.T) *mergeEnv {
			e := stoppedPR(t)
			e.ask("check")
			e.set(func(g *fakeGH) { g.listErr = errors.New(canary) })
			return e
		}},
		"a called merge not read back": {"gh or git failed", func(t *testing.T) *mergeEnv {
			e := newMergeEnv(t)
			e.set(func(g *fakeGH) { g.mergeThenErr, g.listErrAfterMerge = errors.New(canary), errors.New(canary) })
			return e
		}},
	} {
		t.Run(name, func(t *testing.T) {
			e := c.start(t)
			var buf bytes.Buffer
			prev := log.Writer()
			log.SetOutput(&buf)
			t.Cleanup(func() { log.SetOutput(prev) })
			e.run()
			assert.Contains(t, buf.String(), c.line)
			for _, s := range []string{"planted", "/tmp/other"} {
				assert.NotContains(t, buf.String(), s)
			}
		})
	}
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

// mendSettings undoes breakSettings.
func (e *mergeEnv) mendSettings() {
	e.t.Helper()
	_, err := e.db.Exec(`ALTER TABLE watchman_project_settings_gone RENAME TO watchman_project_settings`)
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

// The setting changes while the start reads the live sessions and makes its
// place, after the pass's gate: no session is started to make the merge, on
// the first try and on a retry, and no start is counted.
func TestWatchmanMerge_OffDuringStartStartsNoMergeSession(t *testing.T) {
	for _, retry := range []bool{false, true} {
		start := func(t *testing.T, change func(*fixStartEnv)) *fixStartEnv {
			e := newFixStartEnv(t)
			e.task()
			if retry {
				e.startErr = errors.New("no terminal")
				e.run()
				require.Len(t, e.briefs, 1)
				e.startErr, e.briefs = nil, nil
				e.advance(StartRetryAfter)
			}
			live, once := e.twin.d.LiveForTarget, sync.OnceFunc(func() { change(e) })
			e.twin.d.LiveForTarget = func(ctx context.Context, target, except int64) ([]int64, error) {
				once()
				return live(ctx, target, except)
			}
			before := e.starts()
			e.run()
			assert.Empty(t, e.briefs)
			assert.Equal(t, before, e.starts())
			return e
		}
		t.Run(fmt.Sprintf("off, retry %v", retry), func(t *testing.T) {
			e := start(t, func(e *fixStartEnv) { e.autoMerge("off") })
			e.advance(ReleaseBackoff)
			e.run()
			e.wantAtGate()
			assert.Empty(t, e.briefs)
		})
		t.Run(fmt.Sprintf("settings unreadable, retry %v", retry), func(t *testing.T) {
			e := start(t, func(e *fixStartEnv) { e.breakSettings() })
			e.wantQueued(e.itemID, ownerMergeDefer)
			e.mendSettings()
			e.advance(ownerMergeDefer)
			e.run()
			assert.Len(t, e.briefs, 1, "asked once the setting reads again")
		})
	}
	t.Run("a fix of the PR still starts", func(t *testing.T) {
		e := newFixStartEnv(t)
		live := e.twin.d.LiveForTarget
		e.twin.d.LiveForTarget = func(ctx context.Context, target, except int64) ([]int64, error) {
			e.autoMerge("off")
			return live(ctx, target, except)
		}
		e.run()
		assert.Len(t, e.briefs, 1)
	})
}

// starts counts the automatic starts claimed so far.
func (e *fixStartEnv) starts() (n int) {
	e.t.Helper()
	e.must(e.db.QueryRow(`SELECT COUNT(*) FROM watchman_starts`).Scan(&n))
	return n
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
	e.fixSessionUp()
	e.autoMerge("off")
	e.advance(mergeDefer)
	e.run()
	e.wantAtGate()
	assert.Equal(t, []int64{601}, e.toldToStop())

	e.live[601] = false // it ended
	e.port.mu.Lock()
	e.port.live[601] = false
	e.port.mu.Unlock()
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
	e.mendSettings()
	e.run()
	e.wantAtGate()
	e.advance(ownerMergeDefer)
	e.breakSettings()
	e.run()
	assert.Equal(t, 2, logged(), "a new failure after a good read")
}

// fixSessionUp makes the started fix session 601 live, on the item's target.
func (e *fixStartEnv) fixSessionUp() {
	e.t.Helper()
	_, err := e.db.Exec(`INSERT OR IGNORE INTO terminal_sessions (id, project_id, kind, title, folder_path, agent_session_id, target_id, agent_state, agent_state_at)
		SELECT 601, project_id, kind, 'Fix', folder_path, 'uuid601', ?, agent_state, agent_state_at FROM terminal_sessions WHERE id = ?`, e.target, e.session)
	e.must(err)
	e.port.mu.Lock()
	defer e.port.mu.Unlock()
	e.port.live[601] = true
}

// told lists the sessions a line starting with prefix went into, in order.
func (e *mergeEnv) told(prefix string) []int64 {
	e.port.mu.Lock()
	defer e.port.mu.Unlock()
	var out []int64
	for _, l := range e.port.lines {
		if strings.HasPrefix(l.Text, prefix) {
			out = append(out, l.SessionID)
		}
	}
	return out
}

func (e *mergeEnv) toldToStop() []int64  { return e.told(ownerMergesBilling) }
func (e *mergeEnv) toldToMerge() []int64 { return e.told("Watchman: " + mergeRequestPrefix) }

// deliver sets what the session host answers to a line.
func (e *mergeEnv) deliver(outcome string) {
	e.port.mu.Lock()
	defer e.port.mu.Unlock()
	e.port.outcome = outcome
}

// What a pass established (no branch, no PR and nothing to open one from)
// parks a merge that came from the owner's gate, with its reason.
func TestWatchmanMerge_DeadEndFromGateParks(t *testing.T) {
	for name, c := range map[string]struct {
		start  func(*testing.T) *mergeEnv
		set    func(*mergeEnv)
		reason string
	}{
		"local branch gone, then all": {stoppedTask, func(e *mergeEnv) {
			e.set(func(g *fakeGH) { g.noLocal = true })
			e.autoMerge("all")
		}, failedReason("reading the head of task/export: no such local branch")},
		"umbrella cleared, no PR, no remote branch": {stoppedTask, func(e *mergeEnv) {
			_, err := e.db.Exec(`UPDATE targets SET branch = '' WHERE branch = 'feature/billing'`)
			e.must(err)
			e.set(func(g *fakeGH) { g.pr, g.noRemote = nil, true })
		}, reasonPROpenFailed},
		"GitHub down, then all": {stoppedPR, func(e *mergeEnv) {
			e.autoMerge("all")
			e.set(func(g *fakeGH) { g.listErr = errors.New("down") })
		}, reasonGitHubDown},
	} {
		t.Run(name, func(t *testing.T) {
			e := c.start(t)
			c.set(e)
			for range MaxAttempts {
				e.run()
				e.advance(mergeRetry)
			}
			wantOutcome(t, e.item(e.itemID), OutcomeParked)
			assert.Equal(t, c.reason, e.item(e.itemID).ParkReason)
			e.wantOffGate()
		})
	}
}

// With the merge place unread, umbrella keeps the card waiting and all does
// not.
func TestWatchmanMerge_UnreadPlaceHoldsUnlessAll(t *testing.T) {
	for mode, held := range map[string]bool{"umbrella": true, "all": false} {
		t.Run(mode, func(t *testing.T) {
			e := stoppedPR(t)
			e.autoMerge(mode)
			run := e.twin.d.Run
			e.twin.d.Run = func(ctx context.Context, dir, name string, args ...string) ([]byte, error) {
				if name == "gh" {
					return nil, errors.New("network down")
				}
				return run(ctx, dir, name, args...)
			}
			e.run()
			it := e.full(e.itemID)
			assert.NotNil(t, it.OwnerMergeCard)
			assert.Equal(t, held, it.Attempts == 0)
		})
	}
}

// A merge line held by the session's prompt is typed only while Watchman may
// still ask for the merge; dropped, it is asked again once he may.
func TestWatchmanMerge_HeldMergeLineObeysSetting(t *testing.T) {
	held := func(t *testing.T) *mergeEnv {
		e := newMergeEnv(t)
		e.task()
		e.deliver(askanswer.DeliverHeld)
		e.run()
		require.Equal(t, "waiting_fix", e.full(e.itemID).State)
		require.Len(t, e.toldToMerge(), 1, "offered to the host, which held it")
		e.deliver(askanswer.DeliverSubmitted)
		return e
	}
	t.Run("off after a pass", func(t *testing.T) {
		e := held(t)
		e.autoMerge("off")
		e.advance(mergeDefer)
		e.run()
		e.twin.DeliverHeld(t.Context())
		assert.Len(t, e.toldToMerge(), 1, "never typed")
		assert.Len(t, e.toldToStop(), 1)
	})
	t.Run("off and all again with no pass between", func(t *testing.T) {
		e := held(t)
		e.autoMerge("off")
		e.twin.DeliverHeld(t.Context())
		assert.Len(t, e.toldToMerge(), 1)
		e.autoMerge("all")
		e.advance(mergeDefer)
		e.run()
		assert.Len(t, e.toldToMerge(), 2, "asked again")
		it := e.full(e.itemID)
		assert.Equal(t, "waiting_fix", it.State)
		assert.Equal(t, 1, it.FixRequests, "the dropped one is not counted")
		e.advance(mergeDefer)
		e.run()
		assert.Len(t, e.toldToMerge(), 2, "once")
	})
	t.Run("settings unreadable", func(t *testing.T) {
		e := held(t)
		e.breakSettings()
		e.twin.DeliverHeld(t.Context())
		assert.Len(t, e.toldToMerge(), 1)
		e.mendSettings()
		e.advance(mergeDefer)
		e.run()
		assert.Len(t, e.toldToMerge(), 2, "asked again")
	})
	t.Run("all", func(t *testing.T) {
		e := held(t)
		e.twin.DeliverHeld(t.Context())
		assert.Len(t, e.toldToMerge(), 2, "typed as before")
	})
}

// A dropped merge request is asked again, however long ago the first one's fix
// session was started: that start is not the delivery of the new request.
func TestWatchmanMerge_DroppedRequestIgnoresOldStart(t *testing.T) {
	// The merge is Watchman's again, long after fix session 601 was started.
	start := func(t *testing.T) *fixStartEnv {
		e := newFixStartEnv(t)
		e.task()
		e.run()
		require.Len(t, e.briefs, 1)
		e.fixSessionUp()
		e.autoMerge("off")
		e.advance(mergeDefer)
		e.run()
		e.wantAtGate()
		e.advance(2 * fixWaitMax)
		e.autoMerge("all")
		return e
	}
	wantAskedAgain := func(t *testing.T, e *fixStartEnv, lines int) {
		t.Helper()
		for range 3 {
			e.advance(mergeDefer)
			e.run()
		}
		it := e.full(e.itemID)
		assert.Equal(t, "waiting_fix", it.State, it.ParkReason)
		assert.Equal(t, 1, it.FixRequests)
		assert.Len(t, e.toldToMerge(), lines)
		assert.Len(t, e.briefs, 1, "no second session")
	}
	t.Run("held, dropped while off", func(t *testing.T) {
		e := start(t)
		e.deliver(askanswer.DeliverHeld)
		e.run()
		require.Equal(t, []int64{601}, e.toldToMerge())
		e.deliver(askanswer.DeliverSubmitted)
		e.autoMerge("off")
		e.twin.DeliverHeld(t.Context())
		e.autoMerge("all")
		wantAskedAgain(t, e, 2)
	})
	for name, outage := range map[string]time.Duration{"short": 0, "past the fix wait": 2 * fixWaitMax} {
		t.Run("setting unreadable at typing, "+name, func(t *testing.T) {
			e := start(t)
			e.port.onLive = sync.OnceFunc(e.breakSettings)
			e.run()
			assert.Empty(t, e.toldToMerge())
			e.advance(outage + ownerMergeDefer)
			e.run()
			assert.NotEqual(t, "done", e.full(e.itemID).State)
			e.mendSettings()
			e.advance(ownerMergeDefer)
			wantAskedAgain(t, e, 1)
		})
	}
	t.Run("nobody live and the start fails", func(t *testing.T) {
		e := start(t)
		e.port.mu.Lock()
		e.port.live[601] = false
		e.port.mu.Unlock()
		e.live[601] = false
		live := e.twin.d.LiveForTarget
		e.twin.d.LiveForTarget = func(context.Context, int64, int64) ([]int64, error) { return nil, errors.New("host down") }
		e.run()
		require.Equal(t, "queued", e.full(e.itemID).State)
		e.twin.d.LiveForTarget = live
		e.advance(mergeRetry)
		e.run()
		assert.Len(t, e.briefs, 2, "a session for the new request")
		assert.Equal(t, "waiting_fix", e.full(e.itemID).State)
	})
}

// Switched to and fro during one permission prompt: only the line of the
// current request is typed, and dropping the older copies leaves it made.
func TestWatchmanMerge_HeldLineOnlyForCurrentRequest(t *testing.T) {
	e := newMergeEnv(t)
	e.task()
	e.deliver(askanswer.DeliverHeld)
	for range 3 {
		e.run()
		e.advance(ownerMergeDefer)
		e.autoMerge("off")
		e.run()
		e.wantAtGate()
		e.advance(ownerMergeDefer)
		e.autoMerge("all")
	}
	e.run()
	offered := len(e.toldToMerge())
	require.Equal(t, 4, offered)
	e.deliver(askanswer.DeliverSubmitted)
	e.twin.DeliverHeld(t.Context())
	assert.Len(t, e.toldToMerge(), offered+1)
	e.advance(mergeDefer)
	e.run()
	assert.Len(t, e.toldToMerge(), offered+1, "not asked again")
	it := e.full(e.itemID)
	assert.Equal(t, "waiting_fix", it.State)
	assert.Equal(t, 1, it.FixRequests)
}

// A held "do not merge" is not typed after the merge became Watchman's again.
func TestWatchmanMerge_HeldStopLineDropsWhenOnAgain(t *testing.T) {
	e := newMergeEnv(t)
	e.task()
	e.autoMerge("off")
	e.deliver(askanswer.DeliverHeld)
	e.run()
	e.wantAtGate()
	require.Len(t, e.toldToStop(), 1)
	e.deliver(askanswer.DeliverSubmitted)
	e.autoMerge("all")
	e.twin.DeliverHeld(t.Context())
	assert.Len(t, e.toldToStop(), 1)
}

// Before the card, failures with good passes between them never add up to a
// park while the merge is the owner's; three in a row still do, and so do
// scattered ones when Watchman merges.
func TestWatchmanMerge_ScatteredFailuresBeforeCard(t *testing.T) {
	pending := func(pr *prRaw) {
		pr.Rollup = []rollupEntry{{TypeName: "CheckRun", Name: "lint", Status: "IN_PROGRESS"}}
	}
	scattered := func(t *testing.T, mode string, set func(*prRaw)) *mergeEnv {
		e := newMergeEnv(t)
		e.autoMerge(mode)
		e.set(func(g *fakeGH) { set(g.pr) })
		for range MaxAttempts {
			e.set(func(g *fakeGH) { g.listErr = errors.New("down") })
			e.run()
			e.set(func(g *fakeGH) { g.listErr = nil })
			e.advance(mergeRetry)
			e.run()
			e.advance(mergeDefer)
		}
		return e
	}
	for name, set := range map[string]func(*prRaw){
		"CI pending": pending,
		"draft":      func(pr *prRaw) { pr.IsDraft = true },
	} {
		t.Run(name, func(t *testing.T) {
			e := scattered(t, "off", set)
			it := e.full(e.itemID)
			assert.Equal(t, "queued", it.State)
			assert.Zero(t, it.Attempts)
		})
	}
	t.Run("all counts as before", func(t *testing.T) {
		e := scattered(t, "all", pending)
		wantOutcome(t, e.item(e.itemID), OutcomeParked)
	})
	t.Run("three in a row park", func(t *testing.T) {
		e := newMergeEnv(t)
		e.autoMerge("off")
		e.set(func(g *fakeGH) { g.listErr = errors.New("down") })
		for range MaxAttempts {
			e.run()
			e.advance(mergeRetry)
		}
		wantOutcome(t, e.item(e.itemID), OutcomeParked)
	})
}

// all → off → all with the item's session gone and the fix session live: the
// new request goes to the fix session, unless it was taken back.
func TestWatchmanMerge_OnAgainAsksLiveFixSession(t *testing.T) {
	start := func(t *testing.T) *fixStartEnv {
		e := newFixStartEnv(t)
		e.task()
		e.run()
		require.Len(t, e.briefs, 1)
		e.fixSessionUp()
		e.autoMerge("off")
		e.advance(mergeDefer)
		e.run()
		e.wantAtGate()
		e.autoMerge("all")
		e.advance(ownerMergeDefer)
		return e
	}
	t.Run("armed", func(t *testing.T) {
		e := start(t)
		e.run()
		assert.Equal(t, []int64{601}, e.toldToMerge())
		assert.Len(t, e.briefs, 1, "no second session")
		assert.Equal(t, "waiting_fix", e.full(e.itemID).State)
	})
	t.Run("taken back", func(t *testing.T) {
		e := start(t)
		_, err := e.db.Exec(`UPDATE terminal_sessions SET target_id = NULL WHERE id = 601`)
		e.must(err)
		e.run()
		assert.Empty(t, e.toldToMerge())
	})
}

// A merge request pending while the setting cannot be read: a landing is
// still recorded.
func TestWatchmanMerge_LandingRecordedWhileSettingsUnreadable(t *testing.T) {
	e := newMergeEnv(t)
	e.task()
	e.run()
	require.Equal(t, "waiting_fix", e.full(e.itemID).State)
	e.breakSettings()
	e.advance(fixWaitMax)
	e.run()
	e.wantQueued(e.itemID, ownerMergeDefer) // held, not parked on its deadline
	e.set(func(g *fakeGH) { g.inUmb = true })
	e.advance(ownerMergeDefer)
	e.run()
	wantOutcome(t, e.item(e.itemID), OutcomeMerged)
}

// Switching off and on again never uses up the branch's fix requests.
func TestWatchmanMerge_FlipsSpendNoFixRequests(t *testing.T) {
	e := newMergeEnv(t)
	e.task()
	for i := range maxFixRequests + 1 {
		e.autoMerge("all")
		e.run()
		require.Equal(t, "waiting_fix", e.full(e.itemID).State, "flip %d", i)
		e.autoMerge("off")
		e.advance(mergeDefer)
		e.run()
		e.wantAtGate()
		e.advance(ownerMergeDefer)
	}
}

// A fix session started but not up yet hears "do not merge" once it is; one
// that ended is not waited for.
func TestWatchmanMerge_StopLineWaitsForStartedSession(t *testing.T) {
	start := func(t *testing.T) *fixStartEnv {
		e := newFixStartEnv(t)
		e.task()
		e.run()
		require.Len(t, e.briefs, 1)
		e.fixSessionUp()
		e.port.mu.Lock()
		e.port.live[601] = false
		e.port.mu.Unlock()
		e.autoMerge("off")
		e.advance(mergeDefer)
		e.run()
		e.wantAtGate()
		e.advance(ownerMergeDefer)
		require.Empty(t, e.toldToStop())
		return e
	}
	t.Run("up later", func(t *testing.T) {
		e := start(t)
		e.fixSessionUp()
		for range 2 {
			e.run()
			e.wantAtGate()
			e.advance(ownerMergeDefer)
		}
		assert.Equal(t, []int64{601}, e.toldToStop())
	})
	t.Run("ended", func(t *testing.T) {
		e := start(t)
		_, err := e.db.Exec(`UPDATE terminal_sessions SET finished_at = '2026-12-09T08:00:00Z' WHERE id = 601`)
		e.must(err)
		e.run()
		e.fixSessionUp()
		e.advance(ownerMergeDefer)
		e.run()
		assert.Empty(t, e.toldToStop())
	})
}

// GitHub has not judged the PR that replaced the card's: the card of the
// closed PR goes at once, and the new PR gets the whole bound.
func TestWatchmanMerge_UnknownOnReplacedPRDropsOldCard(t *testing.T) {
	e := stoppedPR(t)
	e.set(func(g *fakeGH) { g.pr.Mergeable = "UNKNOWN" })
	for range int(unknownMax/unknownRetry) + 1 {
		e.run()
		e.advance(unknownRetry)
	}
	e.advance(ownerMergeDefer)
	e.set(func(g *fakeGH) { g.pr.Number = 8 })
	for range int(unknownMax / unknownRetry) {
		e.run()
		e.wantQueued(e.itemID, unknownRetry)
		e.wantOffGate()
		e.advance(unknownRetry)
	}
	e.run()
	assert.Equal(t, 8, e.wantAtGate().OwnerMergeCard.PR)
}

// The umbrella changed under a pending "I merged it": the answer is about the
// new umbrella, which was the one checked.
func TestWatchmanMerge_CheckAnsweredForChangedUmbrella(t *testing.T) {
	e := stoppedTask(t)
	e.ask("check")
	_, err := e.db.Exec(`UPDATE targets SET branch = 'feature/invoices' WHERE branch = 'feature/billing'`)
	e.must(err)
	e.run()
	it := e.wantAtGate()
	assert.Equal(t, "feature/invoices", it.OwnerMergeCard.Base)
	assert.Equal(t, e.now().UTC().Format(time.RFC3339), it.OwnerMergeCard.NotLandedAt)
	assert.Equal(t, db.OwnerMergeAsk{}, it.OwnerMergeAsk)
}

// A known mergeability ends the UNKNOWN wait: the next one has its whole
// bound.
func TestWatchmanMerge_UnknownBoundStartsAnewAfterKnown(t *testing.T) {
	e := newMergeEnv(t)
	e.autoMerge("off")
	mergeable := func(v string) { e.set(func(g *fakeGH) { g.pr.Mergeable = v }) }
	mergeable("UNKNOWN")
	e.run()
	mergeable("MERGEABLE")
	e.advance(unknownRetry)
	e.run()
	e.wantAtGate()
	mergeable("UNKNOWN")
	e.advance(unknownMax)
	e.run()
	e.wantQueued(e.itemID, unknownRetry)
}

// What the twin remembers about a merge item goes with the item.
func TestWatchmanMerge_MemoryGoesWithItem(t *testing.T) {
	e := stoppedTask(t)
	e.twin.settingsUnread[e.itemID] = true
	e.twin.unknownSince[e.itemID] = e.now()
	e.twin.stopOwed[e.itemID] = 601
	e.twin.fixDropped.Store(e.itemID, e.now())
	e.set(func(g *fakeGH) { g.inUmb = true })
	e.run()
	wantOutcome(t, e.item(e.itemID), OutcomeMerged)
	assert.Empty(t, e.twin.settingsUnread)
	assert.Empty(t, e.twin.unknownSince)
	assert.Empty(t, e.twin.stopOwed)
	_, dropped := e.twin.fixDropped.Load(e.itemID)
	assert.False(t, dropped)
}
