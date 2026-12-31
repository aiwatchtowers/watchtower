package watchmanact

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"watchtower/internal/askanswer"
	"watchtower/internal/asks"
	"watchtower/internal/db"
	"watchtower/internal/digest"
	"watchtower/internal/llmusage"
	"watchtower/internal/reviewdiff"
	"watchtower/internal/specreview"
	"watchtower/internal/watchman"
)

// --- diff review rounds ----------------------------------------------------

// reviewEnv is a twinEnv whose session has a diff to review (a fake review
// place) and a PR on a feature branch.
type reviewEnv struct {
	*twinEnv
	place   ReviewPlace
	base    string
	baseErr error
	baseMu  sync.Mutex
}

const plainDiff = "diff --git a/internal/x/x.go b/internal/x/x.go\n@@ -1,2 +1,2 @@ package x\n-var a = 1\n+var a = 2\n"

func newReviewEnv(t *testing.T) *reviewEnv {
	t.Helper()
	e := &reviewEnv{twinEnv: newTwinEnv(t), base: "feature/watchman"}
	e.place = ReviewPlace{
		Round: db.ReviewRound{Source: db.ReviewSourceFolder, FolderRoot: "/tmp/acme", BaseSHA: "b1", BaseLabel: "main",
			TreeSHA: "t1", HeadSHA: "h1"},
		Branch: "task/export", Paths: []string{"internal/x/x.go"}, Diff: plainDiff, Stat: "modified internal/x/x.go +1 -1\n",
		Overview: "Adds the export button.",
	}
	e.twin.d.ReviewPlace = func(context.Context, int64, int64) (ReviewPlace, error) {
		e.baseMu.Lock()
		defer e.baseMu.Unlock()
		return e.place, nil
	}
	e.twin.d.PRBase = func(_ context.Context, _, branch string) (string, string, error) {
		e.baseMu.Lock()
		defer e.baseMu.Unlock()
		if branch != "task/export" {
			return "", "", errors.New("unexpected branch " + branch)
		}
		return e.base, "main", e.baseErr
	}
	e.decideFn = func(context.Context, watchman.Item) (watchman.Decision, error) {
		return reviewDecision(ReviewApprove), nil
	}
	// The head's tree is the reviewed tree; anything else (an Approve's merge
	// item's gh and git) never runs for real here.
	e.twin.d.Run = func(_ context.Context, dir, name string, args ...string) ([]byte, error) {
		if name == "git" && len(args) > 0 && args[0] == "rev-parse" && strings.HasSuffix(args[len(args)-1], "^{tree}") {
			e.baseMu.Lock()
			defer e.baseMu.Unlock()
			return []byte(e.place.Round.TreeSHA + "\n"), nil
		}
		if strings.Join(append([]string{name}, args...), " ") == repoDirCmd {
			if dir == "/tmp/clone" {
				return []byte("/tmp/clone/.git\n"), nil
			}
			return []byte("/tmp/acme/.git\n"), nil
		}
		return nil, fmt.Errorf("no %s %v in review tests", name, args)
	}
	return e
}

func reviewDecision(choice string) watchman.Decision {
	return watchman.Decision{Choice: choice, Rationale: "split the export into its own file", Category: "review_code",
		Confidence: "medium", Importance: "low", Handoff: watchman.HandoffNone}
}

// queueReview queues the session's review item keyed like the finish gate:
// the session before any sent round, else the last sent round.
func (e *reviewEnv) queueReview() int64 {
	e.t.Helper()
	refKind, refID := "session", e.session
	last, err := e.db.LastSentReviewRound(e.wb, e.session)
	e.must(err)
	if last != nil {
		refKind, refID = "round", last.ID
	}
	id, inserted, err := queueItem(e.db, db.WatchmanItem{WorkbenchID: e.wb, SessionID: e.session, TargetID: e.target,
		Kind: "review_code", RefKind: refKind, RefID: refID, Question: "The export is done."})
	e.must(err)
	if !inserted {
		e.t.Fatal("review item not queued")
	}
	return id
}

func (e *reviewEnv) rounds() []db.ReviewRound {
	e.t.Helper()
	rows, err := e.db.Query(`SELECT id, status, outcome, tree_sha FROM review_rounds WHERE session_id = ? ORDER BY id`, e.session)
	e.must(err)
	defer rows.Close()
	var out []db.ReviewRound
	for rows.Next() {
		var r db.ReviewRound
		e.must(rows.Scan(&r.ID, &r.Status, &r.Outcome, &r.TreeSHA))
		out = append(out, r)
	}
	e.must(rows.Err())
	return out
}

func (e *reviewEnv) roundOf(itemID int64) int64 {
	e.t.Helper()
	var id sql.NullInt64
	e.must(e.db.QueryRow(`SELECT round_id FROM watchman_items WHERE id = ?`, itemID).Scan(&id))
	return id.Int64
}

func (e *twinEnv) lines() []string {
	e.port.mu.Lock()
	defer e.port.mu.Unlock()
	var out []string
	for _, l := range e.port.lines {
		out = append(out, l.Text)
	}
	return out
}

func (e *reviewEnv) wantParkedReview(itemID int64, reason string) {
	e.t.Helper()
	it := e.item(itemID)
	wantOutcome(e.t, it, OutcomeParked)
	if it.ParkReason != reason {
		e.t.Fatalf("park reason = %q, want %q", it.ParkReason, reason)
	}
	for _, r := range e.rounds() {
		if r.Outcome == db.ReviewOutcomeApproved {
			e.t.Fatalf("round %d approved by a parked review", r.ID)
		}
	}
	if lines := e.lines(); len(lines) != 1 || lines[0] != codeParkLine(reason) {
		e.t.Fatalf("lines = %q, want the park line %q", lines, codeParkLine(reason))
	}
	if it.Delivery != askanswer.DeliverySubmitted {
		e.t.Fatalf("delivery = %q, want the park line's submitted", it.Delivery)
	}
}

// codeParkLine and docParkLine are the lines a parked review tells its
// session (spec 2026-12-08 §3), verbatim.
func codeParkLine(reason string) string {
	return "Watchman: the review of your changes waits for the owner (" + reason +
		"). finish_session passes now — call it unless you already did, with handover_ask_id for anything left."
}

func docParkLine(askID int64, reason string) string {
	return fmt.Sprintf("Watchman: the review of ask #%d waits for the owner (%s). Keep working on what does not depend on it.", askID, reason)
}

func TestTwin_ReviewCodeApproveOnFeatureBase(t *testing.T) {
	e := newReviewEnv(t)
	itemID := e.queueReview()
	e.run()
	it := e.item(itemID)
	wantOutcome(t, it, OutcomeApproved)
	if !it.Unsure || it.Choice != ReviewApprove {
		t.Fatalf("item = %+v, want an unsure approve", it)
	}
	rounds := e.rounds()
	if len(rounds) != 1 || rounds[0].Status != "sent" || rounds[0].Outcome != db.ReviewOutcomeApproved || rounds[0].TreeSHA != "t1" {
		t.Fatalf("rounds = %+v, want one approved round at the current tree", rounds)
	}
	if got := e.roundOf(itemID); got != rounds[0].ID {
		t.Fatalf("item round = %d, want %d", got, rounds[0].ID)
	}
	if lines := e.lines(); len(lines) != 1 || lines[0] != reviewdiff.ApprovedLine(rounds[0].ID) {
		t.Fatalf("lines = %q, want the approved line", lines)
	}
	got := e.decided[0]
	if got.Category != watchman.CategoryReviewCode || strings.Join(got.Options, ",") != "approve,changes" ||
		!strings.Contains(got.Situation, "Adds the export button.") || !strings.Contains(got.Situation, "internal/x/x.go +1 -1") ||
		!strings.Contains(got.Situation, "The export is done.") || got.TargetID != e.target {
		t.Fatalf("Decide item = %+v", got)
	}
}

// A helper that inherited its parent's target and works on the parent's
// branch queues no merge while the parent works: the branch lands with the
// parent's. On a branch of its own, with the parent finished (before the
// review or while it is written) or with the target given on purpose, its
// Approve queues the merge as any other.
func TestReviewApprove_HelperOnParentsBranchQueuesNoMerge(t *testing.T) {
	finish := func(e *reviewEnv, parent int64) {
		_, err := e.db.Exec(`UPDATE terminal_sessions SET finished_at = '2026-12-01T00:00:00Z' WHERE id = ?`, parent)
		e.must(err)
	}
	for name, c := range map[string]struct {
		above  func(p *ReviewPlace) // the parent's place, from the helper's
		change func(e *reviewEnv, parent int64)
		onRead func(e *reviewEnv, parent int64) // while the parent's place is read
		merges int
	}{
		"the parent's folder": {},
		"another worktree of the repository, on another tip": {above: func(p *ReviewPlace) {
			p.Round.FolderRoot, p.Round.HeadSHA = "/tmp/other", "h9"
		}},
		"a branch of its own": {above: func(p *ReviewPlace) { p.Branch, p.Round.FolderRoot = "task/parent", "/tmp/other" }, merges: 1},
		"the same branch and tip in another repository": {above: func(p *ReviewPlace) {
			p.Round.FolderRoot = "/tmp/clone"
		}, merges: 1},
		"the parent is not under Watchman": {change: func(e *reviewEnv, _ int64) {
			_, err := e.db.DeleteWatchmanArming("target", e.target)
			e.must(err)
		}, merges: 1},
		"the parent has nothing to review":     {above: func(p *ReviewPlace) { *p = ReviewPlace{Empty: true} }, merges: 1},
		"the parent finished":                  {change: finish, merges: 1},
		"the parent finished during the write": {onRead: finish, merges: 1},
		"the parent's target was given on purpose": {change: func(e *reviewEnv, _ int64) {
			e.must(e.db.SetSessionTarget(e.session, sql.NullInt64{Int64: e.target, Valid: true}))
		}, merges: 1},
	} {
		t.Run(name, func(t *testing.T) {
			e := newReviewEnv(t)
			parent := e.helperOfNewParent()
			if c.change != nil {
				c.change(e, parent)
			}
			e.twin.d.ReviewPlace = func(_ context.Context, _, session int64) (ReviewPlace, error) {
				place := e.place
				if session == parent {
					if c.above != nil {
						c.above(&place)
					}
					if c.onRead != nil {
						c.onRead(e, parent)
					}
				}
				return place, nil
			}
			itemID := e.queueReview()
			e.run()
			wantOutcome(t, e.item(itemID), OutcomeApproved)
			if rounds := e.rounds(); len(rounds) != 1 || rounds[0].Outcome != db.ReviewOutcomeApproved {
				t.Fatalf("rounds = %+v, want one approved", rounds)
			}
			if n := e.mergeItems(); n != c.merges {
				t.Fatalf("merge items = %d, want %d", n, c.merges)
			}
		})
	}
}

