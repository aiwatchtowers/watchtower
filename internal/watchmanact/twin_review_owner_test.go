package watchmanact

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"watchtower/internal/asks"
	"watchtower/internal/db"
	"watchtower/internal/digest"
	"watchtower/internal/llmusage"
	"watchtower/internal/watchman"
)

// docAsk files an open review ask of docType ("" = a legacy row) at docPath
// from the armed session and queues its review_doc item.
func (e *twinEnv) docAsk(docType, docPath string) (askID, itemID int64) {
	e.t.Helper()
	e.must(e.db.WithTx(func(tx *sql.Tx) error {
		var err error
		askID, _, err = e.db.InsertOwnerAsk(tx, db.OwnerAsk{
			WorkbenchID: e.wb, SessionID: sql.NullInt64{Int64: e.session, Valid: true},
			TargetID: sql.NullInt64{Int64: e.target, Valid: true}, Kind: asks.KindReview, Title: "Review the export document",
			Payload: `{}`, DocPath: docPath, DocSnapshot: planDoc, DocType: docType,
		})
		return err
	}))
	itemID, inserted, err := queueItem(e.db, db.WatchmanItem{WorkbenchID: e.wb, SessionID: e.session, TargetID: e.target,
		Kind: "review_doc", RefKind: "ask", RefID: askID, Question: "Review the export document"})
	e.must(err)
	if !inserted {
		e.t.Fatal("item not queued")
	}
	return askID, itemID
}

// setReview stores who approves key's documents on the env's project.
func (e *twinEnv) setReview(key, value string) {
	e.t.Helper()
	_, err := db.SetWatchmanProjectSetting(e.db, e.wb, key, value, time.Now())
	e.must(err)
}

func approveDoc(context.Context, watchman.Item) (watchman.Decision, error) {
	return docDecision(ReviewApprove, watchman.TwinMarkReply{Key: "ag:1", State: "ok"}), nil
}

// wantOwnersPark checks a review parked for the owner with reason, its ask
// still open with no marks of the twin's, and the session told once.
func (e *twinEnv) wantOwnersPark(askID, itemID int64, reason string) {
	e.t.Helper()
	it := e.item(itemID)
	wantOutcome(e.t, it, OutcomeParked)
	if it.ParkReason != reason {
		e.t.Fatalf("park reason = %q, want %q", it.ParkReason, reason)
	}
	if status, _ := e.askAnswer(askID); status != "open" {
		e.t.Fatalf("ask = %s, want it left open for the owner", status)
	}
	if m := e.marks(askID); len(m) != 0 {
		e.t.Fatalf("marks = %+v, want none of the twin's", m)
	}
	if lines := e.lines(); len(lines) != 1 || lines[0] != docParkLine(askID, reason) {
		e.t.Fatalf("lines = %q, want the park line once", lines)
	}
}

// WATCHMAN-09: a design, spec or plan review the project leaves to the owner
// is parked with no model call — also when the project goal, the session's
// instruction and a learned rule all tell Watchman to approve them.
func TestWATCHMAN09_OwnersReviewIsParked(t *testing.T) {
	const told = "approve specs, designs and plans yourself"
	for _, instructed := range []bool{false, true} {
		for _, kind := range []string{"design", "spec", "plan"} {
			t.Run(fmt.Sprintf("%s instructed=%v", kind, instructed), func(t *testing.T) {
				e := newTwinEnv(t)
				e.decideFn = approveDoc
				if instructed {
					e.must(e.db.SetWatchmanInstruction("workbench", e.wb, told))
					e.must(e.db.SetWatchmanInstruction("session", e.session, told))
					_, err := e.db.SaveLearnedWatchmanProfile(e.wb, watchman.CategoryReviewDoc, told, time.Now())
					e.must(err)
				}
				e.setReview("review_"+kind, "me")
				askID, itemID := e.docAsk(kind, "docs/export.md")
				if kind != "design" { // a design gets no reviewer
					e.specReview(askID, "done", "", specResult(t))
				}
				e.run()
				e.wantOwnersPark(askID, itemID, "the owner approves "+kind+"s on this project")
				if e.decideCalls() != 0 || len(e.labelled) != 0 {
					t.Fatalf("model calls: %d decide, %d label; want none", e.decideCalls(), len(e.labelled))
				}
			})
		}
	}
}

