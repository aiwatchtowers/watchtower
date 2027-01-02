package watchmanact

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"watchtower/internal/askanswer"
	"watchtower/internal/db"
	"watchtower/internal/digest"
	"watchtower/internal/fsutil"
	"watchtower/internal/logredact"
	"watchtower/internal/ownerlines"
	"watchtower/internal/prompts"
	"watchtower/internal/watchman"
	"watchtower/internal/watchmangoal"
)

// The twin worker's limits (spec 2026-11-16-watchman-design §§4, 7): at most
// MaxDeciding items decide at once, each under a LeaseFor lease; an item
// taken more than MaxAttempts times is parked; a provider refusal is retried
// once after ProviderRetry, then parked.
const (
	MaxDeciding   = 2
	LeaseFor      = 10 * time.Minute
	MaxAttempts   = 3
	ProviderRetry = 15 * time.Minute
	// ReleaseBackoff is how long a released item waits before it is leased
	// again: a release that repeats cannot spin the wake-on-finish.
	ReleaseBackoff = 30 * time.Second
)

// labelTimeout bounds the light-tier park check; an answer later than that
// parks the item (fail closed).
const labelTimeout = 2 * time.Minute

// TwinDeps is what the twin worker runs against. Answerer is the twin's own
// (its own held-line key; the hub keeps another): every answer goes through
// its compare-and-set. Decide is the strong-tier decision (LiveDecide);
// Parked the light-tier label check of an ask's text, which may only add a
// park — an error or a timeout parks. StartSession starts a new session on
// a target for a handover the twin continues (it arms nothing: a new session
// is armed only through its target's arming). Run runs a command in a
// directory and returns its stdout — the live branch and PR base of a
// permission request (git, gh); nil runs it. Clock nil is time.Now.
type TwinDeps struct {
	DB           *db.DB
	Answerer     *askanswer.Answerer
	Decide       func(ctx context.Context, it watchman.Item) (watchman.Decision, error)
	Parked       func(ctx context.Context, text string) (bool, string, error) // light-tier label: may only add a park; an error or timeout parks
	StartSession func(ctx context.Context, workbenchID, targetID int64, brief string) (sessionID int64, err error)
	Run          func(ctx context.Context, dir, name string, args ...string) ([]byte, error)
	// ReadRun runs the background git reads of the merge, drive, relevance
	// and restart steps (rev-parse, merge-base, log, worktree list, branch)
	// through gitbin's hardened read path (GitRead: no fsmonitor command,
	// no hook, no signature program from the checkout's config); nil = Run.
	ReadRun func(ctx context.Context, dir, name string, args ...string) ([]byte, error)
	// ReviewPlace reads a session's review place for a diff review round
	// (LiveReviewPlace); nil leaves review_code items queued.
	ReviewPlace func(ctx context.Context, workbenchID, sessionID int64) (ReviewPlace, error)
	// PRBase reads the base branch of branch's PR in folder ("" = no PR)
	// and the repository's default branch (GHPRBase); an error, no default
	// branch or a nil PRBase parks an Approve.
	PRBase func(ctx context.Context, folder, branch string) (base, defaultBranch string, err error)
	// Live reads a session's live run from the session host (the same port
	// the Answerer delivers through); nil turns the stall watch off.
	Live func(ctx context.Context, sessionID int64) (askanswer.LiveRun, bool, error)
	// Activity reads the tool call a session has open and its start, for the
	// long-call pass of the stall watch; nil = no pass.
	Activity watchmangoal.ActivityFunc
	// Head reads the HEAD commit of a session's worktree folder for the
	// stall watch's progress check; nil = GitHead over Run.
	Head func(ctx context.Context, folder string) (string, error)
	// Fetch fetches origin/<branch> in folder for the merge step by its exact
	// refspec, unattended (no prompts, no credential helpers, no repository
	// hooks); nil = UnattendedFetch.
	Fetch func(ctx context.Context, folder, branch string) error
	// BranchWorktree makes a worktree of folder's repository with branch (an
	// existing branch, fetched) checked out and returns the directory a
	// session starts in (workbenchgit.BranchWorktree); nil = a start on a
	// branch no checkout holds is deferred.
	BranchWorktree func(ctx context.Context, folder, branch string) (string, error)
	Clock          func() time.Time
	// StopSession stops a session's run (the stall restart); nil = none.
	// launch is the run the decision saw: a stop of any other run (the owner
	// relaunched meanwhile) is ErrRunChanged, nothing stopped.
	StopSession func(ctx context.Context, sessionID int64, launch uint64) error
	// CloseSession closes a session after its merge as close_session does
	// (orchestrator.CloseUnattended): nil = its row is gone; a *CloseRefusal =
	// it stays, why, and whether its agent was stopped. nil = CloseMerged
	// closes nothing.
	CloseSession func(ctx context.Context, r CloseRequest) error
	// StartSessionIn is StartSession in an existing directory with a given
	// agent (a stall restart keeps the stalled session's worktree and kind);
	// nil = no restart is made.
	StartSessionIn func(ctx context.Context, p StartPlace) (sessionID int64, err error)
	// CheckAgent refuses a start of agent ("" = the default agent as it is
	// set now) that Watchman may not make (workbenchfolders.CodeAgentUnguarded);
	// any other trouble is the start's own to report. nil = the start alone
	// refuses.
	CheckAgent func(ctx context.Context, agent string) error
	// AIAllowed is the background-AI consent gate (BGAI-01) the stall restart
	// waits on; nil = allowed.
	AIAllowed func() bool
	// Feed reads the last n lines of a session's chat feed for a restart's
	// brief; nil or an error leaves the brief without them.
	Feed func(ctx context.Context, sessionID int64, n int) ([]string, error)
	// LiveForTarget are the live sessions, armed or not, bound to root or
	// anywhere in its subtree, sub-sessions left out, other than except (the
	// session a restart replaces) — the start path keeps at most
	// parallel_sessions per armed target (TargetLive); nil = none is live.
	LiveForTarget func(ctx context.Context, root, except int64) ([]int64, error)
	// Wake asks the caller for another pass (non-blocking; nil = none): a
	// decision ended, so a slot is free for an item left queued, or an item
	// put back with a not_before has come due.
	Wake func()
	// After runs f once d has passed (nil = time.AfterFunc): the wake of an
	// item put back until later.
	After func(d time.Duration, f func())
	// Relevance is the light-tier relevance call on one open leaf
	// (LiveRelevance); nil turns the relevance check off.
	Relevance func(ctx context.Context, in watchman.RelevanceInput) (watchman.RelevanceVerdict, error)
	// WakeRelevance asks for a RelevancePass soon (non-blocking; nil = the
	// next tick): relevance work was enqueued.
	WakeRelevance func()
	// OwnerLines reads what the owner wrote in an item's session before the item
	// is decided, and again before the decision is applied (owner_lines.go);
	// nil reads none.
	OwnerLines *ownerlines.Reader
}

