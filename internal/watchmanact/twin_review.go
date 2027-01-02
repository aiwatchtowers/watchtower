package watchmanact

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"watchtower/internal/askanswer"
	"watchtower/internal/asks"
	"watchtower/internal/db"
	"watchtower/internal/gitbin"
	"watchtower/internal/logredact"
	"watchtower/internal/reviewai"
	"watchtower/internal/reviewdiff"
	"watchtower/internal/specreview"
	"watchtower/internal/tools"
	"watchtower/internal/watchman"
	"watchtower/internal/watchmangoal"
)

// Twin reviews (spec 2026-11-16-watchman-design §3, §5, D46): a spec or
// plan review ask (review_doc) gets a verdict with the twin's marks on the
// reviewer's findings, written in the answer's transaction; a session's
// diff (review_code, queued by finish_session) gets a review round — one
// design comment sent as changes, or an Approve. A change to a behavior
// contract or a guard test (ProtectedDoc, ProtectedChange) is the twin's to
// decide: the item carries the contract fact line (Fact, which the model
// reads first) and its options the owner choice (spec 2026-12-08-watchman-reaches-the-goal §1). Before any
// Approve Go parks a diff too large to check, a PR base it cannot read and a
// round with no head; an Approve queues the merge step (merge.go) in its own
// transaction.
//
// Writers and races: review_rounds and review_comments of a session are
// written by the owner (Desktop, `workbench review send|approve`) and by
// the twin; the round's open-state guard decides — the twin's send or
// approve and its item's finish are one transaction, so a round the owner
// sent, approved or commented on first writes nothing of the twin's. Spec
// review marks are written only inside the twin's answer transaction, which
// the owner's answer at the Mac beats by the ask's compare-and-set.

// The twin's review choices (decide options) and the outcomes they finish
// with.
const (
	ReviewApprove   = "approve"
	ReviewChanges   = "changes"
	OutcomeApproved = "approved"
	OutcomeChanges  = "changes"
	// The autofinish outcomes (00215): the PR was merged, the merge waits for
	// the umbrella's end, the owner decided the item first.
	OutcomeMerged        = "merged"
	OutcomeDeferredToEnd = "deferred_to_end"
	OutcomeOverridden    = "overridden"
)

// ReviewOptions are the review choices, in order.
var ReviewOptions = []string{ReviewApprove, ReviewChanges}

// MaxTwinRounds is how many rounds asking for changes the twin sends on one
// session without an Approve before it parks the next review.
const MaxTwinRounds = 3

// prBaseBudget bounds the PR base read (gh); past it the Approve parks.
const prBaseBudget = 30 * time.Second

// reviewWait is how long a review item waits for what it needs (a spec
// review still running, the owner writing review comments).
const reviewWait = time.Minute

// Copy: reasonNoHead is the plan's; the rest is the builder's.
const (
	reasonNoHead           = "the review round has no head — the owner merges it"
	reasonUncommitted      = "the reviewed tree has uncommitted changes — the owner merges it"
	reasonPRBaseUnknown    = "the PR base could not be read — the owner decides the merge target"
	reasonDiffUnchecked    = "the diff is too large to check for protected changes — the owner reviews it"
	reasonRoundCap         = "Watchman sent 3 review rounds on this session without an approval"
	reasonOwnerRoundOpen   = "the owner has a review round of this session open with comments"
	reasonFindingsUnread   = "the spec review's findings could not be read"
	reasonReviewHandedBack = "the twin says this review needs the owner"
	reasonKeptMoving       = "the changes kept moving while Watchman reviewed — the owner reviews them"
	reasonReviewNotQueued  = "the document's review was never queued — the owner reviews it"
	// reasonDocContextUnread parks a verdict-optional review: its context is
	// in the document, which the twin's question decide does not read.
	reasonDocContextUnread = "the decision's context is in a document the twin does not read"
	// reasonReviewQuestionsOwners parks a spec or plan review with questions:
	// the twin writes a verdict only, which leaves the questions unanswered.
	reasonReviewQuestionsOwners = "the review's questions are the owner's"
	changesCommentFallback      = "Watchman asks for changes before this can be approved"
	// reviewSituationLimit caps the diff review's situation, in runes.
	reviewSituationLimit = 16000
)

// errRoundClosed reports a round write whose open-state guard failed: the
// owner sent, approved or commented on the round first.
var errRoundClosed = errors.New("the review round is no longer the twin's to write")

// errRoundMoved reports a round whose place or tree moved after the twin
// checked it (a Refresh or a repoint by the owner): nothing is written and
// the item waits reviewWait to be reviewed again on the new tree.
var errRoundMoved = errors.New("the review round moved after the twin checked it")

// ReviewPlace is a session's review place as it stands, for a twin round:
// Round carries the place, base, tree and head a new round is created on;
// Empty a diff with no changes; Branch the branch whose PR an Approve is
// for; Paths the changed paths (both sides of a rename); Diff the unified
// diff; Stat its per-file stat; Overview the reviewer's cached AI overview
// ("" when none). Unchecked says why the diff cannot be checked for
// protected changes (truncated, a file too large to show); GuardEdit names
// a guard test whose body a hunk changes, found by reading the test files
// (both "" when none).
type ReviewPlace struct {
	Round     db.ReviewRound
	Empty     bool
	Branch    string
	Paths     []string
	Diff      string
	Stat      string
	Overview  string
	Unchecked string
	GuardEdit string
}

// protectedPlace is the park of an Approve on place, with what was found
// (both "" when none): a diff too large to check (fail closed — it cannot
// be read, so neither can its contract fact).
func protectedPlace(place ReviewPlace) (park, why string) {
	if place.Unchecked != "" {
		return reasonDiffUnchecked, place.Unchecked
	}
	return "", ""
}

// deferItem gives the item back to the queue for reviewWait, its attempt
// unspent: it waits for something outside the twin.
func (j *job) deferItem() { j.putBack(false) }

// MaxMoves caps how often a review's diff may move after the decision: the
// MaxMoves-th move parks it for the owner (reasonKeptMoving), so a tree that
// keeps moving is not reviewed, and paid for, over and over. Moves are
// counted apart from attempts.
const MaxMoves = 3

// deferMoved gives back an item whose diff moved after its decision, the
// attempt unspent and the move counted; the MaxMoves-th move parks it, the
// session told (finishParked).
func (j *job) deferMoved(ctx context.Context) {
	if j.it.Moves+1 >= MaxMoves {
		o := j.outcome(OutcomeParked)
		o.ParkReason = reasonKeptMoving
		j.finishParked(ctx, o)
		return
	}
	j.putBack(true)
}

// putBack defers the item for reviewWait with this attempt's cost.
func (j *job) putBack(moved bool) {
	notBefore := j.now().Add(reviewWait)
	if _, err := j.t.d.DB.DeferWatchmanItem(j.it.ID, j.lease, notBefore, j.outcome("").CostUSD, moved, false, j.it.OwnerMergeAsk, j.now()); err != nil {
		log.Printf("watchman twin: %v", err)
		return
	}
	j.t.wakeAt(notBefore)
}