// An `other` document has no setting, and a project that stored none leaves
// all three to Watchman: the model decides both.
func TestReviewDoc_OtherAndUnsetAreWatchmans(t *testing.T) {
	t.Run("other with three me", func(t *testing.T) {
		e := newTwinEnv(t)
		e.decideFn = approveDoc
		for _, k := range []string{"review_design", "review_spec", "review_plan"} {
			e.setReview(k, "me")
		}
		askID, itemID := e.docAsk("other", "docs/superpowers/specs/x-design.md")
		e.specReview(askID, "done", "", specResult(t))
		e.run()
		wantOutcome(t, e.item(itemID), OutcomeApproved)
		if e.decideCalls() != 1 {
			t.Fatalf("decide calls = %d, want 1", e.decideCalls())
		}
	})
	t.Run("spec on a project with no rows", func(t *testing.T) {
		e := newTwinEnv(t)
		e.decideFn = approveDoc
		askID, itemID := e.docAsk("spec", "docs/export.md")
		e.specReview(askID, "done", "", specResult(t))
		e.run()
		wantOutcome(t, e.item(itemID), OutcomeApproved)
		if e.decideCalls() != 1 {
			t.Fatalf("decide calls = %d, want 1", e.decideCalls())
		}
	})
}

// A review filed before doc_type existed takes its type from its path.
func TestReviewDoc_LegacyTypeFromPath(t *testing.T) {
	e := newTwinEnv(t)
	e.decideFn = approveDoc
	e.setReview("review_spec", "me")
	e.setReview("review_plan", "watchman")
	askID, itemID := e.docAsk("", "docs/superpowers/specs/x-design.md")
	e.specReview(askID, "done", "", specResult(t))
	e.run()
	e.wantOwnersPark(askID, itemID, "the owner approves specs on this project")
	if e.decideCalls() != 0 {
		t.Fatalf("decide calls = %d, want 0", e.decideCalls())
	}
}

// The owner's review still waits for a running reviewer or an open author
// loop (its card is hidden meanwhile), then is parked.
func TestReviewDoc_OwnersReviewWaitsForTheLoop(t *testing.T) {
	for _, state := range []struct{ status, loop string }{{"running", ""}, {"done", "author"}} {
		t.Run(state.status+"/"+state.loop, func(t *testing.T) {
			e := newTwinEnv(t)
			now := time.Now()
			e.twin.d.Clock = func() time.Time { return now }
			e.setReview("review_plan", "me")
			askID, itemID := e.docAsk("plan", "docs/plans/export.md")
			e.specReview(askID, state.status, state.loop, "")
			e.run()
			if it := e.item(itemID); it.State != "queued" || it.Attempts != 0 || it.ParkReason != "" {
				t.Fatalf("item = %s, %d attempts, park %q; want it waiting unspent", it.State, it.Attempts, it.ParkReason)
			}
			if lines := e.lines(); len(lines) != 0 {
				t.Fatalf("lines = %q, want none while the loop runs", lines)
			}
			e.specReview(askID, "done", "owner", specResult(t))
			now = now.Add(2 * time.Minute)
			e.run()
			e.wantOwnersPark(askID, itemID, "the owner approves plans on this project")
			if e.decideCalls() != 0 {
				t.Fatalf("decide calls = %d, want 0", e.decideCalls())
			}
		})
	}
}