// ErrRunChanged is StopSession's answer for a run that is no longer the one
// the stall decision saw.
var ErrRunChanged = errors.New("the session's run changed")

// ErrTargetMoved is the answer of a start whose claim no longer fits when its
// row is written: the parent whose target the session takes moved to another
// one (StartSessionIn), or somebody's session took the target first
// (db.LinkWatchmanStartTx). No row was written.
var ErrTargetMoved = db.ErrWatchmanStartMoved

// ErrAlreadyRuns is StartSessionIn's answer, beside the session's id, when
// another client launched the new session's row first.
var ErrAlreadyRuns = errors.New("the session is already running")

// StartPlace is one placed start: the session starts in Dir (an existing
// worktree) and runs Agent ("" = the default).
type StartPlace struct {
	WorkbenchID, TargetID int64
	Brief, Dir, Agent     string
	// FolderID is the workbench folder to start for (0 = the home folder).
	FolderID int64
	// ParentSessionID makes the new session that session's sub-session (0 =
	// none): a restart keeps the stopped session's parent.
	ParentSessionID int64
	// TargetInherited: the stopped session had its target from that parent
	// (db.SessionTargetInherited), so the new one has it the same way.
	TargetInherited bool
	// Restart: the new session replaces a stopped one
	// (handlers.StartRequest.Restart).
	Restart bool
	// HandOver, when set, is asked with the new session's id once its row is in
	// Dir and before its agent is launched, so the agent starts already handed
	// over; its error starts no agent.
	HandOver func(ctx context.Context, sessionID int64) error
	// BriefTail, when set, is asked once after HandOver let the start go on;
	// what it returns is added to Brief as it is.
	BriefTail func() string
	// BeforeLaunch, when set, is asked last, right before the host launches the
	// agent (the session's files and its launch are prepared by then): its error
	// starts no agent and takes the brief back off the row.
	BeforeLaunch func(ctx context.Context, sessionID int64) error
}

// Twin answers the queued items of armed sessions in the owner's place: the
// asks, the checks, the finish handovers, the permission prompts and the
// reviews — a spec or plan review ask, a diff review round. Every decision
// is journalled unsure (D43).
type Twin struct {
	d  TwinDeps
	wg sync.WaitGroup
	// starting holds the handover items whose next session is being started
	// in this process, so a pass never starts one twice.
	mu       sync.Mutex
	starting map[int64]bool
	// drives is the drive step's memory of each target between passes
	// (guarded by mu; drive.go).
	drives map[int64]*driveMemo
	// stalls is the stall watch's memory between ticks (stallMemo).
	stalls map[int64]*stallMemo
	// targetStarts holds the leaves and the armed targets a startForTarget
	// is running for (lockStarts).
	targetStarts sync.Map
	// merging runs one merge pass at a time: two items on one branch never
	// both read the PR open and both merge it.
	merging sync.Mutex
	// settingsUnread holds the merge items whose unreadable auto_merge was
	// logged, unknownSince when GitHub first said UNKNOWN on a merge item's PR
	// since it last knew its mergeability, stopOwed the fix session a merge
	// item has yet to tell that the owner merges, oneRepo what git last said of
	// an umbrella's folder and a checkout, for "Settle anyway" (all guarded by
	// merging).
	settingsUnread map[int64]bool
	unknownSince   map[int64]time.Time
	stopOwed       map[int64]int64
	oneRepo        map[folderPair]bool
	// fixDropped maps a merge item to the time of its fix request whose line was
	// dropped untyped (fixStillOurs): the next pass takes that request back.
	fixDropped sync.Map
	// guardLines holds the checks (item ids) whose answer's line this process
	// is typing or holds: the stall ping leaves those out (lostGuardAnswers).
	guardLines sync.Map
	// ownLines holds the stored lines (watchman_lines ids) this process is
	// typing or holds in memory: DeliverLines leaves those out (tellDenied).
	ownLines sync.Map
	// readingPRs runs one read of the stopped merges' pull requests at a time
	// (ReadGuardPRs).
	readingPRs sync.Mutex
	// basesRead holds, guarded by readingPRs, when each open merge pass's
	// pull request was read last (checkMergePass).
	basesRead map[int64]time.Time
	// typingLines runs one DeliverLines at a time; linesRead, guarded by it,
	// says this process has looked for lines a dead one left marked.
	typingLines sync.Mutex
	linesRead   bool
	// noPaste holds, by session, the run that could not take a pasted line:
	// DeliverLines leaves it alone for a while (guarded by typingLines).
	noPaste map[int64]noPasteRun
	// blocksAfter, stopsAfter, remindAfter and planHoldsAfter are the task, the
	// unused pass, the pass to remind of and the task a plan held that
	// CheckBlocks stopped at: the next pass goes on behind them. Only the
	// daemon's one twin loop calls that.
	blocksAfter, stopsAfter, remindAfter, planHoldsAfter int64
	// planGaps is, by root, what the last HoldPlanTasks could not read in its
	// plans (planWaits.gaps), so each is logged once and not every pass. Only
	// the daemon's one twin loop calls that.
	planGaps map[int64][]string
	// helperWaits holds, by review item, what was seen of the parent a
	// helper's merge waits for (releaseHelperMerges). Only the twin loop uses it.
	helperWaits map[int64]helperWait
	// helperAfter is the waiting merge releaseHelperMerges looked at last: the
	// next pass begins behind it. Only the twin loop uses it.
	helperAfter int64
	// closeAfter is, by session, when CloseMerged may try again a close that
	// did not go through. Only the twin loop uses it.
	closeAfter map[int64]time.Time
	// closeStopped are the sessions still open whose agent a close of the twin
	// stopped: a later refusal says so. Only the twin loop uses it.
	closeStopped map[int64]bool
	// rel is the relevance pass's queue and backoff (relevance.go).
	rel relevanceState
}