// --- review_doc --------------------------------------------------------

// decideReviewDoc is a design, spec or plan review ask: it waits while the
// review runs or its author loop is open, parks one the project leaves to the
// owner with no model call (reviewIsTwins, WATCHMAN-09), then decides
// approve or changes (or owner, when the document may change a contract: its
// fact line is the item's Fact) over the review's findings, and answers the
// verdict with the twin's marks (AnswerMarks) in one transaction. A review
// with questions parks first, before the spec review is read for its
// findings (a verdict-optional one has none, and a failed read must not turn
// the park into a retry): verdict-optional, its context is in the document
// (reasonDocContextUnread); a design, spec or plan review, its questions are
// the owner's (reasonReviewQuestionsOwners). park itself re-reads the spec
// review (loopReopened), so a review with questions whose review or author
// loop is running is released every ReleaseBackoff while the loop runs, and
// parked once it ends.
func (j *job) decideReviewDoc(ctx context.Context, p asks.Payload) {
	if asks.VerdictOptional(asks.KindReview, j.ask.DocType, p) {
		j.park(ctx, reasonDocContextUnread)
		return
	}
	if len(p.Questions) > 0 {
		j.park(ctx, reasonReviewQuestionsOwners)
		return
	}
	row, err := readSpecReview(j.t.d.DB, j.ask.ID)
	switch {
	case errors.Is(err, db.ErrSpecReviewNotFound):
		row = nil
	case err != nil:
		j.fail(ctx, err)
		return
	}
	if reviewBusy(row) {
		j.deferItem()
		return
	}
	if !j.reviewIsTwins(ctx) {
		return
	}
	if row == nil && j.reviewExpected() {
		// ask_owner commits the ask before it queues the review: a scan in
		// that gap waits, and an ask whose review never got queued (a crash
		// between the two, a failed queue write) goes to the owner unreviewed.
		if j.askAge() < reviewQueueGrace {
			j.deferItem()
		} else {
			j.park(ctx, reasonReviewNotQueued)
		}
		return
	}
	result, loop, err := reviewFindings(row)
	if err != nil {
		log.Printf("watchman twin: item %d: %v", j.it.ID, err)
		j.park(ctx, reasonFindingsUnread)
		return
	}
	var findings []watchman.Finding
	for _, f := range specreview.MarkableFindings(result, loop) {
		// Redacted like the situation; the key stays as it is (marks name it).
		findings = append(findings, watchman.Finding{Key: f.Key, Text: watchman.Redact(f.Text)})
	}
	dir, err := j.t.inventoryDir(ctx, j.it.WorkbenchID, j.ask.DocFolderID)
	unresolved := errors.Is(err, errDocFolderUnresolved)
	if unresolved {
		log.Printf("watchman twin: item %d: %v", j.it.ID, err)
	} else if err != nil {
		j.fail(ctx, err)
		return
	}
	fact := docFact(dir, !unresolved, j.ask.DocSnapshot)
	if !j.decide(ctx, p, watchman.Item{Category: watchman.CategoryReviewDoc, Options: withOwner(ReviewOptions, fact), Findings: findings,
		Situation: watchman.Redact(j.t.goalNotMet(ctx, j.it.TargetID))}, fact) {
		return
	}
	verdict, outcome := asks.VerdictChanges, OutcomeChanges
	if j.dec.Choice == ReviewApprove {
		verdict, outcome = asks.VerdictApproved, OutcomeApproved
	}
	twin := make([]specreview.TwinMark, 0, len(j.dec.Marks))
	for _, m := range j.dec.Marks {
		twin = append(twin, specreview.TwinMark{Key: m.Key, State: m.State, Body: m.Body})
	}
	ans, marks := specreview.AnswerMarks(j.ask.ID, result, loop, twin, verdict, j.ask.DocSnapshot, j.now())
	base := emptyAnswer()
	ans.Answers, ans.Checklist = base.Answers, base.Checklist
	if ans.Comments == nil {
		ans.Comments = base.Comments
	}
	j.answer(ctx, &askanswer.AnswerRequest{Answer: ans, Marks: marks}, j.outcome(outcome))
}

// reviewQueueGrace is how long a spec or plan ask with no spec review row is
// taken to be between its commit and its review's queue write.
const reviewQueueGrace = 2 * time.Minute

// reviewExpected: does ask_owner queue an independent review for this ask's
// document (a spec or a plan, as it classifies them)?
func (j *job) reviewExpected() bool {
	kind := specreview.ClassifyDoc(j.ask.DocType, j.ask.DocPath)
	return kind == specreview.Spec || kind == specreview.Plan
}

// askAge is how long ago the ask was filed; an unreadable stamp reads as
// old (the ask is parked, never decided on a guess).
func (j *job) askAge() time.Duration {
	at, err := time.Parse(time.RFC3339, j.ask.CreatedAt)
	if err != nil {
		return reviewQueueGrace
	}
	return j.now().Sub(at)
}

// readSpecReview reads an ask's spec review (a seam: tests make a later read
// fail).
var readSpecReview = (*db.DB).GetSpecReview

// reviewBusy reports a spec review the twin waits for: queued, running or
// in its author loop (nil: no review, nothing to wait for).
func reviewBusy(row *db.SpecReview) bool {
	return row != nil && (row.Status == "queued" || row.Status == "running" || row.Loop == "author")
}

// loopReopened re-reads, right before a document review's park, whether its
// spec review is busy again (spec 2026-12-08-watchman-held-handover §4): a
// park would leave a card for a review the loop hides. A failed read says
// no, so the park goes (fail closed).
func (j *job) loopReopened() bool {
	row, err := readSpecReview(j.t.d.DB, j.it.RefID)
	if err != nil {
		if !errors.Is(err, db.ErrSpecReviewNotFound) {
			log.Printf("watchman twin: item %d: re-reading the spec review before the park: %v", j.it.ID, err)
		}
		return false
	}
	return reviewBusy(row)
}

// reviewFindings decodes a finished review's result and, when its author
// loop ended, the loop's ledger (non-nil, even empty, as the Desktop
// passes it); no review gives neither.
func reviewFindings(row *db.SpecReview) (*specreview.Result, []specreview.LedgerEntry, error) {
	if row == nil {
		return nil, nil, nil
	}
	var result *specreview.Result
	if row.Status == "done" && row.Result != "" {
		result = &specreview.Result{}
		if err := json.Unmarshal([]byte(row.Result), result); err != nil {
			return nil, nil, fmt.Errorf("the spec review's result: %w", err)
		}
	}
	var loop []specreview.LedgerEntry
	if row.Loop == "owner" {
		loop = []specreview.LedgerEntry{}
		if row.Ledger != "" {
			if err := json.Unmarshal([]byte(row.Ledger), &loop); err != nil {
				return nil, nil, fmt.Errorf("the spec review's ledger: %w", err)
			}
		}
	}
	return result, loop, nil
}