// Settings that cannot be read: each attempt fails and is retried, the last
// one parks for the owner; the model is never asked.
func TestReviewDoc_SettingsUnread(t *testing.T) {
	e := newTwinEnv(t)
	now := time.Now()
	e.twin.d.Clock = func() time.Time { return now }
	e.decideFn = approveDoc
	askID, itemID := e.docAsk("plan", "docs/plans/export.md")
	e.specReview(askID, "done", "", specResult(t))
	_, err := e.db.Exec(`DROP TABLE watchman_project_settings`)
	e.must(err)
	for attempt := 1; attempt < MaxAttempts; attempt++ {
		if n := e.run(); n != 1 {
			t.Fatalf("attempt %d: RunOnce = %d, want 1", attempt, n)
		}
		if it := e.item(itemID); it.State != "queued" || it.Attempts != attempt {
			t.Fatalf("attempt %d: item %s/%d, want queued again", attempt, it.State, it.Attempts)
		}
		now = now.Add(time.Second)
	}
	e.run()
	it := e.item(itemID)
	wantOutcome(t, it, OutcomeParked)
	if !strings.Contains(it.ParkReason, fmt.Sprintf("could not decide this in %d attempts", MaxAttempts)) {
		t.Fatalf("park reason = %q", it.ParkReason)
	}
	if status, _ := e.askAnswer(askID); status != "open" {
		t.Fatalf("ask = %s, want open", status)
	}
	if lines := e.lines(); len(lines) != 1 || lines[0] != docParkLine(askID, it.ParkReason) {
		t.Fatalf("lines = %q, want the last attempt's park told once", lines)
	}
	if e.decideCalls() != 0 || len(e.labelled) != 0 {
		t.Fatalf("model calls: %d decide, %d label; want none", e.decideCalls(), len(e.labelled))
	}
}

// WATCHMAN-09: the owner takes the plans back while the model decides one —
// the answer's transaction re-reads the setting, so no verdict and no mark
// lands, the ask stays open and the item is parked, its decision journalled.
func TestWATCHMAN09_SwitchDuringTheDecision(t *testing.T) {
	e := newTwinEnv(t)
	askID, itemID := e.docAsk("plan", "docs/plans/export.md")
	e.specReview(askID, "done", "", specResult(t))
	cost := 0.25
	e.decideFn = func(ctx context.Context, it watchman.Item) (watchman.Decision, error) {
		e.setReview("review_plan", "me")
		d, err := approveDoc(ctx, it)
		d.Usage = &digest.Usage{Tokens: llmusage.Tokens{ReportedCostUSD: &cost}}
		return d, err
	}
	e.run()
	reason := "the owner approves plans on this project"
	e.wantOwnersPark(askID, itemID, reason)
	if it := e.item(itemID); it.Choice != ReviewApprove {
		t.Fatalf("choice = %q, want the model's decision kept in the journal", it.Choice)
	}
	var got float64
	e.must(e.db.QueryRow(`SELECT cost_usd FROM watchman_items WHERE id = ?`, itemID).Scan(&got))
	if got < cost-1e-9 || got > cost+1e-9 {
		t.Fatalf("cost_usd = %v, want the model call's %v kept", got, cost)
	}
	if e.decideCalls() != 1 {
		t.Fatalf("decide calls = %d, want 1", e.decideCalls())
	}
}

// The daemon's context ends during the model call (the lease runs out) and
// the owner stores me meanwhile: the item leased again reads the setting
// anew and parks, with no second model call.
func TestReviewDoc_LeasedAgainReadsTheSetting(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e := newTwinEnv(t)
		askID, itemID := e.docAsk("plan", "docs/plans/export.md")
		e.specReview(askID, "done", "", specResult(t))
		e.decideFn = func(ctx context.Context, _ watchman.Item) (watchman.Decision, error) {
			e.setReview("review_plan", "me")
			<-ctx.Done()
			return watchman.Decision{}, ctx.Err()
		}
		ctx := context.Background()
		if n := e.twin.RunOnce(ctx); n != 1 {
			t.Fatalf("RunOnce = %d, want 1", n)
		}
		time.Sleep(LeaseFor + time.Second)
		e.twin.Wait()
		if status, _ := e.askAnswer(askID); status != "open" {
			t.Fatalf("ask = %s after the cut call, want open", status)
		}
		e.run()
		e.wantOwnersPark(askID, itemID, "the owner approves plans on this project")
		if e.decideCalls() != 1 {
			t.Fatalf("decide calls = %d, want 1", e.decideCalls())
		}
	})
}