// read runs a background git read through ReadRun (Run when it is nil).
func (t *Twin) read(ctx context.Context, dir, name string, args ...string) ([]byte, error) {
	if t.d.ReadRun != nil {
		return t.d.ReadRun(ctx, dir, name, args...)
	}
	return t.d.Run(ctx, dir, name, args...)
}

// NewTwin builds the twin worker.
func NewTwin(d TwinDeps) *Twin {
	if d.Clock == nil {
		d.Clock = time.Now
	}
	if d.Run == nil {
		d.Run = ExecRun
	}
	if d.Head == nil {
		d.Head = GitHead(d.Run)
	}
	if d.Fetch == nil {
		d.Fetch = UnattendedFetch
	}
	if d.After == nil {
		d.After = func(d time.Duration, f func()) { time.AfterFunc(d, f) }
	}
	return &Twin{d: d, starting: map[int64]bool{}, settingsUnread: map[int64]bool{}, unknownSince: map[int64]time.Time{}, stopOwed: map[int64]int64{}, oneRepo: map[folderPair]bool{}, helperWaits: map[int64]helperWait{}, closeAfter: map[int64]time.Time{}, closeStopped: map[int64]bool{}}
}

// twinKinds are the item kinds this worker leases, each with the ref kind
// its wait point has: question asks, checks, handovers and document reviews
// of an ask, permission prompts, diff reviews (of a session or a round: ""
// here, checked apart), merges (of an approved round or an umbrella's
// target: checked apart) and the guard hook's checks of a call.
var twinKinds = map[string]string{"ask": "ask", "check": "ask", "handover": "ask", "review_doc": "ask", "review_code": "", "permission": "permission", "merge": "", "guard": "guard"}