// The parent's place cannot be read: nothing is written, the item is tried
// again.
func TestReviewApprove_HelperParentUnreadable(t *testing.T) {
	e := newReviewEnv(t)
	parent := e.helperOfNewParent()
	e.twin.d.ReviewPlace = func(_ context.Context, _, session int64) (ReviewPlace, error) {
		if session == parent {
			return ReviewPlace{}, errors.New("git: no such folder")
		}
		return e.place, nil
	}
	itemID := e.queueReview()
	e.run()
	if it := e.item(itemID); it.Outcome != "" || !strings.Contains(it.Error, "no such folder") {
		t.Fatalf("item = %+v, want it undecided with the error", it)
	}
	if rounds := e.rounds(); len(rounds) != 1 || rounds[0].Status != "open" || e.mergeItems() != 0 {
		t.Fatalf("rounds = %+v, merge items = %d, want an open round and none", rounds, e.mergeItems())
	}
}

// helperOfNewParent makes the env's session a helper that inherited its
// target, armed, from a new live session, whose id it answers.
func (e *reviewEnv) helperOfNewParent() int64 {
	e.t.Helper()
	e.must(e.db.UpsertWatchmanArming(db.WatchmanArming{Scope: "target", RefID: e.target, ArmedAt: time.Now(), ArmedBy: "cli"}))
	res, err := e.db.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path, agent_session_id, target_id)
		VALUES (?, 'claude', 'Parent', '/tmp/acme', 'uuid-parent', ?)`, e.wb, e.target)
	e.must(err)
	parent, err := res.LastInsertId()
	e.must(err)
	_, err = e.db.Exec(`UPDATE terminal_sessions SET parent_session_id = ?, target_inherited = 1 WHERE id = ?`, parent, e.session)
	e.must(err)
	return parent
}

func (e *reviewEnv) mergeItems() (n int) {
	e.t.Helper()
	e.must(e.db.QueryRow(`SELECT COUNT(*) FROM watchman_items WHERE kind = 'merge'`).Scan(&n))
	return n
}

// An ordinary test edited in the diff is not a guard test: the round is
// approved.
func TestTwin_ReviewCodeApproveWhenNotProtected(t *testing.T) {
	e := newReviewEnv(t)
	e.place.Paths = []string{"internal/x/x_test.go", "docs/features/x.md"}
	e.place.Diff = "diff --git a/internal/x/x_test.go b/internal/x/x_test.go\n@@ -1,3 +1,3 @@\n func TestFoo(t *testing.T) {\n-\ta()\n+\tb()\n"
	itemID := e.queueReview()
	e.run()
	wantOutcome(t, e.item(itemID), OutcomeApproved)
}

// A PR base that cannot be read still parks the Approve (a PR into the
// default branch is approved: TestTwin_ReviewCodeMainBaseApproves; a branch
// with no PR too: TestReviewApprove_NoPR*).
func TestTwin_ReviewCodeMainBaseParks(t *testing.T) {
	for name, c := range map[string]struct {
		set    func(e *reviewEnv)
		reason string
	}{
		"base read fails": {func(e *reviewEnv) { e.base, e.baseErr = "", errors.New("gh: could not resolve host") }, reasonPRBaseUnknown},
		"no PR reader":    {func(e *reviewEnv) { e.twin.d.PRBase = nil }, reasonPRBaseUnknown},
	} {
		t.Run(name, func(t *testing.T) {
			e := newReviewEnv(t)
			c.set(e)
			itemID := e.queueReview()
			e.run()
			e.wantParkedReview(itemID, c.reason)
			if rounds := e.rounds(); len(rounds) != 1 || rounds[0].Status != "open" {
				t.Fatalf("rounds = %+v, want the round left open for the owner", rounds)
			}
		})
	}
}

// wantWaiting checks the item, whose diff moved after its decision, waits
// reviewWait with its attempt unspent and the move counted (moves, apart
// from attempts) and nothing was approved or sent.
func (e *reviewEnv) wantWaiting(itemID int64) {
	e.t.Helper()
	it := e.item(itemID)
	var nb sql.NullString
	var moves int
	e.must(e.db.QueryRow(`SELECT not_before, COALESCE(moves, 0) FROM watchman_items WHERE id = ?`, itemID).Scan(&nb, &moves))
	if it.State != "queued" || it.Attempts != 0 || moves != 1 || !nb.Valid {
		e.t.Fatalf("item = %s attempts %d moves %d not_before %v, want waiting unspent with one move", it.State, it.Attempts, moves, nb)
	}
	if at, err := time.Parse(time.RFC3339, nb.String); err != nil || time.Until(at) < 30*time.Second {
		e.t.Fatalf("not_before = %q, want about a minute ahead", nb.String)
	}
	for _, r := range e.rounds() {
		if r.Status != "open" {
			e.t.Fatalf("round %d written: %+v", r.ID, r)
		}
	}
	if len(e.lines()) != 0 {
		e.t.Fatalf("lines delivered: %q", e.lines())
	}
}

// The session's tree moves while the twin decides: nothing is approved or
// sent on the tree it checked; the item waits to be reviewed again.
func TestTwin_ReviewCodeTreeMovedDuringDecideIsNotApproved(t *testing.T) {
	for _, choice := range ReviewOptions {
		t.Run(choice, func(t *testing.T) {
			e := newReviewEnv(t)
			e.decideFn = func(context.Context, watchman.Item) (watchman.Decision, error) {
				e.baseMu.Lock()
				e.place.Round.TreeSHA = "t2"
				e.baseMu.Unlock()
				return reviewDecision(choice), nil
			}
			itemID := e.queueReview()
			e.run()
			e.wantWaiting(itemID)
		})
	}
}

// The session switched branch (same tree) after the PR base was read for
// the old one: no Approve; the item waits.
func TestTwin_ReviewCodeBranchSwitchIsNotApproved(t *testing.T) {
	e := newReviewEnv(t)
	e.twin.d.PRBase = func(context.Context, string, string) (string, string, error) {
		e.baseMu.Lock()
		e.place.Branch = "task/other"
		e.baseMu.Unlock()
		return "feature/watchman", "main", nil
	}
	itemID := e.queueReview()
	e.run()
	e.wantWaiting(itemID)
}

// A park that comes from the diff waits for the place to be checked again:
// a tree that moved meanwhile is reviewed again, not parked on what it no
// longer is.
func TestTwin_ReviewCodeDiffParkRevalidatesThePlace(t *testing.T) {
	e := newReviewEnv(t)
	e.place.Paths = []string{"docs/inventory/watchman.md"}
	e.decideFn = func(context.Context, watchman.Item) (watchman.Decision, error) {
		e.baseMu.Lock()
		e.place.Round.TreeSHA, e.place.Paths = "t2", []string{"internal/x/x.go"}
		e.baseMu.Unlock()
		return reviewDecision(ReviewApprove), nil
	}
	itemID := e.queueReview()
	e.run()
	e.wantWaiting(itemID)
}

// The place moves while the twin decides to hand the review back: no park
// on the stale diff; the item waits.
func TestTwin_ReviewCodeHandoffParkRevalidatesThePlace(t *testing.T) {
	e := newReviewEnv(t)
	e.decideFn = func(context.Context, watchman.Item) (watchman.Decision, error) {
		e.baseMu.Lock()
		e.place.Round.TreeSHA = "t2"
		e.baseMu.Unlock()
		d := reviewDecision(ReviewApprove)
		d.Handoff = watchman.HandoffOwnerOnly
		return d, nil
	}
	itemID := e.queueReview()
	e.run()
	e.wantWaiting(itemID)
}

// The owner repoints the round while the twin decides to park it (a
// protected change, a main base, a hand-back): the park's transaction
// re-reads the round and writes nothing; the item waits.
func TestTwin_ReviewCodeParkOnRepointedRoundWaits(t *testing.T) {
	for name, set := range map[string]func(e *reviewEnv, d *watchman.Decision){
		"protected": func(e *reviewEnv, _ *watchman.Decision) { e.place.Paths = []string{"docs/inventory/watchman.md"} },
		"main base": func(e *reviewEnv, _ *watchman.Decision) { e.base = "main" },
		"handoff":   func(_ *reviewEnv, d *watchman.Decision) { d.Handoff = watchman.HandoffOwnerOnly },
	} {
		t.Run(name, func(t *testing.T) {
			e := newReviewEnv(t)
			d := reviewDecision(ReviewApprove)
			set(e, &d)
			e.decideFn = func(context.Context, watchman.Item) (watchman.Decision, error) {
				open, err := e.db.OpenReviewRound(e.wb, e.session)
				e.must(err)
				open.HeadSHA, open.BaseLabel = "h1", "main"
				open.Branch = "task/moved" // the owner's repoint: another place
				e.must(e.db.RepointReviewRound(*open))
				return d, nil
			}
			itemID := e.queueReview()
			e.run()
			e.wantWaiting(itemID)
		})
	}
}

// The owner's Refresh repoints the twin's open round while it decides: the
// write's re-check in its transaction refuses, nothing is approved.
func TestTwin_ReviewCodeRoundRepointedDuringDecideIsNotApproved(t *testing.T) {
	e := newReviewEnv(t)
	calls := 0
	e.decideFn = func(context.Context, watchman.Item) (watchman.Decision, error) {
		calls++
		if calls == 1 {
			open, err := e.db.OpenReviewRound(e.wb, e.session)
			e.must(err)
			open.TreeSHA = "t9"
			e.must(e.db.RepointReviewRound(*open))
		}
		return reviewDecision(ReviewApprove), nil
	}
	itemID := e.queueReview()
	e.run()
	for _, r := range e.rounds() {
		if r.Outcome == db.ReviewOutcomeApproved && r.TreeSHA == "t9" {
			t.Fatalf("round %d approved at a tree the twin never checked", r.ID)
		}
	}
	e.wantWaiting(itemID)
}

func TestTwin_ReviewCodeChangesSendsDesignComment(t *testing.T) {
	e := newReviewEnv(t)
	e.decideFn = func(context.Context, watchman.Item) (watchman.Decision, error) {
		return reviewDecision(ReviewChanges), nil
	}
	itemID := e.queueReview()
	e.run()
	wantOutcome(t, e.item(itemID), OutcomeChanges)
	rounds := e.rounds()
	if len(rounds) != 1 || rounds[0].Status != "sent" || rounds[0].Outcome != db.ReviewOutcomeChanges {
		t.Fatalf("rounds = %+v, want one round sent with changes", rounds)
	}
	comments, err := e.db.ReviewRoundComments(rounds[0].ID)
	e.must(err)
	if len(comments) != 1 || comments[0].Path.Valid || comments[0].Status != "sent" || comments[0].Body != "split the export into its own file" {
		t.Fatalf("comments = %+v, want one sent design comment with the rationale", comments)
	}
	if lines := e.lines(); len(lines) != 1 || lines[0] != reviewdiff.DeliveryLine(rounds[0].ID, 1) {
		t.Fatalf("lines = %q, want the round's delivery line", lines)
	}
	// The next review is of what follows that round.
	next := e.queueReview()
	e.run()
	wantOutcome(t, e.item(next), OutcomeChanges)
	if rounds := e.rounds(); len(rounds) != 2 {
		t.Fatalf("rounds = %+v, want a second round", rounds)
	}
}

func TestTwin_ReviewCodeThirdRoundParks(t *testing.T) {
	e := newReviewEnv(t)
	e.decideFn = func(context.Context, watchman.Item) (watchman.Decision, error) {
		return reviewDecision(ReviewChanges), nil
	}
	for i := range MaxTwinRounds {
		id := e.queueReview()
		e.run()
		wantOutcome(t, e.item(id), OutcomeChanges)
		if n := len(e.rounds()); n != i+1 {
			t.Fatalf("after round %d: %d rounds", i+1, n)
		}
	}
	calls := e.decideCalls()
	id := e.queueReview()
	e.run()
	wantOutcome(t, e.item(id), OutcomeParked)
	if got := e.item(id).ParkReason; got != reasonRoundCap {
		t.Fatalf("park reason = %q", got)
	}
	if e.decideCalls() != calls || len(e.rounds()) != MaxTwinRounds {
		t.Fatal("a capped review neither decides nor opens a round")
	}
}

// The owner sends the twin's open round while the twin decides: the twin's
// Approve writes nothing and the item is the owner's.
func TestTwin_ReviewRoundOwnerClosedFirst(t *testing.T) {
	for _, choice := range ReviewOptions {
		t.Run(choice, func(t *testing.T) {
			e := newReviewEnv(t)
			e.decideFn = func(context.Context, watchman.Item) (watchman.Decision, error) {
				open, err := e.db.OpenReviewRound(e.wb, e.session)
				e.must(err)
				_, ok, err := e.db.SendReviewRound(e.wb, open.ID)
				e.must(err)
				if !ok {
					t.Error("the owner's send failed")
				}
				return reviewDecision(choice), nil
			}
			itemID := e.queueReview()
			e.run()
			wantOutcome(t, e.item(itemID), OutcomeOwnerFirst)
			rounds := e.rounds()
			if len(rounds) != 1 || rounds[0].Outcome != db.ReviewOutcomeChanges {
				t.Fatalf("rounds = %+v, want the owner's sent round only", rounds)
			}
			comments, err := e.db.ReviewRoundComments(rounds[0].ID)
			e.must(err)
			if len(comments) != 0 || len(e.lines()) != 0 {
				t.Fatalf("the twin wrote %d comments and delivered %q", len(comments), e.lines())
			}
		})
	}
}

// The owner sent a round after the item was queued: the review is of what
// he already reviewed, so it is his, decided by nobody.
func TestTwin_ReviewRoundSupersededIsOwnerFirst(t *testing.T) {
	e := newReviewEnv(t)
	itemID := e.queueReview()
	r := e.place.Round
	r.ProjectID, r.SessionID = e.wb, sql.NullInt64{Int64: e.session, Valid: true}
	rid, err := e.db.CreateReviewRound(r)
	e.must(err)
	_, ok, err := e.db.SendReviewRound(e.wb, rid)
	e.must(err)
	if !ok {
		t.Fatal("send failed")
	}
	e.run()
	wantOutcome(t, e.item(itemID), OutcomeOwnerFirst)
	if e.decideCalls() != 0 || len(e.rounds()) != 1 {
		t.Fatal("a superseded review decides nothing and opens no round")
	}
}

// A daemon restart after the twin opened its round: the next attempt
// reviews in that round instead of opening another.
func TestTwin_ReviewCodeRestartReusesItsOpenRound(t *testing.T) {
	e := newReviewEnv(t)
	r := e.place.Round
	r.ProjectID, r.SessionID, r.TreeSHA = e.wb, sql.NullInt64{Int64: e.session, Valid: true}, "t0"
	rid, err := e.db.CreateReviewRound(r)
	e.must(err)
	itemID := e.queueReview()
	e.run()
	wantOutcome(t, e.item(itemID), OutcomeApproved)
	rounds := e.rounds()
	if len(rounds) != 1 || rounds[0].ID != rid || rounds[0].TreeSHA != "t1" || rounds[0].Outcome != db.ReviewOutcomeApproved {
		t.Fatalf("rounds = %+v, want round %d moved to the current tree and approved", rounds, rid)
	}
}

// A model error is a failed attempt: the round stays open and the next
// attempt decides in it.
func TestTwin_ReviewCodeLLMErrorRetriesInTheSameRound(t *testing.T) {
	e := newReviewEnv(t)
	calls := 0
	e.decideFn = func(context.Context, watchman.Item) (watchman.Decision, error) {
		calls++
		if calls == 1 {
			return watchman.Decision{}, errors.New("the model timed out")
		}
		return reviewDecision(ReviewApprove), nil
	}
	itemID := e.queueReview()
	e.run()
	if it := e.item(itemID); it.State != "queued" || it.Error == "" {
		t.Fatalf("item = %s/%q, want queued again with the error", it.State, it.Error)
	}
	e.run()
	wantOutcome(t, e.item(itemID), OutcomeApproved)
	if rounds := e.rounds(); len(rounds) != 1 {
		t.Fatalf("rounds = %+v, want one round", rounds)
	}
}

// An open round holding the owner's comments is his review in progress:
// parked, nothing of his touched.
func TestTwin_ReviewCodeOwnerCommentsPark(t *testing.T) {
	e := newReviewEnv(t)
	r := e.place.Round
	r.ProjectID, r.SessionID = e.wb, sql.NullInt64{Int64: e.session, Valid: true}
	rid, err := e.db.CreateReviewRound(r)
	e.must(err)
	_, err = e.db.Exec(`INSERT INTO review_comments (round_id, path, body) VALUES (?, 'a.go', 'rename x')`, rid)
	e.must(err)
	itemID := e.queueReview()
	e.run()
	e.wantParkedReview(itemID, reasonOwnerRoundOpen)
	if e.decideCalls() != 0 {
		t.Fatal("no decision on the owner's round")
	}
}

// The owner writes a comment into the twin's round while it decides: the
// twin's send writes nothing and the item waits.
func TestTwin_ReviewCodeOwnerCommentWhileDecidingWaits(t *testing.T) {
	e := newReviewEnv(t)
	e.decideFn = func(context.Context, watchman.Item) (watchman.Decision, error) {
		open, err := e.db.OpenReviewRound(e.wb, e.session)
		e.must(err)
		_, err = e.db.Exec(`INSERT INTO review_comments (round_id, path, body) VALUES (?, 'a.go', 'rename x')`, open.ID)
		e.must(err)
		return reviewDecision(ReviewChanges), nil
	}
	itemID := e.queueReview()
	e.run()
	it := e.item(itemID)
	if it.State != "queued" || it.Attempts != 0 {
		t.Fatalf("item = %s attempts %d, want queued with the attempt given back", it.State, it.Attempts)
	}
	if rounds := e.rounds(); len(rounds) != 1 || rounds[0].Status != "open" {
		t.Fatalf("rounds = %+v, want the round left open", rounds)
	}
}

func TestTwin_ReviewCodeNoChangesDropsItem(t *testing.T) {
	e := newReviewEnv(t)
	e.place = ReviewPlace{Empty: true}
	itemID := e.queueReview()
	e.run()
	var n int
	e.must(e.db.QueryRow(`SELECT COUNT(*) FROM watchman_items WHERE id = ?`, itemID).Scan(&n))
	if n != 0 || len(e.rounds()) != 0 {
		t.Fatal("a review with nothing to review is dropped without a round")
	}
}

// --- spec and plan reviews --------------------------------------------------

// reviewAsk files an open review ask of the armed session with snapshot as
// its document and queues its review_doc item.
func (e *twinEnv) reviewAsk(snapshot string) (askID, itemID int64) {
	e.t.Helper()
	return e.reviewAskOf(snapshot, `{}`, "plan")
}

// reviewAskOf is reviewAsk with payload and docType as the ask's.
func (e *twinEnv) reviewAskOf(snapshot, payload, docType string) (askID, itemID int64) {
	e.t.Helper()
	e.must(e.db.WithTx(func(tx *sql.Tx) error {
		var err error
		askID, _, err = e.db.InsertOwnerAsk(tx, db.OwnerAsk{
			WorkbenchID: e.wb, SessionID: sql.NullInt64{Int64: e.session, Valid: true},
			TargetID: sql.NullInt64{Int64: e.target, Valid: true}, Kind: asks.KindReview, Title: "Review the export plan",
			Payload: payload, DocPath: "docs/plan.md", DocSnapshot: snapshot, DocType: docType,
		})
		return err
	}))
	itemID, inserted, err := queueItem(e.db, db.WatchmanItem{WorkbenchID: e.wb, SessionID: e.session, TargetID: e.target,
		Kind: "review_doc", RefKind: "ask", RefID: askID, Question: "Review the export plan"})
	e.must(err)
	if !inserted {
		e.t.Fatal("item not queued")
	}
	return askID, itemID
}

const planDoc = "# Export plan\n\n## Task 1\n\nAdd the export button.\n\n## Task 2\n\nWrite the CSV.\n"

// specResult is a finished review's result with two findings.
func specResult(t *testing.T) string {
	t.Helper()
	r := specreview.Result{
		Agreements: []specreview.Agreement{{Key: "ag:1", Text: "CSV only", Status: "differs", Chapter: "ch:1",
			Where: &specreview.Anchor{Heading: "Task 1", Quote: "Add the export button."}}},
		BlindSpots: []specreview.BlindSpot{{Key: "bs:1", Text: "no size limit", Chapter: "ch:2",
			Where: &specreview.Anchor{Heading: "Task 2", Quote: "Write the CSV."}}},
	}
	b, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func (e *twinEnv) specReview(askID int64, status, loop, result string) {
	e.t.Helper()
	_, err := e.db.Exec(`INSERT INTO spec_reviews (ask_id, status, result, queued_at, loop) VALUES (?, ?, ?, '2026-11-18T00:00:00Z', ?)
		ON CONFLICT (ask_id) DO UPDATE SET status = excluded.status, result = excluded.result, loop = excluded.loop`,
		askID, status, result, loop)
	e.must(err)
}

func (e *twinEnv) marks(askID int64) map[string]db.SpecReviewMark {
	e.t.Helper()
	m, err := e.db.ListSpecReviewMarks(askID)
	e.must(err)
	return m
}

func docDecision(choice string, marks ...watchman.TwinMarkReply) watchman.Decision {
	d := reviewDecision(choice)
	d.Category, d.Marks = "review_doc", marks
	return d
}

func TestTwin_ReviewDocWaitsForAuthorLoop(t *testing.T) {
	e := newTwinEnv(t)
	now := time.Now()
	e.twin.d.Clock = func() time.Time { return now }
	askID, itemID := e.reviewAsk(planDoc)
	e.decideFn = func(context.Context, watchman.Item) (watchman.Decision, error) {
		return docDecision(ReviewChanges, watchman.TwinMarkReply{Key: "bs:1", State: "comment", Body: "cap it at 10 MB"}), nil
	}
	for _, state := range []struct{ status, loop string }{{"running", ""}, {"done", "author"}, {"queued", ""}} {
		e.specReview(askID, state.status, state.loop, "")
		e.run()
		it := e.item(itemID)
		if it.State != "queued" || it.Attempts != 0 || e.decideCalls() != 0 {
			t.Fatalf("%+v: item %s attempts %d, %d decisions; want it waiting unspent", state, it.State, it.Attempts, e.decideCalls())
		}
		var nb string
		e.must(e.db.QueryRow(`SELECT not_before FROM watchman_items WHERE id = ?`, itemID).Scan(&nb))
		if want := now.Add(time.Minute).UTC().Format(time.RFC3339); nb != want {
			t.Fatalf("not_before = %q, want %q", nb, want)
		}
		if e.run() != 0 {
			t.Fatal("a waiting item is not leased before its minute")
		}
		now = now.Add(2 * time.Minute)
	}
	e.specReview(askID, "done", "owner", specResult(t))
	e.run()
	wantOutcome(t, e.item(itemID), OutcomeChanges)
	got := e.decided[0]
	if got.Category != watchman.CategoryReviewDoc || len(got.Findings) != 2 || got.Findings[0].Key != "ag:1" || got.Findings[1].Key != "bs:1" {
		t.Fatalf("Decide item = %+v, want the review's findings", got)
	}
}

func TestTwin_ReviewDocWritesVerdictAndMarksInOneTx(t *testing.T) {
	e := newTwinEnv(t)
	askID, itemID := e.reviewAsk(planDoc)
	e.specReview(askID, "done", "", specResult(t))
	e.decideFn = func(context.Context, watchman.Item) (watchman.Decision, error) {
		return docDecision(ReviewApprove,
			watchman.TwinMarkReply{Key: "ag:1", State: "ok"},
			watchman.TwinMarkReply{Key: "bs:1", State: "comment", Body: "cap it at 10 MB"}), nil
	}
	e.run()
	wantOutcome(t, e.item(itemID), OutcomeApproved)
	status, ans := e.askAnswer(askID)
	if status != "answered" || ans.Verdict != asks.VerdictApproved || len(ans.Comments) != 1 || !strings.Contains(ans.Comments[0].Body, "cap it at 10 MB") ||
		ans.Comments[0].ItemKey != "bs:1" {
		t.Fatalf("ask = %s %+v, want approved with the comment on bs:1", status, ans)
	}
	marks := e.marks(askID)
	if len(marks) != 2 || marks["ag:1"].State != "ok" || marks["bs:1"].State != "comment" || marks["bs:1"].About != "no size limit" {
		t.Fatalf("marks = %+v", marks)
	}

	// A finish that cannot be written (the lease was retaken) rolls the
	// verdict and the marks back with it.
	e2 := newTwinEnv(t)
	askID2, itemID2 := e2.reviewAsk(planDoc)
	e2.specReview(askID2, "done", "", specResult(t))
	e2.decideFn = func(context.Context, watchman.Item) (watchman.Decision, error) {
		_, err := e2.db.Exec(`UPDATE watchman_items SET lease_until = '2000-01-01T00:00:00Z' WHERE id = ?`, itemID2)
		e2.must(err)
		return docDecision(ReviewChanges, watchman.TwinMarkReply{Key: "bs:1", State: "comment", Body: "cap it"}), nil
	}
	e2.run()
	if status, _ := e2.askAnswer(askID2); status != "open" || len(e2.marks(askID2)) != 0 {
		t.Fatalf("ask %s with %d marks; want open with none", status, len(e2.marks(askID2)))
	}
}

func TestTwin_ReviewDocOwnerFirstWritesNoMarks(t *testing.T) {
	e := newTwinEnv(t)
	askID, itemID := e.reviewAsk(planDoc)
	e.specReview(askID, "done", "", specResult(t))
	owner := `{"answers":[],"checklist":[],"comments":[],"note":"","verdict":"changes"}`
	e.decideFn = func(context.Context, watchman.Item) (watchman.Decision, error) {
		_, err := e.db.Exec(`UPDATE owner_asks SET status = 'answered', answer = ? WHERE id = ?`, owner, askID)
		e.must(err)
		return docDecision(ReviewApprove, watchman.TwinMarkReply{Key: "ag:1", State: "ok"}), nil
	}
	e.run()
	wantOutcome(t, e.item(itemID), OutcomeOwnerFirst)
	if _, ans := e.askAnswer(askID); ans.Verdict != asks.VerdictChanges {
		t.Fatalf("answer = %+v, want the owner's", ans)
	}
	if m := e.marks(askID); len(m) != 0 {
		t.Fatalf("marks = %+v, want none of the twin's", m)
	}
	if e.port.delivered() != 0 {
		t.Fatal("nothing delivered for a lost race")
	}
}

// The author loop reopened between the wait check and the answer: the ask
// is still open and hidden, so the item goes back to wait, not owner first.
func TestTwin_ReviewDocLoopReopenedReleases(t *testing.T) {
	e := newTwinEnv(t)
	askID, itemID := e.reviewAsk(planDoc)
	e.specReview(askID, "done", "", specResult(t))
	e.decideFn = func(context.Context, watchman.Item) (watchman.Decision, error) {
		e.specReview(askID, "queued", "author", "")
		return docDecision(ReviewApprove), nil
	}
	e.run()
	if it := e.item(itemID); it.State != "queued" || it.Attempts != 0 {
		t.Fatalf("item = %s attempts %d, want queued unspent", it.State, it.Attempts)
	}
	if status, _ := e.askAnswer(askID); status != "open" {
		t.Fatalf("ask = %s, want open", status)
	}
}

const twoQuestions = `{"questions":[{"id":"a","question":"Which store?","options":[{"label":"SQLite"},{"label":"Files"}]},` +
	`{"id":"b","question":"Keep the cache?","options":[{"label":"Yes"},{"label":"No"}]}]}`

// wantParkedUntouched checks the item parked with reason, the ask open with
// no answer and no marks, and no model call.
func (e *twinEnv) wantParkedUntouched(askID, itemID int64, reason string) {
	e.t.Helper()
	it := e.item(itemID)
	if it.State != "done" || it.Outcome != OutcomeParked || it.ParkReason != reason {
		e.t.Fatalf("item = %s/%q park %q (error %q), want parked with %q", it.State, it.Outcome, it.ParkReason, it.Error, reason)
	}
	a, err := e.db.GetOwnerAskByID(askID)
	e.must(err)
	if a.Status != "open" || a.Answer != "" {
		e.t.Fatalf("ask = %s answer %q, want open and unanswered", a.Status, a.Answer)
	}
	if m := e.marks(askID); len(m) != 0 {
		e.t.Fatalf("marks = %+v, want none", m)
	}
	if n := e.decideCalls(); n != 0 {
		e.t.Fatalf("%d model calls, want none", n)
	}
}

// A verdict-optional review (questions, doc_type other) is parked for the
// owner: its context is in the document the twin's decide does not read.
func TestTwinParksAVerdictOptionalReview(t *testing.T) {
	e := newTwinEnv(t)
	askID, itemID := e.reviewAskOf(planDoc, twoQuestions, "other")
	e.run()
	e.wantParkedUntouched(askID, itemID, reasonDocContextUnread)
}

// A spec review with questions is parked: the twin's verdict would leave
// the questions unanswered and the ask unreadable.
func TestTwinParksASpecReviewWithQuestions(t *testing.T) {
	e := newTwinEnv(t)
	askID, itemID := e.reviewAskOf(planDoc, oneQuestion, "spec")
	e.specReview(askID, "done", "", specResult(t))
	e.run()
	e.wantParkedUntouched(askID, itemID, reasonReviewQuestionsOwners)
}

// A spec review with questions whose review is still running is released
// by the park's loop re-read (loopReopened), no attempt spent and nothing
// written, and parked once the review ends.
func TestTwinReleasesASpecReviewWithQuestionsWhileItsLoopRuns(t *testing.T) {
	e := newTwinEnv(t)
	askID, itemID := e.reviewAskOf(planDoc, oneQuestion, "spec")
	e.specReview(askID, "running", "", "")
	e.run()
	if it := e.item(itemID); it.State != "queued" || it.Outcome != "" || it.Attempts != 0 {
		t.Fatalf("item = %s/%q attempts %d, want released", it.State, it.Outcome, it.Attempts)
	}
	if a, err := e.db.GetOwnerAskByID(askID); err != nil || a.Status != "open" || a.Answer != "" {
		t.Fatalf("ask = %+v (%v), want open and unanswered", a, err)
	}
	e.specReview(askID, "done", "", specResult(t))
	e.pastBackoff()
	e.run()
	e.wantParkedUntouched(askID, itemID, reasonReviewQuestionsOwners)
}

// The park comes before the spec review is read: a read that fails (not
// NotFound) still parks a verdict-optional review instead of failing it.
func TestTwinParksBeforeReadingTheSpecReview(t *testing.T) {
	e := newTwinEnv(t)
	askID, itemID := e.reviewAskOf(planDoc, twoQuestions, "other")
	was := readSpecReview
	t.Cleanup(func() { readSpecReview = was })
	readSpecReview = func(*db.DB, int64) (*db.SpecReview, error) { return nil, errors.New("spec review unreadable") }
	e.run()
	e.wantParkedUntouched(askID, itemID, reasonDocContextUnread)
	if it := e.item(itemID); it.Attempts > 1 {
		t.Fatalf("attempts = %d, want the park on the first", it.Attempts)
	}
}

// WATCHMAN-01: in a handed session the twin decides a change to a behavior
// contract or a guard test like any other (ask #2196) — a diff touching
// docs/inventory/**, a diff editing a guard test's body and a plan naming
// docs/inventory reach the model with the contract fact line and its
// approve is honoured — while the other hard limits still park.
func TestWATCHMAN01_TwinDecidesContractChange(t *testing.T) {
	wantFact := func(t *testing.T, it watchman.Item, why string) {
		t.Helper()
		if !strings.Contains(it.ModelSituation(), contractFactHead) || !strings.Contains(it.ModelSituation(), why) {
			t.Fatalf("situation lacks the contract fact (%q):\n%s", why, it.ModelSituation())
		}
	}
	t.Run("review_code touching docs/inventory", func(t *testing.T) {
		e := newReviewEnv(t)
		e.place.Paths = []string{"docs/inventory/watchman.md"}
		e.place.Diff = "diff --git a/docs/inventory/watchman.md b/docs/inventory/watchman.md\n@@ -1 +1 @@\n-a\n+b\n"
		itemID := e.queueReview()
		e.run()
		wantOutcome(t, e.item(itemID), OutcomeApproved)
		if rounds := e.rounds(); len(rounds) != 1 || rounds[0].Outcome != db.ReviewOutcomeApproved {
			t.Fatalf("rounds = %+v, want the round approved", rounds)
		}
		wantFact(t, e.decided[0], "docs/inventory/watchman.md")
	})
	t.Run("review_code editing a guard test's body", func(t *testing.T) {
		e := newReviewEnv(t)
		e.place.Paths = []string{"internal/x/x_test.go"}
		e.place.GuardEdit = "the change edits internal/x/x_test.go, which declares guard test TestProj21_Decider"
		itemID := e.queueReview()
		e.run()
		wantOutcome(t, e.item(itemID), OutcomeApproved)
		wantFact(t, e.decided[0], "TestProj21_Decider")
	})
	t.Run("review_doc naming docs/inventory", func(t *testing.T) {
		e := newTwinEnv(t)
		askID, itemID := e.reviewAsk(planDoc + "\n## Task 3\n\nDocs, inventory (docs/inventory/watchman.md), user guide.\n")
		e.specReview(askID, "done", "", specResult(t))
		e.decideFn = func(context.Context, watchman.Item) (watchman.Decision, error) {
			return docDecision(ReviewApprove, watchman.TwinMarkReply{Key: "ag:1", State: "ok"}), nil
		}
		e.run()
		wantOutcome(t, e.item(itemID), OutcomeApproved)
		if status, ans := e.askAnswer(askID); status != "answered" || ans.Verdict != asks.VerdictApproved {
			t.Fatalf("ask = %s %+v, want approved", status, ans)
		}
		wantFact(t, e.decided[0], "docs/inventory")
	})
	t.Run("review_doc naming a guard test", func(t *testing.T) {
		e := newTwinEnv(t)
		askID, itemID := e.reviewAsk(planDoc + "\n## Task 3\n\nRename TestProj14_FinishGate to read better.\n")
		e.specReview(askID, "done", "", specResult(t))
		e.decideFn = func(context.Context, watchman.Item) (watchman.Decision, error) {
			return docDecision(ReviewApprove), nil
		}
		e.run()
		wantOutcome(t, e.item(itemID), OutcomeApproved)
		if status, ans := e.askAnswer(askID); status != "answered" || ans.Verdict != asks.VerdictApproved {
			t.Fatalf("ask = %s %+v, want approved", status, ans)
		}
		wantFact(t, e.decided[0], "TestProj14_")
	})
	t.Run("review_doc naming a contract of the workbench inventory", func(t *testing.T) {
		e := newTwinEnv(t)
		wb, err := e.db.GetWorkbench(e.wb)
		e.must(err)
		inv := filepath.Join(wb.FolderPath, "docs", "inventory")
		e.must(os.MkdirAll(inv, 0o755))
		e.must(os.WriteFile(filepath.Join(inv, "workbench.md"), []byte("## PROJ-14 — Finish gate\n"), 0o600))
		askID, itemID := e.reviewAsk(planDoc + "\nPROJ-14: the finish gate waits for the twin.\n")
		e.specReview(askID, "done", "", specResult(t))
		e.decideFn = func(context.Context, watchman.Item) (watchman.Decision, error) {
			return docDecision(ReviewApprove), nil
		}
		e.run()
		wantOutcome(t, e.item(itemID), OutcomeApproved)
		wantFact(t, e.decided[0], "names a behavior contract")
	})
	t.Run("the other hard limits still park", func(t *testing.T) {
		e := newReviewEnv(t)
		e.place.Paths = []string{"docs/inventory/watchman.md"}
		e.place.Unchecked = "the diff is truncated"
		itemID := e.queueReview()
		e.run()
		e.wantParkedReview(itemID, reasonDiffUnchecked)

		e2 := newReviewEnv(t)
		e2.place.Paths = []string{"docs/inventory/watchman.md"}
		e2.twin.d.PRBase = nil
		itemID = e2.queueReview()
		e2.run()
		e2.wantParkedReview(itemID, reasonPRBaseUnknown)

		e3 := newTwinEnv(t)
		askID, itemID := e3.question("Push the docs/inventory edit to main now?")
		e3.run()
		e3.wantParked(askID, itemID, "a push or rebase onto main")
	})
}

func TestGHPRBase(t *testing.T) {
	var calls []string
	pr := `[{"number":7,"state":"OPEN","baseRefName":"feature/watchman","headRefOid":"h1"}]`
	run := func(_ context.Context, dir, name string, args ...string) ([]byte, error) {
		calls = append(calls, dir+": "+name+" "+strings.Join(args, " "))
		if args[0] == "pr" {
			return []byte(pr), nil
		}
		return []byte("main\n"), nil
	}
	base, def, err := GHPRBase(run)(context.Background(), "/tmp/acme", "task/export")
	if err != nil || base != "feature/watchman" || def != "main" {
		t.Fatalf("got %q, %q, %v", base, def, err)
	}
	if len(calls) != 2 || !strings.HasPrefix(calls[0], "/tmp/acme: gh pr list --head task/export --state open") {
		t.Fatalf("calls = %q", calls)
	}
	// No PR: no base, no error (the Approve goes on and the merge step opens it).
	pr = `[]`
	if base, def, err := GHPRBase(run)(context.Background(), "/tmp/acme", "task/export"); err != nil || base != "" || def != "main" {
		t.Fatalf("no PR: got %q, %q, %v", base, def, err)
	}
	if _, _, err := GHPRBase(run)(context.Background(), "/tmp/acme", ""); err == nil {
		t.Fatal("no branch is an error")
	}
	failing := func(context.Context, string, string, ...string) ([]byte, error) {
		return nil, errors.New("could not resolve host")
	}
	if _, _, err := GHPRBase(failing)(context.Background(), "/tmp/acme", "task/export"); err == nil {
		t.Fatal("a failed gh is an error")
	}
}

// The rendered diff keeps what ProtectedChange reads: file headers, hunk
// headers and every line; the stat names each file. A truncated diff, or a
// file whose changes are not shown, cannot be checked: an Approve parks.
func TestRenderDiff(t *testing.T) {
	d := reviewdiff.Diff{Files: []reviewdiff.File{
		{Path: "internal/x/x_test.go", Status: "modified", Additions: 1, Deletions: 1, Hunks: []reviewdiff.Hunk{
			{Header: "@@ -10,3 +10,3 @@ func TestProj21_Decider(t *testing.T) {", Lines: []string{" \tx := 1", "-\ta(x)", "+\tb(x)"}}}},
		{Path: "docs/new.md", OldPath: "docs/old.md", Status: "renamed"},
	}, Truncated: true}
	paths, unified, stat, unchecked := renderDiff(d)
	if strings.Join(paths, ",") != "internal/x/x_test.go,docs/new.md,docs/old.md" {
		t.Fatalf("paths = %q", paths)
	}
	if _, protected := ProtectedChange(paths, unified); !protected {
		t.Fatalf("a guard test's hunk header is protected:\n%s", unified)
	}
	if !strings.Contains(stat, "modified internal/x/x_test.go +1 -1") || !strings.Contains(stat, "truncated") || unchecked == "" {
		t.Fatalf("stat = %q, unchecked = %q", stat, unchecked)
	}

	for name, d := range map[string]reviewdiff.Diff{
		"truncated": {Files: []reviewdiff.File{{Path: "a.go", Status: "modified", Additions: 1,
			Hunks: []reviewdiff.Hunk{{Header: "@@ -1 +1 @@", Lines: []string{"+x"}}}}}, Truncated: true},
		"too large": {Files: []reviewdiff.File{{Path: "big.go", Status: "modified", Additions: 6000, CollapsedReason: "too_large"}}},
		"no hunks":  {Files: []reviewdiff.File{{Path: "b.go", Status: "modified", Additions: 3}}},
	} {
		paths, unified, stat, unchecked := renderDiff(d)
		place := ReviewPlace{Paths: paths, Diff: unified, Stat: stat, Unchecked: unchecked}
		if park, _ := protectedPlace(place); park != reasonDiffUnchecked {
			t.Fatalf("%s: park = %q, want the diff-too-large park", name, park)
		}
	}
	paths, unified, _, unchecked = renderDiff(reviewdiff.Diff{Files: []reviewdiff.File{{Path: "a.go", Status: "modified", Additions: 1,
		Hunks: []reviewdiff.Hunk{{Header: "@@ -1 +1 @@", Lines: []string{"+x"}}}}}})
	if park, _ := protectedPlace(ReviewPlace{Paths: paths, Diff: unified, Unchecked: unchecked}); park != "" {
		t.Fatalf("an ordinary full diff parks: %q", park)
	}
}

// The findings' text reaches the model redacted, as the situation does; the
// keys stay as they are, so the marks still name them.
func TestTwin_ReviewDocRedactsFindings(t *testing.T) {
	e := newTwinEnv(t)
	askID, itemID := e.reviewAsk(planDoc)
	r := specreview.Result{BlindSpots: []specreview.BlindSpot{{Key: "bs:1", Text: "the plan stores password=hunter2pass in the config"}}}
	b, err := json.Marshal(r)
	e.must(err)
	e.specReview(askID, "done", "", string(b))
	e.decideFn = func(context.Context, watchman.Item) (watchman.Decision, error) {
		return docDecision(ReviewChanges, watchman.TwinMarkReply{Key: "bs:1", State: "comment", Body: "drop it"}), nil
	}
	e.run()
	wantOutcome(t, e.item(itemID), OutcomeChanges)
	got := e.decided[0].Findings
	if len(got) != 1 || got[0].Key != "bs:1" || strings.Contains(got[0].Text, "hunter2pass") || !strings.Contains(got[0].Text, "[secret]") {
		t.Fatalf("findings = %+v, want the text redacted and the key kept", got)
	}
	if m := e.marks(askID); m["bs:1"].State != "comment" {
		t.Fatalf("marks = %+v, want the mark on the kept key", m)
	}
}

// Final review B-I3: a tree that moves after every decision is reviewed
// MaxMoves times, each attempt's cost kept on the item, then parked for
// the owner; nothing is approved.
func TestTwin_ReviewCodeKeptMovingParks(t *testing.T) {
	e := newReviewEnv(t)
	cost := 0.25
	tree := 1
	e.decideFn = func(context.Context, watchman.Item) (watchman.Decision, error) {
		e.baseMu.Lock()
		tree++
		e.place.Round.TreeSHA = fmt.Sprintf("t%d", tree)
		e.baseMu.Unlock()
		d := reviewDecision(ReviewApprove)
		d.Usage = &digest.Usage{Tokens: llmusage.Tokens{ReportedCostUSD: &cost}}
		return d, nil
	}
	itemID := e.queueReview()
	for i := 1; i <= MaxMoves; i++ {
		_, err := e.db.Exec(`UPDATE watchman_items SET not_before = NULL WHERE id = ?`, itemID)
		e.must(err)
		if n := e.run(); n != 1 {
			t.Fatalf("pass %d: RunOnce = %d", i, n)
		}
		var got float64
		e.must(e.db.QueryRow(`SELECT cost_usd FROM watchman_items WHERE id = ?`, itemID).Scan(&got))
		if want := cost * float64(i); got < want-1e-9 || got > want+1e-9 {
			t.Fatalf("pass %d: cost_usd = %v, want %v", i, got, want)
		}
	}
	it := e.item(itemID)
	wantOutcome(t, it, OutcomeParked)
	if it.ParkReason != reasonKeptMoving {
		t.Fatalf("park reason = %q", it.ParkReason)
	}
	if lines := e.lines(); len(lines) != 1 || lines[0] != codeParkLine(reasonKeptMoving) {
		t.Fatalf("lines = %q, want the park line once", lines)
	}
	for _, r := range e.rounds() {
		if r.Outcome == db.ReviewOutcomeApproved {
			t.Fatalf("round %d approved", r.ID)
		}
	}
}

// Fix wave 2: moves and failures are counted apart — two failed attempts
// and one move leave the review queued, neither parked nor failed out.
func TestTwin_ReviewCodeFailuresAndAMoveDoNotPark(t *testing.T) {
	e := newReviewEnv(t)
	calls := 0
	e.decideFn = func(context.Context, watchman.Item) (watchman.Decision, error) {
		calls++
		if calls <= 2 {
			return watchman.Decision{}, errors.New("model hiccup")
		}
		e.baseMu.Lock()
		e.place.Round.TreeSHA = "t2"
		e.baseMu.Unlock()
		return reviewDecision(ReviewApprove), nil
	}
	itemID := e.queueReview()
	for i := 0; i < 3; i++ {
		_, err := e.db.Exec(`UPDATE watchman_items SET not_before = NULL WHERE id = ?`, itemID)
		e.must(err)
		if n := e.run(); n != 1 {
			t.Fatalf("pass %d: RunOnce = %d", i+1, n)
		}
	}
	it := e.item(itemID)
	var moves int
	e.must(e.db.QueryRow(`SELECT COALESCE(moves, 0) FROM watchman_items WHERE id = ?`, itemID).Scan(&moves))
	if it.State != "queued" || it.Attempts != 2 || moves != 1 {
		t.Fatalf("item = %s attempts %d moves %d, want queued with 2 failures and 1 move", it.State, it.Attempts, moves)
	}
}

// A review ask's document lives in one bench folder (DocFolderID): the twin
// reads that folder's inventory, never only the home folder's, for the
// contract fact line; a recorded folder that cannot be resolved gives the
// "inventory unreadable" fact line and never parks (#2003, #2706).
func TestTwin_ReviewDocUsesTheDocFoldersInventory(t *testing.T) {
	contract := planDoc + "\nHUB-03: the relay keeps one socket.\n"
	approve := func(context.Context, watchman.Item) (watchman.Decision, error) {
		return docDecision(ReviewApprove), nil
	}
	// approved checks the approve went through with the fact line want
	// ("" for none).
	approved := func(e *twinEnv, itemID int64, want string) {
		e.t.Helper()
		wantOutcome(e.t, e.item(itemID), OutcomeApproved)
		s := e.decided[0].ModelSituation()
		if want == "" && strings.Contains(s, contractFactHead) || want != "" && !strings.Contains(s, want) {
			e.t.Fatalf("situation = %q, want fact %q", s, want)
		}
	}
	t.Run("the contract lives only in the doc's folder", func(t *testing.T) {
		e := newTwinEnv(t)
		hub := t.TempDir()
		inv := filepath.Join(hub, "docs", "inventory")
		e.must(os.MkdirAll(inv, 0o755))
		e.must(os.WriteFile(filepath.Join(inv, "hub.md"), []byte("## HUB-03 — One socket\n"), 0o600))
		res, err := e.db.Exec(`INSERT INTO workbench_folders (workbench_id, folder_path, position, added_by, name)
			VALUES (?, ?, 1, 'owner', 'hub')`, e.wb, hub)
		e.must(err)
		folder, err := res.LastInsertId()
		e.must(err)
		askID, itemID := e.reviewAsk(contract)
		_, err = e.db.Exec(`UPDATE owner_asks SET doc_folder_id = ? WHERE id = ?`, folder, askID)
		e.must(err)
		e.specReview(askID, "done", "", specResult(t))
		e.decideFn = approve
		e.run()
		approved(e, itemID, "names a behavior contract")
	})
	t.Run("the folder row is there but the folder is not on disk", func(t *testing.T) {
		e := newTwinEnv(t)
		gone := filepath.Join(t.TempDir(), "unmounted")
		res, err := e.db.Exec(`INSERT INTO workbench_folders (workbench_id, folder_path, position, added_by, name)
			VALUES (?, ?, 1, 'owner', 'hub')`, e.wb, gone)
		e.must(err)
		folder, err := res.LastInsertId()
		e.must(err)
		askID, itemID := e.reviewAsk(planDoc)
		_, err = e.db.Exec(`UPDATE owner_asks SET doc_folder_id = ? WHERE id = ?`, folder, askID)
		e.must(err)
		e.specReview(askID, "done", "", specResult(t))
		e.decideFn = approve
		e.run()
		approved(e, itemID, inventoryUnreadableFact)
	})
	t.Run("a present folder without an inventory has no contracts", func(t *testing.T) {
		e := newTwinEnv(t)
		res, err := e.db.Exec(`INSERT INTO workbench_folders (workbench_id, folder_path, position, added_by, name)
			VALUES (?, ?, 1, 'owner', 'hub')`, e.wb, t.TempDir())
		e.must(err)
		folder, err := res.LastInsertId()
		e.must(err)
		askID, itemID := e.reviewAsk(contract)
		_, err = e.db.Exec(`UPDATE owner_asks SET doc_folder_id = ? WHERE id = ?`, folder, askID)
		e.must(err)
		e.specReview(askID, "done", "", specResult(t))
		e.decideFn = approve
		e.run()
		approved(e, itemID, "")
	})
	t.Run("the recorded folder is not this bench's", func(t *testing.T) {
		e := newTwinEnv(t)
		res, err := e.db.Exec(`INSERT INTO projects (name, folder_path) VALUES ('other', ?)`, t.TempDir())
		e.must(err)
		other, err := res.LastInsertId()
		e.must(err)
		res, err = e.db.Exec(`INSERT INTO workbench_folders (workbench_id, folder_path, position, added_by, name)
			VALUES (?, ?, 0, 'owner', 'other')`, other, t.TempDir())
		e.must(err)
		folder, err := res.LastInsertId()
		e.must(err)
		askID, itemID := e.reviewAsk(planDoc)
		_, err = e.db.Exec(`UPDATE owner_asks SET doc_folder_id = ? WHERE id = ?`, folder, askID)
		e.must(err)
		e.specReview(askID, "done", "", specResult(t))
		e.decideFn = approve
		e.run()
		approved(e, itemID, inventoryUnreadableFact)
	})
}

// The `owner` choice (D5) is offered only on an item carrying the contract
// fact line; choosing it parks the item with the goal reason.
func TestTwin_ReviewOwnerChoiceOnlyWithContractFact(t *testing.T) {
	owner := func(context.Context, watchman.Item) (watchman.Decision, error) {
		return reviewDecision(ChoiceOwner), nil
	}
	t.Run("review_code without the fact keeps two options", func(t *testing.T) {
		e := newReviewEnv(t)
		e.queueReview()
		e.run()
		if got := e.decided[0]; !slices.Equal(got.Options, []string{ReviewApprove, ReviewChanges}) || strings.Contains(got.ModelSituation(), contractFactHead) {
			t.Fatalf("Decide item = %+v, want approve/changes and no fact line", got)
		}
	})
	t.Run("review_code with the fact parks on owner", func(t *testing.T) {
		e := newReviewEnv(t)
		e.place.Paths = []string{"docs/inventory/watchman.md"}
		e.decideFn = owner
		itemID := e.queueReview()
		e.run()
		if got := e.decided[0]; !slices.Equal(got.Options, []string{ReviewApprove, ReviewChanges, ChoiceOwner}) {
			t.Fatalf("options = %q, want approve/changes/owner", got.Options)
		}
		e.wantParkedReview(itemID, reasonGoalLeavesToOwner)
		if rounds := e.rounds(); len(rounds) != 1 || rounds[0].Status != "open" {
			t.Fatalf("rounds = %+v, want the round left open for the owner", rounds)
		}
		if !slices.Equal(ReviewOptions, []string{ReviewApprove, ReviewChanges}) {
			t.Fatalf("ReviewOptions changed to %q", ReviewOptions)
		}
	})
	t.Run("review_code: the fact leads the model's situation, never clipped", func(t *testing.T) {
		// Spec 2026-12-08-watchman-held-handover §3: the fact moves to Fact,
		// out of the clipped situation; the model reads it first.
		e := newReviewEnv(t)
		e.place.Paths = []string{"docs/inventory/x.md"}
		e.place.Overview = strings.Repeat("long overview ", 4000)
		e.queueReview()
		e.run()
		got := e.decided[0]
		if got.Fact != contractFact(e.place) || !got.Contract || strings.Contains(got.Situation, contractFactHead) ||
			!strings.HasPrefix(got.ModelSituation(), contractFactHead) {
			t.Fatalf("Decide item fact %q, situation head %q, want the fact apart and first for the model", got.Fact, watchman.Clip(got.Situation, 80))
		}
	})
	t.Run("review_code: the fact is redacted as the situation is", func(t *testing.T) {
		// The fact left the Redact-ed situation; it is redacted on its own, so
		// the model reads it redacted as before (fix round 1 of #2727) — the
		// same content, now at the top of the situation rather than after its
		// first line.
		e := newReviewEnv(t)
		e.place.Paths = []string{"docs/inventory/token=Abc123def456ghi.md"} // leak-check:allow
		e.queueReview()
		e.run()
		got := e.decided[0]
		raw := contractFact(e.place)
		if !strings.Contains(raw, "Abc123def456ghi") {
			t.Fatalf("fact %q does not name the path; the test needs another shape", raw)
		}
		if got.Fact != watchman.Redact(raw) || strings.Contains(got.Fact, "Abc123def456ghi") || !got.Contract {
			t.Fatalf("Decide item fact %q, want %q", got.Fact, watchman.Redact(raw))
		}
	})
	t.Run("review_doc without the fact keeps two options", func(t *testing.T) {
		e := newTwinEnv(t)
		askID, itemID := e.reviewAsk(planDoc)
		e.specReview(askID, "done", "", specResult(t))
		e.decideFn = func(context.Context, watchman.Item) (watchman.Decision, error) {
			return docDecision(ReviewApprove), nil
		}
		e.run()
		wantOutcome(t, e.item(itemID), OutcomeApproved)
		if got := e.decided[0]; !slices.Equal(got.Options, []string{ReviewApprove, ReviewChanges}) || strings.Contains(got.ModelSituation(), contractFactHead) {
			t.Fatalf("Decide item = %+v, want approve/changes and no fact line", got)
		}
	})
	t.Run("review_doc with the fact parks on owner", func(t *testing.T) {
		e := newTwinEnv(t)
		askID, itemID := e.reviewAsk(planDoc + "\nRename TestProj14_FinishGate.\n")
		e.specReview(askID, "done", "", specResult(t))
		e.decideFn = func(context.Context, watchman.Item) (watchman.Decision, error) { return docDecision(ChoiceOwner), nil }
		e.run()
		if got := e.decided[0]; !slices.Equal(got.Options, []string{ReviewApprove, ReviewChanges, ChoiceOwner}) ||
			!strings.Contains(got.ModelSituation(), "TestProj14_") {
			t.Fatalf("Decide item = %+v, want approve/changes/owner and the guard-test fact", got)
		}
		it := e.item(itemID)
		wantOutcome(t, it, OutcomeParked)
		if it.ParkReason != reasonGoalLeavesToOwner {
			t.Fatalf("park reason = %q", it.ParkReason)
		}
		if status, _ := e.askAnswer(askID); status != "open" || len(e.marks(askID)) != 0 {
			t.Fatalf("ask = %s with %d marks, want it left open for the owner", status, len(e.marks(askID)))
		}
		if lines := e.lines(); len(lines) != 1 || lines[0] != docParkLine(askID, reasonGoalLeavesToOwner) {
			t.Fatalf("lines = %q, want the document park line", lines)
		}
	})
}

// A document review parked for any reason tells the session too: findings
// it cannot read park it.
func TestTwin_ReviewDocParkTellsSession(t *testing.T) {
	e := newTwinEnv(t)
	askID, itemID := e.reviewAsk(planDoc)
	e.specReview(askID, "done", "", "{not json")
	e.run()
	it := e.item(itemID)
	wantOutcome(t, it, OutcomeParked)
	if it.ParkReason != reasonFindingsUnread {
		t.Fatalf("park reason = %q", it.ParkReason)
	}
	if lines := e.lines(); len(lines) != 1 || lines[0] != docParkLine(askID, reasonFindingsUnread) {
		t.Fatalf("lines = %q, want the document park line", lines)
	}
	if status, _ := e.askAnswer(askID); status != "open" {
		t.Fatalf("ask = %s, want it left open for the owner", status)
	}
}

// A session whose agent called finish_session while the twin decided is
// told nothing of the park: the line is skipped and the skip recorded as the
// item's delivery.
func TestTwin_ReviewParkSkipsFinishedSession(t *testing.T) {
	e := newReviewEnv(t)
	e.twin.d.PRBase = nil // the Approve parks: reasonPRBaseUnknown
	e.decideFn = func(context.Context, watchman.Item) (watchman.Decision, error) {
		_, err := e.db.Exec(`UPDATE terminal_sessions SET finished_at = '2026-12-08T10:00:00Z' WHERE id = ?`, e.session)
		e.must(err)
		return reviewDecision(ReviewApprove), nil
	}
	itemID := e.queueReview()
	e.run()
	it := e.item(itemID)
	wantOutcome(t, it, OutcomeParked)
	if it.ParkReason != reasonPRBaseUnknown {
		t.Fatalf("park reason = %q", it.ParkReason)
	}
	if lines := e.lines(); len(lines) != 0 {
		t.Fatalf("lines = %q, want nothing told to a finished session", lines)
	}
	if it.Delivery != deliveryFinished {
		t.Fatalf("delivery = %q, want %q", it.Delivery, deliveryFinished)
	}
}

// A document review the owner answers while the twin decides is his: the
// twin's park loses the race (owner_first) and nothing is told (WATCHMAN-02).
func TestTwin_ReviewDocParkLosesToOwnerAnswer(t *testing.T) {
	e := newTwinEnv(t)
	askID, itemID := e.reviewAsk(planDoc + "\nRename TestProj14_FinishGate.\n")
	e.specReview(askID, "done", "", specResult(t))
	e.decideFn = func(context.Context, watchman.Item) (watchman.Decision, error) {
		_, err := e.db.Exec(`UPDATE owner_asks SET status = 'answered', answer = '{"verdict":"approved"}' WHERE id = ?`, askID)
		e.must(err)
		return docDecision(ChoiceOwner), nil
	}
	e.run()
	if it := e.item(itemID); it.State != "done" || it.Outcome != OutcomeOwnerFirst || it.ParkReason != "" {
		t.Fatalf("item = %s/%s %q, want owner_first, no park", it.State, it.Outcome, it.ParkReason)
	}
	if lines := e.lines(); len(lines) != 0 {
		t.Fatalf("lines = %q, want nothing told", lines)
	}
}

// A round the owner sends while the twin decides is his: the twin's park
// finishes owner_first and nothing is told (the finish gate keys off his
// round now).
func TestTwin_ReviewCodeParkLosesToOwnerRound(t *testing.T) {
	e := newReviewEnv(t)
	e.twin.d.PRBase = nil // the Approve parks: reasonPRBaseUnknown
	e.decideFn = func(context.Context, watchman.Item) (watchman.Decision, error) {
		_, err := e.db.Exec(`UPDATE review_rounds SET status = 'sent' WHERE session_id = ? AND status = 'open'`, e.session)
		e.must(err)
		return reviewDecision(ReviewApprove), nil
	}
	itemID := e.queueReview()
	e.run()
	if it := e.item(itemID); it.State != "done" || it.Outcome != OutcomeOwnerFirst || it.ParkReason != "" {
		t.Fatalf("item = %s/%s %q, want owner_first, no park", it.State, it.Outcome, it.ParkReason)
	}
	if lines := e.lines(); len(lines) != 0 {
		t.Fatalf("lines = %q, want nothing told", lines)
	}
}

// A kept-moving park whose session got the owner's round meanwhile is his:
// owner_first, nothing told (the finish gate keys off his round now).
func TestTwin_ReviewCodeKeptMovingLosesToOwnerRound(t *testing.T) {
	e := newReviewEnv(t)
	tree := 1
	e.decideFn = func(context.Context, watchman.Item) (watchman.Decision, error) {
		e.baseMu.Lock()
		tree++
		e.place.Round.TreeSHA = fmt.Sprintf("t%d", tree)
		last := tree == MaxMoves+1
		e.baseMu.Unlock()
		if last { // the owner sends his round while the last move happens
			_, err := e.db.Exec(`UPDATE review_rounds SET status = 'sent' WHERE session_id = ? AND status = 'open'`, e.session)
			e.must(err)
		}
		return reviewDecision(ReviewApprove), nil
	}
	itemID := e.queueReview()
	for i := 1; i <= MaxMoves; i++ {
		_, err := e.db.Exec(`UPDATE watchman_items SET not_before = NULL WHERE id = ?`, itemID)
		e.must(err)
		e.run()
	}
	if it := e.item(itemID); it.State != "done" || it.Outcome != OutcomeOwnerFirst || it.ParkReason != "" {
		t.Fatalf("item = %s/%s %q, want owner_first, no park", it.State, it.Outcome, it.ParkReason)
	}
	if lines := e.lines(); len(lines) != 0 {
		t.Fatalf("lines = %q, want nothing told", lines)
	}
}

// A park line the session cannot take now (a permission prompt) is dropped,
// never typed by a later delivery pass.
func TestTwin_ReviewParkLineNeverHeld(t *testing.T) {
	e := newReviewEnv(t)
	e.twin.d.PRBase = nil
	_, err := e.db.Exec(`UPDATE terminal_sessions SET agent_state = 'approval', agent_state_at = ? WHERE id = ?`,
		db.AgentStateStamp(time.Now()), e.session)
	e.must(err)
	itemID := e.queueReview()
	e.run()
	if it := e.item(itemID); it.Outcome != OutcomeParked || it.Delivery != askanswer.DeliveryHeld {
		t.Fatalf("item = %s %q, want parked with delivery held", it.Outcome, it.Delivery)
	}
	_, err = e.db.Exec(`UPDATE terminal_sessions SET agent_state = 'waiting', agent_state_at = ? WHERE id = ?`,
		db.AgentStateStamp(time.Now()), e.session)
	e.must(err)
	e.twin.d.Answerer.DeliverHeld(context.Background())
	if n := e.port.delivered(); n != 0 {
		t.Fatalf("%d lines typed later, want none", n)
	}
}

// A park line that does not reach the session is recorded and never tried
// again; the item stays parked, and the stall watch pings the stopped
// session (spec 2026-12-08 §3: the line lost, the watch is the backstop) —
// the state of session 374: a held handover of an ask the twin answered.
func TestTwin_ReviewParkLineLostStallPings(t *testing.T) {
	for _, c := range []struct {
		name, port, outcome string // port: what the session-host answers
		gone                bool
	}{{"cannot type", askanswer.DeliverNoPasteMode, askanswer.DeliveryCannotType, false}, {"no session", "", askanswer.DeliveryNoSession, true}} {
		t.Run(c.name, func(t *testing.T) {
			e := newReviewEnv(t)
			e.twin.d.PRBase = nil // the Approve parks: reasonPRBaseUnknown
			askID, _ := e.fileAsk(asks.KindQuestion, "Left: the CSV import", oneQuestion, "ask")
			_, err := e.db.Exec(`UPDATE owner_asks SET status = 'delivered', answer = '{"note":"ok"}' WHERE id = ?`, askID)
			e.must(err)
			_, err = e.db.Exec(`UPDATE watchman_items SET state = 'done', outcome = 'answered' WHERE ref_kind = 'ask' AND ref_id = ?`, askID)
			e.must(err)
			_, err = e.db.Exec(`INSERT INTO watchman_items (workbench_id, session_id, target_id, kind, ref_kind, ref_id, state, error, created_at)
				VALUES (?, ?, ?, 'handover', 'ask', ?, 'queued', ?, ?)`, e.wb, e.session, e.target, askID, db.WatchmanHandoverHeld,
				time.Now().Format(time.RFC3339Nano))
			e.must(err)
			itemID := e.queueReview()
			e.port.mu.Lock()
			e.port.outcome = c.port
			if c.gone {
				e.port.live[e.session] = false
			}
			e.port.mu.Unlock()
			e.run()
			it := e.item(itemID)
			wantOutcome(t, it, OutcomeParked)
			if it.ParkReason != reasonPRBaseUnknown || it.Delivery != c.outcome {
				t.Fatalf("item = %+v, want parked %q with delivery %q", it, reasonPRBaseUnknown, c.outcome)
			}
			e.port.mu.Lock()
			e.port.outcome, e.port.live[e.session] = "", true
			sent := len(e.port.lines)
			e.port.mu.Unlock()
			e.run()
			if n := e.port.delivered(); n != sent {
				t.Fatalf("the park line was tried again (%d lines, want %d)", n, sent)
			}
			e.stallTwin().CheckStalls(context.Background())
			if lines := e.lines(); len(lines) != sent+1 || lines[sent] != StallPing {
				t.Fatalf("lines = %q, want the stall ping last", lines)
			}
		})
	}
}

// A document review whose author loop reopens while the twin decides is not
// parked: the park re-reads the spec review and releases the item, decided
// again once the loop ends (spec 2026-12-08-watchman-held-handover §4).
func TestTwin_ReviewDocParkReleasedWhenLoopReopened(t *testing.T) {
	e := newTwinEnv(t)
	askID, itemID := e.reviewAsk(planDoc + "\nRename TestProj14_FinishGate.\n")
	e.specReview(askID, "done", "", specResult(t))
	e.decideFn = func(context.Context, watchman.Item) (watchman.Decision, error) {
		e.specReview(askID, "done", "author", specResult(t))
		return docDecision(ChoiceOwner), nil
	}
	e.run()
	it := e.item(itemID)
	if it.State != "queued" || it.Outcome != "" || it.ParkReason != "" || it.Attempts != 0 {
		t.Fatalf("item = %s/%q park %q attempts %d, want released unspent", it.State, it.Outcome, it.ParkReason, it.Attempts)
	}
	if lines := e.lines(); len(lines) != 0 {
		t.Fatalf("lines = %q, want nothing told", lines)
	}
	if status, _ := e.askAnswer(askID); status != "open" {
		t.Fatalf("ask = %s, want open", status)
	}

	// A spec review that cannot be read still parks (fail closed).
	e2 := newTwinEnv(t)
	askID, itemID = e2.reviewAsk(planDoc + "\nRename TestProj14_FinishGate.\n")
	e2.specReview(askID, "done", "", specResult(t))
	was := readSpecReview
	t.Cleanup(func() { readSpecReview = was })
	reads := 0
	readSpecReview = func(d *db.DB, id int64) (*db.SpecReview, error) {
		reads++
		if reads > 1 {
			return nil, errors.New("spec review unreadable")
		}
		return was(d, id)
	}
	e2.decideFn = func(context.Context, watchman.Item) (watchman.Decision, error) { return docDecision(ChoiceOwner), nil }
	e2.run()
	if got := e2.item(itemID); got.Outcome != OutcomeParked || got.ParkReason != reasonGoalLeavesToOwner {
		t.Fatalf("item = %s/%q park %q, want parked", got.State, got.Outcome, got.ParkReason)
	}
	if reads != 2 {
		t.Fatalf("spec review reads = %d, want the decide's and the park's", reads)
	}
}

// finishParked on the last attempt (a park whose write failed, then failed
// again) still finishes the item parked, tells the session and records the
// delivery (spec 2026-12-08-watchman-held-handover §6).
func TestTwin_FinishParkedOnLastAttemptTellsAndRecords(t *testing.T) {
	e := newReviewEnv(t)
	itemID := e.queueReview()
	it, err := e.db.LeaseArmedWatchmanItem(time.Now(), LeaseFor, nil)
	e.must(err)
	if it == nil || it.ID != itemID {
		t.Fatalf("leased %+v", it)
	}
	j := &job{t: e.twin, parent: context.Background(), it: *it, lease: *it.LeaseUntil}
	j.it.Attempts = MaxAttempts
	o := j.outcome(OutcomeParked)
	o.ParkReason = reasonPRBaseUnknown
	j.parked = &o
	j.fail(context.Background(), errors.New("the park's write failed"))
	got := e.item(itemID)
	wantOutcome(t, got, OutcomeParked)
	if got.ParkReason != reasonPRBaseUnknown {
		t.Fatalf("park reason = %q", got.ParkReason)
	}
	if lines := e.lines(); len(lines) != 1 || lines[0] != codeParkLine(reasonPRBaseUnknown) {
		t.Fatalf("lines = %q, want the park line", lines)
	}
	if got.Delivery != askanswer.DeliverySubmitted {
		t.Fatalf("delivery = %q, want submitted", got.Delivery)
	}
}