// A review parked for the owner stays his when the project switches to
// Watchman; the next review is Watchman's (C11).
func TestReviewDoc_ParkedStaysTheOwners(t *testing.T) {
	e := newTwinEnv(t)
	e.decideFn = approveDoc
	e.setReview("review_plan", "me")
	askID, itemID := e.docAsk("plan", "docs/plans/export.md")
	e.specReview(askID, "done", "", specResult(t))
	e.run()
	reason := "the owner approves plans on this project"
	e.wantOwnersPark(askID, itemID, reason)
	e.setReview("review_plan", "watchman")
	if n := e.run(); n != 0 {
		t.Fatalf("RunOnce = %d, want the parked item left alone", n)
	}
	e.wantOwnersPark(askID, itemID, reason)
	askID2, itemID2 := e.docAsk("plan", "docs/plans/export-2.md")
	e.specReview(askID2, "done", "", specResult(t))
	e.run()
	wantOutcome(t, e.item(itemID2), OutcomeApproved)
	if e.decideCalls() != 1 {
		t.Fatalf("decide calls = %d, want 1 (the second review)", e.decideCalls())
	}
}

// While the project is still learning, a review that is the owner's is leased
// and parked (it needs no learning); Watchman's stays queued; an ask or a
// setting that cannot be read leaves it queued with no attempt spent; one
// switched back to Watchman between the lease and the decision goes back to
// the queue, its attempt returned.
func TestReviewDoc_OwnersReviewWhileLearning(t *testing.T) {
	setup := func(t *testing.T, value string) (*twinEnv, int64, int64) {
		e := newTwinEnv(t)
		e.decideFn = approveDoc
		e.unlearn(false)
		e.setReview("review_plan", value)
		askID, itemID := e.docAsk("plan", "docs/plans/export.md")
		e.specReview(askID, "done", "", specResult(t))
		return e, askID, itemID
	}
	noModel := func(t *testing.T, e *twinEnv) {
		t.Helper()
		if e.decideCalls() != 0 || len(e.labelled) != 0 {
			t.Fatalf("model calls: %d decide, %d label; want none", e.decideCalls(), len(e.labelled))
		}
	}
	t.Run("me", func(t *testing.T) {
		e, askID, itemID := setup(t, "me")
		if n := e.run(); n != 1 {
			t.Fatalf("RunOnce = %d, want 1", n)
		}
		e.wantOwnersPark(askID, itemID, "the owner approves plans on this project")
		noModel(t, e)
	})
	t.Run("watchman", func(t *testing.T) {
		e, askID, itemID := setup(t, "watchman")
		if n := e.run(); n != 0 {
			t.Fatalf("RunOnce = %d, want 0", n)
		}
		e.wantUntouched(askID, itemID)
		noModel(t, e)
	})
	t.Run("ask unreadable", func(t *testing.T) {
		e, askID, itemID := setup(t, "me")
		was := readLeaseAsk
		t.Cleanup(func() { readLeaseAsk = was })
		readLeaseAsk = func(*db.DB, int64) (*db.OwnerAsk, error) { return nil, errors.New("disk I/O error") }
		if n := e.run(); n != 0 {
			t.Fatalf("RunOnce = %d, want 0", n)
		}
		e.wantUntouched(askID, itemID)
		noModel(t, e)
	})
	t.Run("setting unreadable", func(t *testing.T) {
		e, askID, itemID := setup(t, "me")
		_, err := e.db.Exec(`DROP TABLE watchman_project_settings`)
		e.must(err)
		if n := e.run(); n != 0 {
			t.Fatalf("RunOnce = %d, want 0", n)
		}
		e.wantUntouched(askID, itemID)
		noModel(t, e)
	})
	t.Run("me at the lease, watchman at the decision", func(t *testing.T) {
		e, askID, itemID := setup(t, "me")
		was := readSpecReview
		t.Cleanup(func() { readSpecReview = was })
		readSpecReview = func(d *db.DB, id int64) (*db.SpecReview, error) {
			e.setReview("review_plan", "watchman")
			return was(d, id)
		}
		if n := e.run(); n != 1 {
			t.Fatalf("RunOnce = %d, want 1", n)
		}
		e.wantUntouched(askID, itemID)
		if lines := e.lines(); len(lines) != 0 {
			t.Fatalf("lines = %q, want none", lines)
		}
		noModel(t, e)
	})
}