// RunOnce first starts the next sessions of handovers answered "Continue"
// whose start is still owed (a crash between the answer and the start), then
// queues the merges of helpers whose parent is gone (releaseHelperMerges), then
// leases items while fewer than MaxDeciding are deciding — only items of a
// session that is armed now (Mode Sleep, D47; an arming read that fails
// leases nothing, and the lease re-checks the arming, WATCHMAN-04) and, on a
// workbench Watchman is still learning, only permission prompts, checks of a
// command (refused with no model call) and items
// whose ask the owner closed himself (the rest wait queued, spec 2026-11-21
// D5), and document reviews the project leaves to the owner (parked with no
// model call, WATCHMAN-09) — and decides each in its own goroutine. A merge
// item makes no model call: it takes no MaxDeciding slot and is leased even
// while the slots are full. It returns how many it started; Wait waits for
// them. Checks of commands hold one of the MaxDeciding slots at most
// (LeaseArmedWatchmanItem), so nothing else waits behind them.
func (t *Twin) RunOnce(ctx context.Context) int {
	if ctx.Err() != nil {
		return 0
	}
	t.retryStarts(ctx)
	t.releaseHelperMerges(ctx)
	if err := t.d.DB.CloseEndedWatchmanFixCards(ctx); err != nil {
		log.Printf("watchman twin: %v", err)
	}
	now := t.d.Clock()
	sessions, err := t.d.DB.WatchmanArmedSessions()
	if err != nil {
		log.Printf("watchman twin: reading the arming: %v", err)
		return 0
	}
	armed := make(map[int64]bool, len(sessions))
	for _, s := range sessions {
		armed[s.SessionID] = true
	}
	// Whether each workbench is still learning, read once per pass; a read
	// that fails counts as learning (the item stays queued).
	learningOf := map[int64]bool{}
	learning := func(wb int64) bool {
		l, ok := learningOf[wb]
		if !ok {
			var err error
			if l, err = t.d.DB.WatchmanStillLearning(wb); err != nil {
				log.Printf("watchman twin: %v", err)
				l = true
			}
			learningOf[wb] = l
		}
		return l
	}
	eligible := func(it db.WatchmanItem) bool {
		ref, ok := twinKinds[it.Kind]
		switch {
		case !ok:
			return false
		case it.Kind == "review_code":
			if t.d.ReviewPlace == nil || (it.RefKind != "session" && it.RefKind != "round") {
				return false
			}
		case it.Kind == "merge":
			if it.RefKind != "round" && it.RefKind != "target" {
				return false
			}
		case it.RefKind != ref:
			return false
		}
		isArmed := armed[it.SessionID]
		// A handover or a merge outlives its session: its arming row (kept by
		// the prune while the item is open) or its target's arming. A merge acts
		// on a branch, so a session covered through its parent alone, which the
		// list has too, is not enough for it (spec 4.3a).
		var err error
		switch {
		case it.Kind == "merge":
			isArmed, err = t.d.DB.WatchmanItemArmed(it.SessionID, it.TargetID)
		case it.Kind == "handover" && !isArmed:
			isArmed, err = t.d.DB.WatchmanItemCovered(it.SessionID, it.TargetID)
		}
		if err != nil {
			log.Printf("watchman twin: %v", err)
			return false
		}
		if mode, _ := watchman.Mode(now, watchman.ModeInputs{Armed: isArmed}); mode != watchman.ModeSleep {
			return false
		}
		// A permission prompt is leased while learning and parks (the agent
		// blocks on it), and a check of a command is refused; every other kind
		// waits queued for the learning to end (D5) unless the owner already
		// closed its ask himself, or it is a document review the project leaves
		// to the owner (read only here, while learning: it needs no learning to
		// be parked).
		if it.Kind == "permission" || it.Kind == "guard" || !learning(it.WorkbenchID) {
			return true
		}
		if it.RefKind != "ask" {
			return false
		}
		ask, err := readLeaseAsk(t.d.DB, it.RefID) // ownerClosed logs a failed read
		return t.ownerClosed(it, ask, err) || t.ownersReview(it, ask, err)
	}
	// A merge makes no model call: it takes no slot of the MaxDeciding pool
	// and is leased even while the pool is full.
	mergeOnly := func(it db.WatchmanItem) bool { return it.Kind == "merge" && eligible(it) }
	// Lease the whole pass first, then start the jobs: a job that fails fast
	// requeues its item for now (not_before has whole seconds), and a lease
	// after it would take the same item again in this pass — one attempt per
	// item per pass; the job's wake runs the next one.
	var leased []db.WatchmanItem
	for {
		n, err := t.d.DB.CountDecidingWatchmanItemsExcept(now, "merge")
		if err != nil {
			log.Printf("watchman twin: %v", err)
			break
		}
		pick := eligible
		if n >= MaxDeciding {
			pick = mergeOnly
		}
		it, err := t.d.DB.LeaseArmedWatchmanItem(now, LeaseFor, pick)
		if err != nil {
			log.Printf("watchman twin: %v", err)
			break
		}
		if it == nil {
			break
		}
		leased = append(leased, *it)
	}
	for _, it := range leased {
		t.wg.Add(1)
		go func(it db.WatchmanItem) {
			defer t.wg.Done()
			defer t.wake() // a slot is free: an item left queued may lease now
			defer t.decided(ctx, it.ID)
			if it.Kind == "review_code" {
				t.handleReviewCode(ctx, it)
				return
			}
			if it.Kind == "merge" {
				t.handleMerge(ctx, it)
				return
			}
			t.handle(ctx, it)
		}(it)
	}
	return len(leased)
}

// Wait waits for the items RunOnce started and for the Answerer's background
// retry of the held native lines (RetryHeld); the daemon calls it once its
// loop stopped and its context was cancelled.
func (t *Twin) Wait() {
	t.wg.Wait()
	t.d.Answerer.Wait()
}

func (t *Twin) wake() {
	if t.d.Wake != nil {
		t.d.Wake()
	}
}

// wakeAt asks for a pass once notBefore has come (an item put back until
// then); a time already past is covered by the job's own end.
func (t *Twin) wakeAt(notBefore time.Time) {
	if d := notBefore.Sub(t.d.Clock()); d > 0 && t.d.Wake != nil {
		t.d.After(d, t.d.Wake)
	}
}

// DeliverHeld tries the twin's held answer lines again and returns when all
// have ended.
func (t *Twin) DeliverHeld(ctx context.Context) { t.d.Answerer.DeliverHeld(ctx) }

// RetryHeld is the daemon loop's retry of the held lines: the paste lines in
// the caller, the native ones (answers, round lines) in the background, so a
// delivery waiting for the agent's confirmation never stops a pass or the
// stall watch.
func (t *Twin) RetryHeld(ctx context.Context) { t.d.Answerer.RetryHeld(ctx) }

// errLeaseLost reports a finish whose lease was taken over (it ran past
// LeaseFor): the answer's transaction rolls back, nothing is written.
var errLeaseLost = errors.New("the item's lease was lost")

// errKindChanged reports an item whose kind changed while it was decided
// (finish_session made the ask its handover): the answer's transaction rolls
// back and the item is released to be decided again as its new kind.
var errKindChanged = errors.New("the item's kind changed")

// errCheckEnd stops any end of a check but answerGuard's: another one would
// leave it waiting for the owner, its call still stored.
var errCheckEnd = errors.New("a check of a command ends only by its own answer")