// inventoryDir is the behavior inventory of the folder the review ask's
// document is in (its DocFolderID; the home folder for a legacy ask with
// none); errDocFolderUnresolved when that folder row is gone, not the
// workbench's, or its folder is not on disk.
func (t *Twin) inventoryDir(ctx context.Context, workbenchID int64, docFolder sql.NullInt64) (string, error) {
	return inventoryDir(ctx, t.d.DB, workbenchID, docFolder)
}

func inventoryDir(ctx context.Context, d *db.DB, workbenchID int64, docFolder sql.NullInt64) (string, error) {
	if !docFolder.Valid {
		// A legacy ask from before multi-folder workbenches: the home folder.
		wb, err := d.GetWorkbench(workbenchID)
		if err != nil {
			return "", err
		}
		return filepath.Join(wb.FolderPath, filepath.FromSlash(inventoryName)), nil
	}
	f, err := d.WorkbenchFolderByID(ctx, docFolder.Int64)
	if errors.Is(err, db.ErrWorkbenchNotFound) || (err == nil && f.WorkbenchID != workbenchID) {
		return "", fmt.Errorf("%w: folder %d of workbench %d", errDocFolderUnresolved, docFolder.Int64, workbenchID)
	}
	if err != nil {
		return "", err
	}
	// A moved or unmounted folder still has its row: its missing inventory
	// would read as "no contracts", so a folder not on disk is unresolved too. A
	// missing inventory inside a present folder is harmless (no contracts).
	if st, err := os.Stat(f.FolderPath); err != nil || !st.IsDir() {
		return "", gitErrorf("%w: folder %d (%s) is not on disk", errDocFolderUnresolved, f.ID, logredact.Text(f.FolderPath))
	}
	return filepath.Join(f.FolderPath, filepath.FromSlash(inventoryName)), nil
}

// sessionInventoryDir is the behavior inventory of the folder the item's
// session was started for (db.SessionFolderPath; the home folder for an
// item with no session); errDocFolderUnresolved when the session is gone,
// its folder left the bench or is not on disk.
func (t *Twin) sessionInventoryDir(ctx context.Context, it db.WatchmanItem) (string, error) {
	return sessionInventoryDir(ctx, t.d.DB, it.WorkbenchID, it.SessionID)
}

// sessionInventoryDir takes session 0 for none.
func sessionInventoryDir(ctx context.Context, d *db.DB, workbenchID, sessionID int64) (string, error) {
	if sessionID == 0 {
		return inventoryDir(ctx, d, workbenchID, sql.NullInt64{})
	}
	path, removed, err := d.SessionFolderPath(ctx, sessionID)
	if errors.Is(err, db.ErrTerminalSessionNotFound) {
		return "", fmt.Errorf("%w: session %d", errDocFolderUnresolved, sessionID)
	}
	if err != nil {
		return "", err
	}
	if st, err := os.Stat(path); removed || err != nil || !st.IsDir() {
		return "", gitErrorf("%w: session %d's folder %s is gone", errDocFolderUnresolved, sessionID, logredact.Text(path))
	}
	return filepath.Join(path, filepath.FromSlash(inventoryName)), nil
}

// errDocFolderUnresolved: the ask's recorded document folder is gone, not on
// disk or not of its workbench, so its inventory cannot be read — the review
// gets the "inventory unreadable" fact line.
var errDocFolderUnresolved = errors.New("the document's folder cannot be resolved")

// --- review_code -------------------------------------------------------

// handleReviewCode runs one twin review round on a session's diff. An item
// whose review place moved on (the owner sent a round since it was queued)
// is the owner's (owner_first); a diff with no changes left drops the item
// (finish_session queues a new one when there are changes again).
func (t *Twin) handleReviewCode(parent context.Context, it db.WatchmanItem) {
	j := &job{t: t, parent: parent, it: it, lease: *it.LeaseUntil}
	ctx, cancel := context.WithTimeout(parent, j.lease.Sub(j.now()))
	defer cancel()
	if it.Attempts > MaxAttempts {
		last := it.Error
		if _, note := db.ReadHelperMergeWaits(last); note {
			last = "" // NoteHeldReview's, of an attempt that died
		}
		j.park(ctx, failedReason(last))
		return
	}
	if !j.retarget(ctx) {
		return
	}
	it = j.it
	if covered, err := t.d.DB.NoteHeldReview(ctx, it); err != nil {
		j.fail(ctx, err)
		return
	} else if !covered { // taken back since the lease
		j.release()
		return
	}
	current, err := j.reviewRefCurrent()
	if err != nil {
		j.fail(ctx, err)
		return
	}
	if !current {
		j.finishAlone(j.outcome(OutcomeOwnerFirst))
		return
	}
	rounds, err := t.d.DB.WatchmanTwinReviewRounds(it.SessionID)
	if err != nil {
		j.fail(ctx, err)
		return
	}
	if rounds >= MaxTwinRounds {
		j.park(ctx, reasonRoundCap)
		return
	}
	place, err := t.d.ReviewPlace(ctx, it.WorkbenchID, it.SessionID)
	if err != nil {
		j.fail(ctx, err)
		return
	}
	if place.Empty {
		j.drop()
		return
	}
	round, err := j.roundFor(place)
	if err != nil {
		j.fail(ctx, err)
		return
	}
	if round == nil {
		j.park(ctx, reasonOwnerRoundOpen)
		return
	}
	lines, ok := j.ownerSetLines(ctx, round, place)
	if !ok {
		return
	}
	// The fact is redacted like the situation it used to sit in; the model
	// reads it, the label call and the precedent search never do.
	fact := watchman.Redact(contractFact(place))
	dec, err := t.d.Decide(ctx, watchman.Item{
		WorkbenchID: it.WorkbenchID, ItemID: it.ID, SessionID: it.SessionID, TargetID: it.TargetID, Category: watchman.CategoryReviewCode,
		Options: withOwner(ReviewOptions, fact), Contract: fact != "", Fact: fact,
		Situation: watchman.Redact(reviewSituation(it.Question, t.goalNotMet(ctx, it.TargetID), place)), DecidedBefore: j.now(),
		OwnerLines: lines,
	})
	if err != nil {
		j.decideFailed(ctx, err)
		return
	}
	j.dec = &dec
	switch {
	case fact != "" && isOwner(dec.Choice):
		j.parkReview(ctx, round, place, reasonGoalLeavesToOwner)
	case dec.Handoff == watchman.HandoffOwnerOnly:
		reason := reasonReviewHandedBack
		if r := strings.TrimSpace(dec.Rationale); r != "" {
			reason += ": " + watchman.Clip(r, errorTextLimit)
		}
		j.parkReview(ctx, round, place, reason)
	case dec.Choice == ReviewApprove:
		j.approveRound(ctx, round, place)
	default:
		if j.placeStill(ctx, round, place) && j.ownerSetQuiet(ctx, round, place) {
			j.sendChanges(ctx, round)
		}
	}
}