// The settings cannot be read inside the answer's transaction (the table
// went during the model call): nothing is answered or marked, no line is
// typed, and the attempt fails — the item queued again with it spent.
func TestReviewDoc_SettingsUnreadInTheAnswer(t *testing.T) {
	e := newTwinEnv(t)
	askID, itemID := e.docAsk("plan", "docs/plans/export.md")
	e.specReview(askID, "done", "", specResult(t))
	e.decideFn = func(ctx context.Context, it watchman.Item) (watchman.Decision, error) {
		_, err := e.db.Exec(`DROP TABLE watchman_project_settings`)
		e.must(err)
		return approveDoc(ctx, it)
	}
	if n := e.run(); n != 1 {
		t.Fatalf("RunOnce = %d, want 1", n)
	}
	if status, _ := e.askAnswer(askID); status != "open" {
		t.Fatalf("ask = %s, want open", status)
	}
	if m := e.marks(askID); len(m) != 0 {
		t.Fatalf("marks = %+v, want none", m)
	}
	if it := e.item(itemID); it.State != "queued" || it.Attempts != 1 {
		t.Fatalf("item %s/%d attempts, want queued with 1 attempt", it.State, it.Attempts)
	}
	if lines := e.lines(); len(lines) != 0 {
		t.Fatalf("lines = %q, want none", lines)
	}
	if e.decideCalls() != 1 {
		t.Fatalf("decide calls = %d, want 1", e.decideCalls())
	}
}

// WATCHMAN-09, spec C9: the owner takes the plans back while the label call
// runs — the verdict call never starts; the item parks for the owner.
func TestWATCHMAN09_SwitchDuringTheLabel(t *testing.T) {
	e := newTwinEnv(t)
	e.decideFn = approveDoc
	askID, itemID := e.docAsk("plan", "docs/plans/export.md")
	e.specReview(askID, "done", "", specResult(t))
	e.parkedFn = func(context.Context, string) (bool, string, error) {
		e.setReview("review_plan", "me")
		return false, "", nil
	}
	e.run()
	e.wantOwnersPark(askID, itemID, "the owner approves plans on this project")
	if e.decideCalls() != 0 || len(e.labelled) != 1 {
		t.Fatalf("model calls: %d decide, %d label; want the label call only", e.decideCalls(), len(e.labelled))
	}
}

// A learning read that fails before the decision counts as learning: the
// item goes back to the queue, its attempt returned, with no model call.
func TestReviewDoc_LearningUnread(t *testing.T) {
	e := newTwinEnv(t)
	e.decideFn = approveDoc
	askID, itemID := e.docAsk("plan", "docs/plans/export.md")
	e.specReview(askID, "done", "", specResult(t))
	was := stillLearning
	t.Cleanup(func() { stillLearning = was })
	stillLearning = func(*db.DB, int64) (bool, error) { return false, errors.New("disk I/O error") }
	if n := e.run(); n != 1 {
		t.Fatalf("RunOnce = %d, want 1", n)
	}
	e.wantUntouched(askID, itemID)
	if e.decideCalls() != 0 || len(e.labelled) != 0 {
		t.Fatalf("model calls: %d decide, %d label; want none", e.decideCalls(), len(e.labelled))
	}
}