// job is one leased item being decided.
type job struct {
	t *Twin
	// parent is the worker's context: cancelled, the worker is stopping
	// (shutdown, restart) — never a park, never a spent attempt.
	parent context.Context
	it     db.WatchmanItem
	lease  time.Time
	ask    *db.OwnerAsk
	perm   *db.PermissionRequest // a permission item's request
	dec    *watchman.Decision
	// parked is the outcome of a park in progress (nil when not parking).
	parked *db.WatchmanOutcome
	// answered: a handover whose ask the twin already answered as a
	// question; its decision finishes the item without writing the ask.
	answered bool
	// keepAskOpen: a park that leaves its open ask to the owner (a browser
	// grant, BROWSER-04); its transaction rechecks the ask open
	// (parkStillOwnTx), so a lost race journals owner_first (WATCHMAN-02).
	keepAskOpen bool
	// folderMoved: mergeOwed found a final merge item's target moved to
	// another folder (supersede marks it).
	folderMoved bool
	// place is what a merge item works on, nil until it was read.
	place *mergePlace
	// ownerRead is what the owner had written when the item was decided
	// (ownerLines).
	ownerRead ownerlines.Read
	// ownerSet is the same for a review of code: of every session of the work
	// (ownerSetLines).
	ownerSet ownerlines.SetRead
}

func (j *job) now() time.Time { return j.t.d.Clock() }

// outcome is the item's finish: the decision's columns when there is one.
func (j *job) outcome(outcome string) db.WatchmanOutcome {
	o := outcomeOf(j.dec, outcome, j.now())
	if j.it.Kind == "merge" {
		// A merge item keeps the round it rests on (an umbrella's final item
		// carries its approving round; the merge gate re-checks it).
		o.RoundID = j.it.RoundID
	}
	return o
}

// outcomeOf is a finish with outcome at at, with dec's columns when there is
// a decision.
func outcomeOf(d *watchman.Decision, outcome string, at time.Time) db.WatchmanOutcome {
	o := db.WatchmanOutcome{Outcome: outcome, DecidedAt: at}
	if d != nil {
		o.Choice, o.Rationale, o.Confidence, o.Importance, o.Category = d.Choice, d.Rationale, d.Confidence, d.Importance, d.Category
		o.PrecedentIDs = d.PrecedentIDs
		if d.Usage != nil {
			o.CostUSD = d.Usage.CostUSD()
		}
	}
	return o
}

// answer stores ans on the ask and finishes the item with o in the same
// transaction (WATCHMAN-02), then records the line's delivery. A lost
// compare-and-set writes nothing and is journalled (owner first); a lost
// lease writes nothing at all. A document review the project left to the
// owner meanwhile (re-read in the transaction) writes no answer and is
// parked (WATCHMAN-09). stored reports a stored answer.
func (j *job) answer(ctx context.Context, ans *askanswer.AnswerRequest, o db.WatchmanOutcome) (stored bool) {
	ans.Ask = j.ask
	ans.Also = func(tx *sql.Tx) error {
		if err := j.reviewStillTwinsTx(tx); err != nil {
			return err
		}
		return j.finishTx(tx, o)
	}
	res, err := j.t.d.Answerer.Answer(ctx, *ans)
	var owners *reviewIsOwnersError
	switch {
	case errors.Is(err, errLeaseLost):
		log.Printf("watchman twin: item %d: lease lost, nothing written", j.it.ID)
		return false
	case errors.Is(err, errKindChanged):
		j.release()
		return false
	case errors.As(err, &owners):
		j.park(ctx, ownersReason(owners.kind))
		return false
	case err != nil:
		j.fail(ctx, err)
		return false
	case !res.Stored:
		j.lostRace(o)
		return false
	}
	if err := j.t.d.DB.NoteWatchmanItemDelivery(j.it.ID, res.Delivery); err != nil {
		log.Printf("watchman twin: %v", err)
	}
	return true
}

// finishTx finishes the item with o inside tx under the lease, after
// re-reading its kind there (a write transaction: finish_session cannot
// change it between the read and the finish).
func (j *job) finishTx(tx *sql.Tx, o db.WatchmanOutcome) error {
	if j.it.Kind == "guard" {
		return errCheckEnd
	}
	kind, err := j.t.d.DB.WatchmanItemKindTx(tx, j.it.ID)
	if err != nil {
		return err
	}
	if kind != j.it.Kind {
		return errKindChanged
	}
	if j.it.Kind == "merge" && o.Error == "" && isMergeMark(j.it.Error) {
		// A merge that was called stays marked in every outcome (WATCHMAN-03).
		o.Error = j.it.Error
	}
	done, err := j.t.d.DB.FinishWatchmanItemTx(tx, j.it.ID, j.lease, o)
	if err == nil && !done {
		err = errLeaseLost
	}
	if err == nil && o.Error == pendingStart {
		// From here attempts counts the owed start's tries (startNext).
		err = j.t.d.DB.ResetWatchmanItemAttemptsTx(tx, j.it.ID)
	}
	if err == nil && j.it.Kind == "merge" { // a rollback only loses memory
		delete(j.t.settingsUnread, j.it.ID)
		delete(j.t.unknownSince, j.it.ID)
		delete(j.t.stopOwed, j.it.ID)
		j.t.fixDropped.Delete(j.it.ID)
	}
	return err
}

// finishAlone finishes the item without an answer (the owner answered first,
// or an ask the twin cannot answer with a text); true when it finished.
func (j *job) finishAlone(o db.WatchmanOutcome) bool {
	err := j.t.d.DB.WithTx(func(tx *sql.Tx) error { return j.finishTx(tx, o) })
	switch {
	case errors.Is(err, errKindChanged):
		j.release()
	case err != nil:
		log.Printf("watchman twin: item %d: finishing: %v", j.it.ID, err)
	}
	return err == nil
}