// placeStill re-reads the session's review place after the decision (git,
// outside any transaction): true when it is still the round's tree and
// place and checked's branch (the one the PR base was read for). A place
// that moved (new commits, a Refresh, a repoint, a branch switch) puts the
// item back for reviewWait, its attempt unspent and the move counted
// (deferMoved: the MaxMoves-th move parks), to be reviewed again on the new
// tree; a read that fails is a failed attempt.
func (j *job) placeStill(ctx context.Context, round *db.ReviewRound, checked ReviewPlace) bool {
	fresh, err := j.t.d.ReviewPlace(ctx, j.it.WorkbenchID, j.it.SessionID)
	if err != nil {
		j.fail(ctx, err)
		return false
	}
	if fresh.Empty || !sameRoundPlace(&fresh.Round, round) || fresh.Branch != checked.Branch {
		log.Printf("watchman twin: item %d: the session's changes moved while it was reviewed; reviewed again", j.it.ID)
		j.deferMoved(ctx)
		return false
	}
	return true
}

// sameRoundPlace reports whether rounds a and b stand on the same place,
// base, tree and head (the merge step merges the head: a commit made while
// the twin decided is reviewed again, never parked on the old head).
func sameRoundPlace(a, b *db.ReviewRound) bool {
	return a.TreeSHA == b.TreeSHA && a.HeadSHA == b.HeadSHA && a.BaseSHA == b.BaseSHA && a.Source == b.Source &&
		a.FolderRoot == b.FolderRoot && a.Branch == b.Branch
}

// checkRoundTx re-reads the round inside the write's transaction: an open
// round whose place or tree is no longer what the twin checked is
// errRoundMoved (a round no longer open is left to the write's own guard).
func (j *job) checkRoundTx(tx *sql.Tx, round *db.ReviewRound) error {
	cur, err := j.t.d.DB.ReviewRoundTx(tx, round.ID)
	if err != nil {
		return err
	}
	if cur.Status == "open" && !sameRoundPlace(cur, round) {
		return errRoundMoved
	}
	return nil
}

// reviewRefCurrent reports whether the item still reviews what follows the
// session's last sent round: its ref is the session before any round, then
// that round (the finish gate's keying).
func (j *job) reviewRefCurrent() (bool, error) {
	last, err := j.t.d.DB.LastSentReviewRound(j.it.WorkbenchID, j.it.SessionID)
	if err != nil {
		return false, err
	}
	return j.refIs(last), nil
}

// refIs reports whether the item's ref is the key last (the session's last
// sent round, nil before any) gives.
func (j *job) refIs(last *db.ReviewRound) bool {
	if j.it.RefKind == "round" {
		return last != nil && last.ID == j.it.RefID
	}
	return last == nil
}

// roundFor is the open round the twin reviews on place: the session's open
// round moved onto place when it has no comment (one the twin opened before
// a restart, or the owner's untouched one), else a new round linked to the
// last sent one. nil when the open round holds comments: the owner is
// reviewing.
func (j *job) roundFor(place ReviewPlace) (*db.ReviewRound, error) {
	d := j.t.d.DB
	r := place.Round
	r.ProjectID = j.it.WorkbenchID
	r.SessionID = sql.NullInt64{Int64: j.it.SessionID, Valid: true}
	open, err := d.OpenReviewRound(j.it.WorkbenchID, j.it.SessionID)
	if err != nil {
		return nil, err
	}
	if open != nil {
		comments, err := d.ReviewRoundComments(open.ID)
		if err != nil {
			return nil, err
		}
		if len(comments) > 0 {
			return nil, nil
		}
		r.ID, r.PrevRoundID, r.Mode = open.ID, open.PrevRoundID, open.Mode
		if err := d.RepointReviewRound(r); err != nil {
			return nil, err
		}
		return &r, nil
	}
	last, err := d.LastSentReviewRound(j.it.WorkbenchID, j.it.SessionID)
	if err != nil {
		return nil, err
	}
	if last != nil {
		r.PrevRoundID, r.Mode = sql.NullInt64{Int64: last.ID, Valid: true}, last.Mode
	}
	if r.ID, err = d.CreateReviewRound(r); err != nil {
		return nil, err
	}
	return &r, nil
}

// goalNotMet lists the criteria of the goal over targetID the judge marked
// not met, each with its reason, for a review of that work; "" without a
// goal or such a criterion. A read that fails is logged: the review goes on
// without it.
func (t *Twin) goalNotMet(ctx context.Context, targetID int64) string {
	if targetID == 0 {
		return ""
	}
	goalTarget, err := db.WatchmanGoalFor(ctx, t.d.DB, targetID)
	if err != nil || goalTarget == 0 {
		if err != nil {
			log.Printf("watchman twin: reading the goal over target %d: %v", targetID, err)
		}
		return ""
	}
	goal, err := watchmangoal.Get(ctx, t.d.DB, goalTarget)
	if err != nil {
		log.Printf("watchman twin: reading the goal over target %d: %v", targetID, err)
		return ""
	}
	var b strings.Builder
	for _, c := range goal.Criteria {
		if c.Verdict != "not_met" {
			continue
		}
		b.WriteString("\n- " + watchman.OneLine(c.Text, judgeTextMax))
		if c.Why != "" {
			b.WriteString(": " + watchman.OneLine(c.Why, judgeTextMax))
		}
	}
	if b.Len() == 0 {
		return ""
	}
	return "The goal's criteria that were not met when last judged:" + b.String()
}

// reviewSituation is what the model reviews: the session's summary, the
// reviewer's AI overview and the diff stat. The contract fact line is the
// item's Fact, which the model reads first and the clip never reaches.
// notMet (goalNotMet) stands before the long parts, so the clip leaves it.
func reviewSituation(summary, notMet string, place ReviewPlace) string {
	parts := []string{"A coding session finished and asks for a review of its changes."}
	if notMet != "" {
		parts = append(parts, notMet)
	}
	if s := strings.TrimSpace(summary); s != "" {
		parts = append(parts, "The session's summary:\n"+s)
	}
	if o := strings.TrimSpace(place.Overview); o != "" {
		parts = append(parts, "The reviewer's AI overview of the changes:\n"+o)
	} else {
		parts = append(parts, "No AI overview of the changes was made.")
	}
	if s := strings.TrimSpace(place.Stat); s != "" {
		parts = append(parts, "Changed files:\n"+s)
	}
	return watchman.Clip(strings.Join(parts, "\n\n"), reviewSituationLimit)
}