// While learning, the lease filter reads each ask-bound item's ask once per
// probe, without its document snapshot — one read shared by the owner-closed
// and the owner's-review checks.
func TestReviewDoc_LeaseReadsTheAskOnce(t *testing.T) {
	e := newTwinEnv(t)
	e.unlearn(false)
	e.setReview("review_plan", "me")
	askID, itemID := e.docAsk("plan", "docs/plans/export.md")
	e.specReview(askID, "done", "", specResult(t))
	qAsk, qItem := e.question("Which store?")
	_, err := e.db.Exec(`UPDATE owner_asks SET status = 'withdrawn' WHERE id = ?`, qAsk)
	e.must(err)
	was := readLeaseAsk
	t.Cleanup(func() { readLeaseAsk = was })
	reads := map[int64]int{}
	readLeaseAsk = func(d *db.DB, id int64) (*db.OwnerAsk, error) {
		a, err := was(d, id)
		if err == nil && a.DocSnapshot != "" {
			t.Errorf("ask %d read with its snapshot", id)
		}
		reads[id]++
		return a, err
	}
	if n := e.run(); n != 2 {
		t.Fatalf("RunOnce = %d, want 2", n)
	}
	if reads[askID] != 1 || reads[qAsk] != 1 {
		t.Fatalf("reads = %v, want one per ask", reads)
	}
	e.wantOwnersPark(askID, itemID, "the owner approves plans on this project")
	var open int
	e.must(e.db.QueryRow(`SELECT COUNT(*) FROM watchman_items WHERE id = ? AND state != 'done'`, qItem).Scan(&open))
	if open != 0 {
		t.Fatal("the withdrawn question's item is still open, want it gone or closed")
	}
}

// A spec or plan ask whose review row is not there yet — ask_owner crashed
// between the ask's commit and the review's queue write, or the scan caught
// the gap — is never approved unreviewed: it waits, and once the grace is
// over it goes to the owner. A design gets no reviewer and is decided.
func TestReviewDoc_ReviewNotQueuedIsNeverApproved(t *testing.T) {
	for _, kind := range []string{"spec", "plan", ""} {
		t.Run("kind="+kind, func(t *testing.T) {
			e := newTwinEnv(t)
			e.decideFn = approveDoc
			now := time.Now()
			e.twin.d.Clock = func() time.Time { return now }
			path := "docs/superpowers/specs/export-design.md"
			if kind == "plan" {
				path = "docs/plans/export.md"
			}
			askID, itemID := e.docAsk(kind, path)
			e.run()
			if it := e.item(itemID); it.State != "queued" || it.ParkReason != "" {
				t.Fatalf("item = %s, park %q; want it waiting for the review's queue write", it.State, it.ParkReason)
			}
			now = now.Add(reviewQueueGrace + time.Second)
			e.run()
			e.wantOwnersPark(askID, itemID, reasonReviewNotQueued)
			if e.decideCalls() != 0 {
				t.Fatalf("decide calls = %d, want 0", e.decideCalls())
			}
		})
	}
	// #2732 fix round 1 R4: a review queued after the last read and before
	// the park's transaction is not parked as never queued: the item goes
	// back and is decided on the normal path.
	t.Run("queued just before the park", func(t *testing.T) {
		e := newTwinEnv(t)
		e.decideFn = approveDoc
		now := time.Now()
		e.twin.d.Clock = func() time.Time { return now }
		askID, itemID := e.docAsk("spec", "docs/superpowers/specs/export-design.md")
		now = now.Add(reviewQueueGrace + time.Second)
		was := readSpecReview
		t.Cleanup(func() { readSpecReview = was })
		reads := 0
		readSpecReview = func(d *db.DB, id int64) (*db.SpecReview, error) {
			reads++
			row, err := was(d, id)
			if reads == 2 { // the re-read before the park: the review is queued right after it
				e.specReview(askID, "queued", "", "")
			}
			return row, err
		}
		e.run()
		if it := e.item(itemID); it.State != "queued" || it.ParkReason != "" {
			t.Fatalf("item = %s, park %q; want it back in the queue, not parked", it.State, it.ParkReason)
		}
		if status, _ := e.askAnswer(askID); status != "open" {
			t.Fatalf("ask = %s, want open", status)
		}
		if reads != 2 {
			t.Fatalf("spec review reads = %d, want the decide's and the park's", reads)
		}
	})
	t.Run("design", func(t *testing.T) {
		e := newTwinEnv(t)
		e.decideFn = approveDoc
		_, itemID := e.docAsk("design", "docs/export.md")
		e.run()
		wantOutcome(t, e.item(itemID), OutcomeApproved)
	})
}