// finishParked finishes the item with o, a park or a document review handed
// back (handBack), without an answer, in a
// transaction that first checks the review is still the twin's
// (parkStillOwnTx), and settles it (parkSettled): once finished, a review's
// session is told (tellReviewPark).
func (j *job) finishParked(ctx context.Context, o db.WatchmanOutcome) {
	err := j.t.d.DB.WithTx(func(tx *sql.Tx) error {
		if err := j.parkStillOwnTx(tx); err != nil {
			return err
		}
		if o.ParkReason == reasonReviewNotQueued {
			// Queued since the last read: not "never queued" — the item
			// goes back and waits for that review on the normal path.
			var queued bool
			if err := tx.QueryRow(`SELECT EXISTS (SELECT 1 FROM spec_reviews WHERE ask_id = ?)`, j.it.RefID).Scan(&queued); err != nil {
				return fmt.Errorf("re-reading the spec review before the park: %w", err)
			}
			if queued {
				return errReviewQueued
			}
		}
		return j.finishTx(tx, o)
	})
	j.parkSettled(ctx, err, o)
}

// parkStillOwnTx re-reads, inside a park's transaction, whether the review
// is still the twin's to park: a document review's ask still open (else
// errAskClosed), a code review's key still the session's last sent round
// (else errReviewKeyMoved: the owner sent or approved a round meanwhile, and
// the finish gate keys off his round now). A park that keeps its ask open
// (keepAskOpen, a browser grant) rechecks it open like a document review.
// Other kinds pass.
func (j *job) parkStillOwnTx(tx *sql.Tx) error {
	switch {
	case j.keepAskOpen || j.it.Kind == "review_doc":
		open, err := j.t.d.DB.OwnerAskOpenTx(tx, j.it.RefID)
		if err != nil {
			return err
		}
		if !open {
			return errAskClosed
		}
	case j.it.Kind == "review_code":
		last, err := j.t.d.DB.LastSentReviewRoundTx(tx, j.it.WorkbenchID, j.it.SessionID)
		if err != nil {
			return err
		}
		if !j.refIs(last) {
			return errReviewKeyMoved
		}
	}
	return nil
}

// parkSettled settles a park's write: written → the session is told; the
// owner first (an ask closed: the lost-race path, WATCHMAN-02; a review key
// moved: owner_first) → nothing told; a kind changed or a review queued
// since a "never queued" park was chosen → released; another
// failure is logged (finishAlone's rule).
func (j *job) parkSettled(ctx context.Context, err error, o db.WatchmanOutcome) {
	switch {
	case err == nil:
		reason := o.ParkReason
		if o.Outcome == OutcomeHanded {
			reason = cmp.Or(watchman.OneLine(o.Rationale, errorTextLimit), "only they can decide it")
		}
		j.tellReviewPark(ctx, reason)
	case errors.Is(err, errAskClosed):
		j.lostRace(o)
	case errors.Is(err, errReviewKeyMoved):
		j.finishAlone(j.outcome(OutcomeOwnerFirst))
	case errors.Is(err, errKindChanged), errors.Is(err, errReviewQueued):
		j.release()
	default:
		log.Printf("watchman twin: item %d: finishing: %v", j.it.ID, err)
	}
}

var (
	// errReviewQueued: a document's review was queued after the twin read
	// it missing and before its "never queued" park was written.
	errReviewQueued = errors.New("the document's review was queued meanwhile")
	// errAskClosed: a document review's ask was answered or withdrawn
	// before its park was written.
	errAskClosed = errors.New("the review's ask is no longer open")
	// errReviewKeyMoved: the session sent a round after the one a code
	// review's park was keyed to.
	errReviewKeyMoved = errors.New("the review's key is no longer the session's last sent round")
)

// lostRace closes an item whose answer lost the compare-and-set: the owner
// answered first (journalled, nothing delivered, a park's reason and text
// dropped) — or the ask was withdrawn or superseded meanwhile: before any
// decision the item goes (nothing to journal), after one it is finished
// superseded with its choice kept. A read of the ask that fails releases
// the item for another try.
func (j *job) lostRace(o db.WatchmanOutcome) {
	parked := o.Outcome == OutcomeParked
	o.ParkReason, o.Error = "", "" // no park, and no session start owed
	ask, err := j.t.d.DB.GetOwnerAskByID(j.it.RefID)
	if err != nil && !errors.Is(err, db.ErrAskNotFound) {
		// Who won is unknown: never journal the owner as first on a read
		// that failed. The item goes back to be decided again.
		log.Printf("watchman twin: item %d: reading the ask after a lost answer: %v", j.it.ID, err)
		j.release()
		return
	}
	if err == nil && ask.Status == "open" {
		// Still open: the spec review's author loop hid it meanwhile. Not
		// the owner's answer: decided again once the loop ends.
		j.release()
		return
	}
	if errors.Is(err, db.ErrAskNotFound) || (err == nil && ask.Status == "withdrawn") {
		if j.dec == nil {
			j.drop()
			return
		}
		o.Outcome = OutcomeSuperseded
		j.finishAlone(o)
		return
	}
	if parked {
		o.Choice, o.Rationale = "", ""
	}
	o.Outcome = OutcomeOwnerFirst
	j.finishAlone(o)
}

// drop deletes the item: its wait point is gone.
func (j *job) drop() {
	if _, err := j.t.d.DB.DropWatchmanItem(j.it.ID, j.lease); err != nil {
		log.Printf("watchman twin: %v", err)
	}
}