// approveRound approves the round unless Go parks it: a diff too large to
// check, a PR whose base is unknown, a round with no head (nothing to merge
// against), or a head whose tree is not the reviewed one (uncommitted
// changes). Every park and the Approve itself wait until the place is
// checked again (placeStill): a tree that moved is reviewed again, never
// parked on what it no longer is. The Approve queues the round's merge item
// in its own transaction (spec 2026-12-01-watchman-autofinish §1): a crash
// leaves both or neither. A helper working on its parent's branch queues none
// while that parent works (sharesParentBranch): the branch is the parent's to
// merge, with what it has not finished yet. A sub-session Watchman has through
// its parent only queues none on any branch. What the owner wrote in any session
// of the work since the decision drops it (ownerSetQuiet).
func (j *job) approveRound(ctx context.Context, round *db.ReviewRound, place ReviewPlace) {
	park, why := protectedPlace(place)
	if park == "" {
		var ok bool
		if park, ok = j.prBasePark(ctx, round, place); !ok {
			return
		}
		why = park
	}
	if park == "" && strings.TrimSpace(round.HeadSHA) == "" {
		park, why = reasonNoHead, reasonNoHead
	}
	if park == "" {
		// The merge step merges the head, so the head must be what was
		// reviewed: a tree with uncommitted changes is not its head's.
		same, err := j.headIsTree(ctx, round)
		if err != nil {
			j.fail(ctx, err)
			return
		}
		if !same {
			park, why = reasonUncommitted, reasonUncommitted
		}
	}
	if park != "" {
		log.Printf("watchman twin: item %d: %s", j.it.ID, why)
		j.parkReview(ctx, round, place, park)
		return
	}
	if !j.placeStill(ctx, round, place) {
		return
	}
	parent, err := j.sharesParentBranch(ctx, place)
	if err != nil {
		j.fail(ctx, err)
		return
	}
	if !j.ownerSetQuiet(ctx, round, place) {
		return
	}
	o := j.outcome(OutcomeApproved)
	o.RoundID = round.ID
	waits := false
	err = j.t.d.DB.WithTx(func(tx *sql.Tx) error {
		if err := j.checkRoundTx(tx, round); err != nil {
			return err
		}
		ok, err := j.t.d.DB.ApproveReviewRoundTx(tx, j.it.WorkbenchID, round.ID, false)
		if err != nil {
			return err
		}
		if !ok {
			return errRoundClosed
		}
		if err := j.saveOwnerSetTx(tx, round, place); err != nil {
			return err
		}
		if mark, err := j.leftToParentTx(ctx, tx, place.Branch); err != nil {
			return err
		} else if mark != nil {
			// Watchman merges nothing of it. The mark has the pass watch whether
			// the parent takes the branch (leaveToParent).
			waits, parent = true, mark.Parent
			o.Error = mark.String()
			return j.finishTx(tx, o)
		}
		if parent != 0 {
			// Read again: with the parent finished meanwhile nobody else merges
			// the branch, so the helper's merge is queued. Otherwise the mark
			// keeps it owed until the parent lands it or goes
			// (releaseHelperMerges).
			now, err := db.HelperLiveParent(ctx, tx, j.it.SessionID)
			if err != nil {
				return err
			}
			if waits = now == parent; waits {
				o.Error = db.HelperMergeWaits(parent, place.Branch)
				return j.finishTx(tx, o)
			}
		}
		// The target the session has now: it may have moved while the twin
		// decided (retarget).
		target, err := db.HelperTarget(ctx, tx, j.it.SessionID, j.it.TargetID)
		if err != nil {
			return err
		}
		if _, _, err := db.QueueWatchmanMergeTx(tx, db.WatchmanItem{WorkbenchID: j.it.WorkbenchID, SessionID: j.it.SessionID,
			TargetID: target, RefKind: "round", RefID: round.ID, ApprovedHead: round.HeadSHA,
			Question: place.Branch, CreatedAt: j.now()}); err != nil {
			return err
		}
		return j.finishTx(tx, o)
	})
	if err == nil && waits {
		log.Printf("watchman twin: item %d: approved; no merge queued, branch %[3]s is parent session %[2]d's to merge", j.it.ID, parent, place.Branch)
	}
	j.roundWritten(ctx, err, round.ID, reviewdiff.ApprovedLine(round.ID))
}

// leftToParentTx is the mark of the item's approved branch when the parent
// takes it: Watchman has the session through its parent only, by the target
// the session has now and not the one the item was queued under, or the cover
// went while the twin decided. What the review's start noted
// (db.NoteHeldReview) then tells a deleted parent, whose mark leads to the
// owner's card, from a Take back, whose mark names no cover and leads to
// nothing. Past the item's lease (a Mac that slept) the upkeep may have dropped
// the row the note named, and the two may look the same: errLeaseLost then,
// so nothing is approved (coverDropped). nil = the merge is
// Watchman's.
//
// Other writers: a Take back deletes the row, the upkeep prunes it, another
// decider leases the expired item. The first to commit wins: the first two are
// read here in the Approve's transaction, and the third fails its finish
// (finishTx, a compare-and-set on the lease) whatever this returns.
func (j *job) leftToParentTx(ctx context.Context, tx *sql.Tx, branch string) (*db.HelperMergeMark, error) {
	above, err := db.ParentSessionID(ctx, tx, j.it.SessionID)
	if err != nil {
		return nil, err
	}
	mark := &db.HelperMergeMark{Parent: above, Branch: branch}
	if mark.Via, mark.Target, err = db.WatchmanHeldThrough(ctx, tx, j.it.SessionID); err != nil || mark.Via != 0 {
		return mark, err
	}
	note, noted, err := db.HeldReviewNoteTx(ctx, tx, j.it.ID)
	if err != nil {
		return nil, err
	}
	if noted {
		own, err := db.WatchmanItemArmedTx(tx, j.it.SessionID, 0)
		if err != nil || own {
			return nil, err
		}
		if above == 0 {
			mark.Parent = note.Parent
		}
		held, err := db.HelperMergeHeld(ctx, tx, note)
		if err != nil {
			return nil, err
		}
		if held {
			mark.Via, mark.Target = note.Via, note.Target
			return mark, nil
		}
		dropped, err := j.coverDropped(ctx, tx, note.Via)
		if err != nil {
			return nil, err
		}
		if dropped {
			return nil, errLeaseLost
		}
		return mark, nil
	}
	if above == 0 {
		return nil, nil
	}
	own, err := db.WatchmanItemArmedTx(tx, j.it.SessionID, j.it.TargetID)
	if err != nil || own {
		return nil, err
	}
	return mark, nil
}