// fail is an attempt that did not decide: queued again now, or parked once
// it was the MaxAttempts-th. A merge item is queued again after mergeRetry
// and parks reasonPROpenFailed (a failed gh pr create/ready),
// reasonGitHubDown (another gh or git failure) or failedReason; one whose
// owner-merge card is up is held for mergeRetry on a failed gh or git read,
// however many there are, while the setting leaves the merge to the owner or
// cannot be read. So is the owner's "Settle anyway" while git cannot say which
// repository the umbrella is in, and the card says so. What a pass
// established (no branch, no PR to open) is an attempt like any other. A
// stopping worker releases the item instead (no park, the attempt given
// back). A park whose answer cannot be written is queued again, and from the
// MaxAttempts-th attempt finished parked without its answer (the ask stays
// the owner's).
func (j *job) fail(ctx context.Context, err error) {
	if j.parent.Err() != nil {
		j.release()
		return
	}
	text := watchman.Clip(reasonText(err), errorTextLimit)
	ownersWait := false
	switch {
	case j.it.OwnerMergeSince != nil && j.it.OwnerMergeAsk.Ask == "settle" && errors.Is(err, errSameRepo):
		ownersWait = true
		if _, nerr := j.t.d.DB.NoteWatchmanSettleHeld(j.it.ID, j.lease); nerr != nil {
			log.Printf("watchman twin: %v", nerr)
		}
	case j.it.OwnerMergeSince != nil && errors.Is(err, errGitHub):
		owner, rerr := j.leftToOwner()
		ownersWait = owner || rerr != nil
	}
	switch {
	case ownersWait:
		log.Printf("watchman twin: item %d: waiting for the owner's merge: %s", j.it.ID, loggedFailure(err))
		j.holdFor(mergeRetry)
	case j.parked != nil && j.it.Attempts >= MaxAttempts:
		j.finishParked(ctx, *j.parked)
	case j.parked == nil && j.it.Attempts >= MaxAttempts && j.it.Kind == "merge" && errors.Is(err, errPROpen):
		j.park(ctx, reasonPROpenFailed)
	case j.parked == nil && j.it.Attempts >= MaxAttempts && j.it.Kind == "merge" && errors.Is(err, errGitHub):
		j.park(ctx, reasonGitHubDown)
	case j.parked == nil && j.it.Attempts >= MaxAttempts && j.it.Kind == "merge":
		j.park(ctx, failedReason(text))
	case j.parked == nil && j.it.Attempts >= MaxAttempts && (j.ask != nil || j.perm != nil || j.it.Kind == "review_code"):
		j.park(ctx, failedReason(text))
	case j.it.Kind == "merge":
		// GitHub (or the network) failed: try again later, the attempt spent.
		// A merge already called keeps its mark (the failure is logged).
		if isMergeMark(j.it.Error) {
			log.Printf("watchman twin: item %d: %s", j.it.ID, loggedFailure(err))
			text = j.it.Error
		}
		j.requeue(j.now().Add(mergeRetry), text)
	default:
		j.requeue(j.now(), text)
	}
}

// loggedFailure is what daemon.log says of a merge's failed attempt: what
// failed and its class, never the error's text, which holds git's stderr and
// folder paths (FILES-01).
func loggedFailure(err error) string {
	what := "the attempt failed"
	switch {
	case errors.Is(err, errSameRepo):
		what = errSameRepo.Error()
	case errors.Is(err, errGitHub):
		what = errGitHub.Error()
	}
	return what + " (" + logredact.Class(err) + ")"
}

// release gives the item back to the queue as if this attempt never ran,
// leasable again after ReleaseBackoff (a wake is scheduled for then).
func (j *job) release() {
	log.Printf("watchman twin: item %d: released", j.it.ID)
	j.releaseUntil(j.now().Add(ReleaseBackoff))
}

// releaseUntil gives the item back with the attempt unspent, leasable from
// notBefore on.
func (j *job) releaseUntil(notBefore time.Time) {
	// The released attempt's calls stay on the item's cost.
	if _, err := j.t.d.DB.ReleaseWatchmanItem(j.it.ID, j.lease, j.outcome("").CostUSD, notBefore, j.it.OwnerMergeAsk, j.now()); err != nil {
		log.Printf("watchman twin: %v", err)
		return
	}
	j.t.wakeAt(notBefore)
}

// requeue hands the item back to the queue, not before notBefore. The
// attempt's calls stay on the item's cost.
func (j *job) requeue(notBefore time.Time, errText string) {
	log.Printf("watchman twin: item %d: attempt %d did not decide, queued again", j.it.ID, j.it.Attempts)
	if _, err := j.t.d.DB.RequeueWatchmanItem(j.it.ID, j.lease, notBefore, errText, j.outcome("").CostUSD, j.it.OwnerMergeAsk, j.now()); err != nil {
		log.Printf("watchman twin: %v", err)
		return
	}
	j.t.wakeAt(notBefore)
}

// errorTextLimit caps an error kept on an item or in a park reason.
const errorTextLimit = 400

// failedReason is the park reason of an item that failed MaxAttempts times: a
// last failure to read the owner's lines is told in its own words.
func failedReason(lastErr string) string {
	if lastErr == reasonOwnerUnread {
		return lastErr
	}
	reason := fmt.Sprintf("Watchman could not decide this in %d attempts", MaxAttempts)
	if lastErr = strings.TrimSpace(lastErr); lastErr == "" {
		return reason + ": every attempt ran out of time"
	}
	return reason + ": " + lastErr
}