// coverDropped reports whether the upkeep, and not the owner, may have dropped
// the row of via, the session a review's note names. The upkeep keeps that row
// while the review's lease runs, while via is listed and unfinished, and while
// via is listed and finished with the item's session, its live sub-session,
// covered through it (coversWorkSQL in db; read here for a direct child only).
// A row gone in those cases went by a Take back or a reached goal, and the
// approval stands (WATCHMAN-04). Any other via, one taken back that then went
// included, cannot be told from a dropped one: dropped.
//
// Known limit. coverDropped reads the sessions as they are at the approval,
// and the upkeep pruned by what they were then. Past the review's lease the
// upkeep drops the row of a parent that at that moment is finished, deleted or
// being deleted, when nothing else keeps the row and no listed sub-session
// covered through it is unfinished or has work left. For example, the parent's
// or the sub-session's delete was requested, the sub-session was finished with
// no work left, or it sat under another armed target. If by the late approval
// the parent is listed and unfinished, or listed and finished with the
// sub-session its live direct child, the missing row can read as a Take back
// that did not happen. The round is then approved with no cover named, so this
// cover queues no merge by Watchman and files no card. The branch can still be
// merged by the session directly above the sub-session, if that one is listed,
// unfinished and merges it itself, or by Watchman, if it has the work in its
// own right: the sub-session, its target now, or a target above that one is
// handed over (QueueLeftHelperMerge). Otherwise the branch can stay unmerged,
// and the owner may not be told.
func (j *job) coverDropped(ctx context.Context, tx *sql.Tx, via int64) (bool, error) {
	if via == 0 || !j.now().Truncate(time.Second).After(j.lease) {
		return false, nil
	}
	var kept bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM terminal_sessions v
		WHERE v.id = ? AND v.`+db.NotDeletingSQL+` AND (v.finished_at IS NULL
		  OR EXISTS (SELECT 1 FROM terminal_sessions c WHERE c.id = ? AND c.parent_session_id = v.id
			AND c.project_id = v.project_id AND c.finished_at IS NULL AND c.`+db.NotDeletingSQL+`)))`,
		via, j.it.SessionID).Scan(&kept); err != nil {
		return false, fmt.Errorf("reading session %d, which covered item %d: %w", via, j.it.ID, err)
	}
	return !kept, nil
}

// sharesParentBranch is the working, covered parent of a helper (a session
// that inherited its target, db.HelperLiveParent) whose review place is on the
// branch place is on, in the same repository, whatever tip each has. 0 for a
// helper on a branch of its own and for any other session. A branch name and
// tip alone do not tell: two clones may have both.
func (j *job) sharesParentBranch(ctx context.Context, place ReviewPlace) (int64, error) {
	parent, err := db.HelperLiveParent(ctx, j.t.d.DB, j.it.SessionID)
	if err != nil || parent == 0 {
		return 0, err
	}
	above, err := j.t.d.ReviewPlace(ctx, j.it.WorkbenchID, parent)
	if err != nil {
		return 0, fmt.Errorf("reading the place of parent session %d: %w", parent, err)
	}
	same, err := j.t.sameBranch(ctx, above, place.Branch, place.Round.FolderRoot)
	if err != nil || !same {
		return 0, err
	}
	return parent, nil
}

// headIsTree reports whether round's head commit has exactly the tree the
// round reviewed (git, in the round's folder).
func (j *job) headIsTree(ctx context.Context, round *db.ReviewRound) (bool, error) {
	out, err := j.t.read(ctx, round.FolderRoot, "git", "rev-parse", "--verify", "--quiet", round.HeadSHA+"^{tree}")
	if err != nil {
		return false, fmt.Errorf("reading the tree of %s: %w", round.HeadSHA, err)
	}
	return strings.TrimSpace(string(out)) == round.TreeSHA, nil
}

// parkReview parks a review decided on round at place, on what the twin
// checked only: the place is read again first (placeStill), and the park is
// finished in a transaction that re-reads the round (checkRoundTx) — a tree,
// place or branch that moved, or a round repointed meanwhile, waits
// reviewWait (deferMoved) instead of parking on a stale diff; a round the
// owner sent or approved meanwhile is his (roundClosed: owner_first, the
// session told nothing — the finish gate keys off his round now;
// parkStillOwnTx). The item names the branch, for the owner's approval of it
// (db.ApproveReviewRoundOn).
func (j *job) parkReview(ctx context.Context, round *db.ReviewRound, place ReviewPlace, reason string) {
	if !j.placeStill(ctx, round, place) {
		return
	}
	o := j.outcome(OutcomeParked)
	o.ParkReason, o.Error = reason, db.ReviewLeftOn(place.Branch)
	j.parked = &o
	err := j.t.d.DB.WithTx(func(tx *sql.Tx) error {
		if err := j.checkRoundTx(tx, round); err != nil {
			return err
		}
		if err := j.parkStillOwnTx(tx); err != nil {
			return err
		}
		return j.finishTx(tx, o)
	})
	switch {
	case errors.Is(err, errLeaseLost):
		log.Printf("watchman twin: item %d: lease lost, nothing written", j.it.ID)
	case errors.Is(err, errRoundMoved):
		j.deferMoved(ctx)
	case err == nil || errors.Is(err, errReviewKeyMoved) || errors.Is(err, errKindChanged):
		j.parkSettled(ctx, err, o)
	default:
		j.fail(ctx, err)
	}
}

// deliveryFinished is a park line's delivery when the session had already
// finished (finish_session) and was not told.
const deliveryFinished = "finished"

// tellReviewPark tells the session of a review the twin just finished
// parked, for any reason, that it waits for the owner (spec 2026-12-08 §3):
// a code review that finish_session passes now, a document review to work
// around. Other kinds tell nothing here. The line goes once
// (DeliverLineOnce: one the session cannot take now is dropped, never typed
// later when it may be stale); the result is recorded on the item and logged
// when the line did not reach the session — a stopped session is pinged by
// the stall watch, whose ping asks for finish_session, unless an open ask of
// the owner's holds it. A session whose agent already called finish_session
// (finished_at set) is told nothing: deliveryFinished is recorded instead.
func (j *job) tellReviewPark(ctx context.Context, reason string) {
	var line string
	switch j.it.Kind {
	case "review_code":
		line = "Watchman: the review of your changes waits for the owner (" + reason +
			"). finish_session passes now — call it unless you already did, with handover_ask_id for anything left."
	case "review_doc":
		line = fmt.Sprintf("Watchman: the review of ask #%d waits for the owner (%s). Keep working on what does not depend on it.",
			j.it.RefID, reason)
	default:
		return
	}
	if j.it.SessionID == 0 {
		return
	}
	delivery := deliveryFinished
	finished, err := j.t.d.DB.TerminalSessionFinished(j.it.SessionID)
	if err != nil {
		// Unknown: tell it (a line too many beats a silent wait).
		log.Printf("watchman twin: item %d: %v", j.it.ID, err)
	}
	if !finished {
		delivery = j.t.d.Answerer.DeliverLineOnce(ctx, j.it.SessionID, line)
	}
	if err := j.t.d.DB.NoteWatchmanItemDelivery(j.it.ID, delivery); err != nil {
		log.Printf("watchman twin: %v", err)
	}
	if delivery != askanswer.DeliverySubmitted && delivery != askanswer.DeliveryTyped {
		log.Printf("watchman twin: item %d: the park line did not reach session %d (%s)", j.it.ID, j.it.SessionID, delivery)
	}
}

// prBasePark reads the PR base of place's branch: "" when the Approve may
// go on — a PR with a base, or no PR at all — else its park (the read
// failed). A PR into the default branch is
// approved like any other: the merge step gates it. ok false when the worker
// stopped meanwhile (the item was handled).
func (j *job) prBasePark(ctx context.Context, round *db.ReviewRound, place ReviewPlace) (park string, ok bool) {
	if j.t.d.PRBase == nil {
		return reasonPRBaseUnknown, true
	}
	bctx, cancel := context.WithTimeout(ctx, prBaseBudget)
	_, def, err := j.t.d.PRBase(bctx, round.FolderRoot, place.Branch)
	cancel()
	if ctx.Err() != nil {
		j.fail(ctx, ctx.Err())
		return "", false
	}
	if err != nil || def == "" {
		if err != nil {
			log.Printf("watchman twin: item %d: reading the PR base: %v", j.it.ID, err)
		}
		return reasonPRBaseUnknown, true
	}
	// base "" is a branch with no PR yet: the merge step opens one or checks
	// the umbrella (spec 2026-12-01-watchman-autofinish §1).
	return "", true
}

// sendChanges sends the round with one design comment, the twin's
// rationale, as a request for changes — only while the round holds no
// comment of the owner's.
func (j *job) sendChanges(ctx context.Context, round *db.ReviewRound) {
	body := strings.TrimSpace(j.dec.Rationale)
	if body == "" {
		body = changesCommentFallback
	}
	o := j.outcome(OutcomeChanges)
	o.RoundID = round.ID
	sent := 0
	err := j.t.d.DB.WithTx(func(tx *sql.Tx) error {
		d := j.t.d.DB
		if err := j.checkRoundTx(tx, round); err != nil {
			return err
		}
		n, err := d.ReviewRoundCommentCountTx(tx, round.ID)
		if err != nil {
			return err
		}
		if n > 0 {
			return errRoundClosed
		}
		if err := d.AddReviewDesignCommentTx(tx, round.ID, round.TreeSHA, body); err != nil {
			return err
		}
		var ok bool
		if sent, ok, err = d.SendReviewRoundTx(tx, j.it.WorkbenchID, round.ID); err != nil {
			return err
		}
		if !ok {
			return errRoundClosed
		}
		return j.finishTx(tx, o)
	})
	j.roundWritten(ctx, err, round.ID, reviewdiff.DeliveryLine(round.ID, sent))
}

// roundWritten settles a round write: a written one has its line delivered
// into the session (held while the session cannot take it); a round the
// owner closed first finishes the item owner_first; one the owner is
// writing comments in waits.
func (j *job) roundWritten(ctx context.Context, err error, roundID int64, line string) {
	switch {
	case errors.Is(err, errLeaseLost):
		log.Printf("watchman twin: item %d: lease lost, nothing written", j.it.ID)
	case errors.Is(err, errKindChanged):
		j.release()
	case errors.Is(err, errRoundMoved):
		j.deferMoved(ctx)
	case errors.Is(err, errRoundClosed):
		j.roundClosed(ctx, roundID)
	case err != nil:
		j.fail(ctx, err)
	default:
		// A round line goes natively; held, its final outcome reaches the
		// journal through the Answerer's OnHeldDone.
		delivery := j.t.d.Answerer.DeliverRoundLine(ctx, j.it.SessionID, roundID, line)
		if err := j.t.d.DB.NoteWatchmanItemDelivery(j.it.ID, delivery); err != nil {
			log.Printf("watchman twin: %v", err)
		}
	}
}

// roundClosed is a twin round write that lost to the owner: a round he sent
// or approved is his (owner_first — his round is the session's last now,
// so the finish gate reviews what follows it); a round still open got his
// comments, and the item waits (the next attempt parks on them).
func (j *job) roundClosed(ctx context.Context, roundID int64) {
	r, err := j.t.d.DB.ReviewRoundByID(roundID)
	switch {
	case err != nil:
		j.fail(ctx, err)
	case r == nil:
		j.release()
	case r.Status != "open":
		o := j.outcome(OutcomeOwnerFirst)
		o.RoundID = roundID
		j.finishAlone(o)
	default:
		j.deferItem()
	}
}

// --- live review place and PR base ---------------------------------------

// LiveReviewPlace is TwinDeps.ReviewPlace over the session's review place
// as the finish gate reads it (tools.SnapshotReviewSession), so the twin and
// the gate agree on its tree and on an empty diff: the round's place and
// snapshot, the diff from its base, a changed test file that declares a
// guard test (read at both sides), and the reviewer's overview cached for that tree
// and the session's intent. A folder that is not a repository has nothing
// to review (Empty).
func LiveReviewPlace(d *db.DB) func(ctx context.Context, workbenchID, sessionID int64) (ReviewPlace, error) {
	return func(ctx context.Context, workbenchID, sessionID int64) (ReviewPlace, error) {
		p, err := d.GetWorkbench(workbenchID)
		if err != nil {
			return ReviewPlace{}, err
		}
		snap, err := tools.SnapshotReviewSession(ctx, d, p, sessionID)
		if errors.Is(err, reviewdiff.ErrNotRepository) {
			return ReviewPlace{Empty: true}, nil
		}
		if err != nil || snap.Empty {
			return ReviewPlace{Empty: snap.Empty}, reviewError(err)
		}
		branch := snap.Branch
		if branch == "" {
			if branch, err = snap.Repo.HeadBranch(ctx); err != nil {
				return ReviewPlace{}, reviewError(err)
			}
		}
		diff, err := snap.Repo.Diff(ctx, snap.Base, snap.Tree)
		if err != nil {
			return ReviewPlace{}, reviewError(err)
		}
		place := ReviewPlace{
			Round: db.ReviewRound{Source: snap.Source, Branch: snap.Branch, FolderRoot: snap.Folder,
				BaseSHA: snap.Base, BaseLabel: snap.BaseLabel, TreeSHA: snap.Tree, HeadSHA: snap.Head},
			Branch: branch,
		}
		place.Paths, place.Diff, place.Stat, place.Unchecked = renderDiff(diff)
		read := func(tree, path string) (reviewdiff.Side, error) { return snap.Repo.File(ctx, tree, path) }
		if place.GuardEdit, err = guardEdits(read, snap.Base, snap.Tree, diff); err != nil {
			return ReviewPlace{}, reviewError(err)
		}
		place.Overview = cachedOverview(ctx, d, p, sessionID, snap.Tree, snap.Base)
		return place, nil
	}
}

// renderDiff is a diff's changed paths (both sides of a rename), its
// unified text (file headers and hunks) and its per-file stat; unchecked
// says why the text does not hold every changed line (a truncated diff, a
// binary file — `-diff` in .gitattributes makes any file one —, a file
// collapsed as too large or with changes but no hunks), "" when it does.
func renderDiff(d reviewdiff.Diff) (paths []string, unified, stat, unchecked string) {
	var u, st strings.Builder
	for _, f := range d.Files {
		paths = append(paths, f.Path)
		if f.OldPath != "" && f.OldPath != f.Path {
			paths = append(paths, f.OldPath)
		}
		old := f.OldPath
		if old == "" {
			old = f.Path
		}
		fmt.Fprintf(&u, "diff --git a/%s b/%s\n", old, f.Path)
		for _, h := range f.Hunks {
			u.WriteString(h.Header + "\n")
			for _, l := range h.Lines {
				u.WriteString(l + "\n")
			}
		}
		fmt.Fprintf(&st, "%s %s +%d -%d\n", f.Status, f.Path, f.Additions, f.Deletions)
		if unchecked == "" && (f.Binary || f.CollapsedReason == "too_large" || (f.Additions+f.Deletions > 0 && len(f.Hunks) == 0)) {
			unchecked = "the changes of " + f.Path + " are not shown"
		}
	}
	if d.Truncated {
		st.WriteString("(the diff is truncated)\n")
		unchecked = "the diff is truncated"
	}
	return paths, u.String(), st.String(), unchecked
}

// isTestFile reports a Go or Swift test file, where guard tests live.
func isTestFile(path string) bool {
	if strings.HasSuffix(path, "_test.go") {
		return true
	}
	return strings.HasSuffix(path, ".swift") && (strings.HasSuffix(path, "Tests.swift") || strings.Contains("/"+path, "/Tests/"))
}

// guardDeclNameRe is guardDeclRe with the whole test name as group 1.
var guardDeclNameRe = regexp.MustCompile(`\bfunc\s+([Tt]est[A-Za-z]+[0-9]{2}_\w*)`)

// guardEdits names the first changed test file that declares a guard test
// on either side — at tree or at base — "" when none: any edit to such a
// file gives the review the contract fact line (where in the file the edit
// lands is not judged). read reads a file at a tree; a test file it cannot
// read as text (too large, binary) is named too.
func guardEdits(read func(tree, path string) (reviewdiff.Side, error), base, tree string, d reviewdiff.Diff) (string, error) {
	for _, f := range d.Files {
		if !isTestFile(f.Path) && !isTestFile(f.OldPath) {
			continue
		}
		old := f.OldPath
		if old == "" {
			old = f.Path
		}
		for _, side := range [][2]string{{tree, f.Path}, {base, old}} {
			s, err := read(side[0], side[1])
			if err != nil {
				return "", err
			}
			if !s.Exists {
				continue
			}
			if s.TooLarge || s.Binary {
				return side[1] + " cannot be read to check its guard tests", nil
			}
			if m := guardDeclNameRe.FindStringSubmatch(s.Text); m != nil {
				return "the change edits " + side[1] + ", which declares guard test " + m[1], nil
			}
		}
	}
	return "", nil
}

// cachedOverview renders the reviewer's overview cached for the session's
// intent at tree; "" when there is none or it cannot be read (logged).
func cachedOverview(ctx context.Context, d *db.DB, p *db.Workbench, sessionID int64, tree, base string) string {
	in, err := tools.ReviewOverviewInput(ctx, d, p, sessionID)
	if err != nil {
		log.Printf("watchman twin: session %d: reading the review intent: %v", sessionID, reviewError(err))
		return ""
	}
	js, ok, err := d.ReviewOverviewJSON(p.ID, tree, base, reviewai.IntentHash(in.Intent, in.Notes))
	if err != nil || !ok {
		if err != nil {
			log.Printf("watchman twin: session %d: reading the review overview: %v", sessionID, err)
		}
		return ""
	}
	var ov reviewai.Overview
	if err := json.Unmarshal([]byte(js), &ov); err != nil {
		log.Printf("watchman twin: session %d: the cached review overview does not decode: %v", sessionID, err)
		return ""
	}
	lines := []string{strings.TrimSpace(ov.Summary)}
	for _, c := range ov.Coverage {
		lines = append(lines, fmt.Sprintf("- %s: %s", c.Status, c.Item))
	}
	for _, r := range ov.Risk {
		lines = append(lines, fmt.Sprintf("- risk %s in %s: %s", r.Level, r.Path, r.Why))
	}
	for _, x := range ov.OutOfScope {
		lines = append(lines, "- out of scope: "+x)
	}
	return strings.TrimSpace(strings.Join(lines, "\n"))
}

// GHPRBase is TwinDeps.PRBase through gh: the base of branch's PR (ReadPR,
// by head) and the repository's default branch, both read in folder; base ""
// with no error when the branch has no PR. run is CheckProtection's runner.
func GHPRBase(run func(ctx context.Context, dir, name string, args ...string) ([]byte, error)) func(ctx context.Context, folder, branch string) (string, string, error) {
	return func(ctx context.Context, folder, branch string) (string, string, error) {
		if branch == "" {
			return "", "", errors.New("the session has no branch")
		}
		pr, err := ReadPR(ctx, run, folder, branch)
		if err != nil {
			return "", "", err
		}
		var base string
		if pr != nil {
			if base = strings.TrimSpace(pr.BaseRef); base == "" || strings.ContainsAny(base, " \n") {
				return "", "", errors.New("gh answered something that is not a branch name")
			}
		}
		def, err := DefaultBranch(ctx, run, folder)
		if err != nil {
			return "", "", err
		}
		return base, def, nil
	}
}

// ExecRun runs name args… in dir and returns its stdout (GHPRBase's
// runner in the daemon, and the twin's default Run).
func ExecRun(ctx context.Context, dir, name string, args ...string) ([]byte, error) {
	c := exec.CommandContext(ctx, name, args...) // #nosec G204 -- fixed binaries (gh, git), explicit args
	c.Dir = dir
	out, err := c.Output()
	if err != nil {
		return out, startError(err)
	}
	return out, nil
}

// GitRead is TwinDeps.ReadRun in the daemon: a git read runs the git
// gitbin.Locate found with gitbin.ReadArgs (no fsmonitor command, no hook,
// no signature program, whatever the checkout's config says) under
// gitbin.Exec's non-interactive environment; any other command runs as
// ExecRun does. merge-tree reads blobs, which git would fetch from origin in a
// partial clone: there it fails instead (GIT_NO_LAZY_FETCH, and no allowed
// protocol for a git older than that variable). A failed git keeps exec's error (its exit code) and adds
// git's stderr, which only logredact.Full shows (gitlog.go).
func GitRead(ctx context.Context, dir, name string, args ...string) ([]byte, error) {
	if name != "git" {
		return ExecRun(ctx, dir, name, args...)
	}
	bin, ok := gitbin.Locate()
	if !ok {
		return nil, gitbin.ErrUnavailable
	}
	var env []string
	if slices.Contains(args, "merge-tree") {
		env = gitbin.NoLazyFetchEnv()
	}
	out, stderr, err := gitbin.ExecEnv(ctx, dir, env, nil, bin, gitbin.ReadArgs(args...)...)
	if err != nil {
		if msg := strings.TrimSpace(string(stderr)); msg != "" {
			return out, gitErrorf("%w: %s", startError(err), logredact.Text(msg))
		}
		return out, startError(err)
	}
	return out, nil
}