// LiveDecide is the twin's Decide for a live item: an item with no category
// (a question ask) is categorised first by the light-tier label call, then
// the category's profile and the owner's instructions are read
// (watchman.LiveContext), with the session's own instruction
// (SessionInstructions: the project goal, the target's and the session's
// texts, each read apart), and the strong tier decides. An instruction or a
// project goal that cannot be read is logged by item id (logf; nil = not
// logged) and the item is decided without it: the hard limits do not
// depend on it. An item with
// the contract fact (Contract) is the exception: the instruction may keep
// such changes for the owner, so a failed read fails the attempt.
func LiveDecide(ctx context.Context, d *db.DB, gen digest.Generator, store *prompts.Store, labeler watchman.Labeler,
	logf func(format string, args ...any), it watchman.Item) (watchman.Decision, error) {
	if it.Category == "" {
		labels, err := labeler.Label(ctx, []watchman.LabelItem{{Situation: it.Situation, NeedCategory: true}})
		if err != nil {
			return watchman.Decision{}, fmt.Errorf("watchman twin: categorising: %w", err)
		}
		if len(labels) != 1 || !watchman.IsCategory(labels[0].Category) {
			return watchman.Decision{}, errors.New("watchman twin: the label call gave no category")
		}
		it.Category = labels[0].Category
	}
	profile, instr, err := watchman.LiveContext(d, it.WorkbenchID, it.Category)
	if err != nil {
		return watchman.Decision{}, err
	}
	it.Profile, it.Instructions = profile, instr
	if it.SessionID != 0 {
		target, session, err := d.WatchmanSessionInstructions(it.SessionID)
		if err != nil && it.Contract {
			return watchman.Decision{}, fmt.Errorf("watchman twin: reading the session instruction of a contract change: %w", err)
		}
		if err != nil {
			if logf != nil {
				logf("watchman twin: item %d decided without its session instruction: %v", it.ItemID, err)
			}
		}
		project, err := readProjectGoal(d, it.SessionID)
		if err != nil && it.Contract {
			return watchman.Decision{}, fmt.Errorf("watchman twin: reading the project goal of a contract change: %w", err)
		}
		if err != nil {
			if logf != nil {
				logf("watchman twin: item %d decided without its project goal: %v", it.ItemID, err)
			}
		}
		merges, err := watchmanMerges(ctx, d, it)
		if err != nil && logf != nil {
			logf("watchman twin: item %d is told the owner merges, auto_merge not resolved: %v", it.ItemID, err)
		}
		it.SessionInstructions = sessionInstructions(project, target, session, merges && err == nil)
	}
	return watchman.Decide(ctx, d, gen, store, it)
}

// readProjectGoal reads the project goal of a session (a seam: tests make
// only this read fail).
var readProjectGoal = (*db.DB).WatchmanProjectInstruction

// sessionInstructions labels the project goal, the covering target's text
// and the session's own, in that order (each refines the one before); empty
// parts are left out. Who merges always closes the block: Watchman when it
// will land this session's branch itself, else the owner.
func sessionInstructions(project, target, session string, watchmanMerges bool) string {
	var parts []string
	if project != "" {
		parts = append(parts, "Project: "+project)
	}
	if target != "" {
		parts = append(parts, "Target: "+target)
	}
	if session != "" {
		parts = append(parts, "Session: "+session)
	}
	who := ownerMergesFact
	if watchmanMerges {
		who = watchmanMergesFact
	}
	parts = append(parts, who)
	return strings.Join(parts, "\n")
}

// The twin is told on every armed session's item that a merge is not the
// agent's to ask about: autofinish merges the PR itself, or, where the
// project's auto_merge leaves it to him, the owner does.
const (
	watchmanMergesFact = "Watchman merges this session's PR itself after its Approve and green CI; the agent does not merge that PR."
	ownerMergesFact    = "The owner merges this session's work; the agent does not merge it."
)

// labelParkReason is the park reason when the label call finds a hard limit.
const labelParkReason = "the hard-limit check says this needs the owner (a push or rebase onto main, a release or a message outside the workbench)"

// LabelParked is TwinDeps.Parked over the light-tier label call: the text is
// one item; its parked flag true, or missing (a reply that could not be
// read), parks.
func LabelParked(l watchman.Labeler) func(ctx context.Context, text string) (bool, string, error) {
	return func(ctx context.Context, text string) (bool, string, error) {
		labels, err := l.Label(ctx, []watchman.LabelItem{{Situation: text}})
		if err != nil {
			return false, "", err
		}
		if len(labels) != 1 || labels[0].Parked == nil {
			return true, "the hard-limit check gave no answer", nil
		}
		if *labels[0].Parked {
			return true, labelParkReason, nil
		}
		return false, "", nil
	}
}

// FileHeldStore keeps the twin's held answer lines (askanswer.HeldStore) as
// one file per key in dir, outside the hub's store: the twin's ledger exists
// whatever the hub's state, and only the daemon writes it.
type FileHeldStore struct{ Dir string }

func (s FileHeldStore) path(key string) string { return filepath.Join(s.Dir, key+".json") }

// Meta reads key's value; false when it was never written.
func (s FileHeldStore) Meta(key string) (string, bool, error) {
	b, err := os.ReadFile(s.path(key))
	if errors.Is(err, os.ErrNotExist) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return string(b), true, nil
}

// SetMeta replaces key's value atomically.
func (s FileHeldStore) SetMeta(key, value string) error {
	return fsutil.WriteFileAtomic(s.path(key), []byte(value), 0o600)
}
