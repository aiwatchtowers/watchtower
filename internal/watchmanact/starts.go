package watchmanact

import (
	"context"
	"errors"
	"fmt"
	"log"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"watchtower/internal/agentkind"
	"watchtower/internal/db"
	"watchtower/internal/gitdir"
	"watchtower/internal/logredact"
	"watchtower/internal/watchman"
	"watchtower/internal/workbenchfolders"
	"watchtower/internal/workbenchgit"
)

// The start path's limits: at most MaxStartsPerDay automatic starts per armed
// target, counting its sub-targets, in any 24 hours (drive, fix, restart and
// a hand-over's next session together), and a start that failed is retried no
// sooner than StartRetryAfter after the previous failure, at most MaxAttempts
// times in all.
const (
	MaxStartsPerDay = 30
	StartRetryAfter = 10 * time.Minute
	startWindow     = 24 * time.Hour
)

// StartReq asks for one automatic start of an agent on a target.
type StartReq struct {
	WorkbenchID, TargetID int64
	// ItemID is the journal item that asked (0 = none): finished by the start
	// path itself when a cap or a spent retry ends the request.
	ItemID int64
	Cause  string // db.WatchmanStartDrive | WatchmanStartFix | WatchmanStartRestart
	Brief  string
	// CapCause is the cause the cap card names: "the target keeps restarting
	// — last cause: <CapCause>".
	CapCause string
	// FailPark, when set with ItemID, is the park reason prefix of the
	// requesting item on the third failed start (instead of a drive card), and
	// on a refusal of the agent the request names. A refused default agent
	// leaves the item open with a card: the caller asks again.
	FailPark string
	// Replacing is the session a restart replaces: such a start is never
	// refused by parallel_sessions, whatever is live.
	Replacing int64
	// Alone refuses the start while a session is live on TargetID itself (or
	// another start of it is in flight), below parallel_sessions too: the
	// umbrella session, bound to the armed target itself, of which every look
	// would start another.
	Alone bool
	// The placement; any of it set goes through TwinDeps.StartSessionIn.
	// Dir, when set, is the existing directory the session starts in as it
	// is (the replaced session's worktree, the checkout holding the branch a
	// fix or the umbrella is made on); Agent the agent kind it runs ("" =
	// the default).
	Dir, Agent string
	// FolderID is the workbench folder the session is started for (0 = the
	// home folder): the replaced or fixed session's, the target's.
	FolderID int64
	// ParentSessionID is the parent of a restarted sub-session, which the
	// replacement keeps (0 = none).
	ParentSessionID int64
	// TargetInherited: that sub-session had TargetID from its parent
	// (StartPlace.TargetInherited).
	TargetInherited bool
	// NextTask marks the drive's start on an open leaf (TargetID): the claim
	// refuses it while the drive is held (db.WatchmanDriveHeld) and once the
	// leaf is no longer free.
	NextTask bool
	// Intent is the intent of that leaf as the drive judged it: the claim
	// refuses the start when it reads otherwise (db.WatchmanStart.Intent).
	Intent *string
	// DriveRoot is the armed target a NextTask's drive runs on, the outermost
	// one: the start takes a place of its parallel_sessions, whatever is armed
	// between it and the leaf (0 = root).
	DriveRoot int64
	// Wanted, when set, is asked last before the start is claimed; false
	// starts nothing (errStartUnwanted), the request settled by Wanted itself.
	Wanted func() bool
	// ArmedBy is a session whose own arming allows the start too (0 = none):
	// the stopped one of a check-in's restart, handed over by itself.
	ArmedBy int64
	// AskHold makes a start that is no NextTask honour the holds
	// (db.WatchmanStart.AskHold): a check-in's restart. The stall watch's does
	// not ask: it goes on with a session that is at work.
	AskHold bool
	// HandOver and BeforeLaunch are the placed start's (StartPlace).
	HandOver, BeforeLaunch func(ctx context.Context, sessionID int64) error
	// step, when set, makes the start a hand-over's next session (startNext):
	// the owed step is claimed with the start, and its own tries rule it.
	step *handoverStep
	// root is the armed target canStart resolved for TargetID (0 =
	// TargetID): the cap a cap card settles.
	root int64
	// gone are the sessions canStartUnder saw with no live run
	// (db.WatchmanStart.Gone).
	gone []int64
}

// handoverStep is the owed start of a "Continue" hand-over on its way through
// the start path, and what became of it there.
type handoverStep struct {
	it db.WatchmanItem
	// claimed says the step was claimed (pendingStart → startingMark), tries
	// counting this one; refused that an unguarded agent refused the start and
	// the step was settled as still owed.
	claimed, refused bool
	tries            int
}

// sessionID is the session whose own arming allows r too (0 = none).
func (r StartReq) sessionID() int64 {
	if r.step == nil {
		return r.ArmedBy
	}
	return r.step.it.SessionID
}

// claim is the start r asks for under root, as the claim takes it.
func (r StartReq) claim(root int64, now time.Time) db.WatchmanStart {
	return db.WatchmanStart{TargetID: r.TargetID, RootID: root, Cause: r.Cause, ItemID: r.ItemID, StartedAt: now, Replacing: r.Replacing,
		Gone: r.gone, Alone: r.Alone, SessionID: r.sessionID(), NextTask: r.NextTask, Intent: r.Intent, DriveRoot: r.DriveRoot,
		AskHold: r.AskHold}
}

// goal is the armed target whose parallel_sessions r takes a place of.
func (r StartReq) goal() int64 {
	if r.DriveRoot != 0 {
		return r.DriveRoot
	}
	return r.root
}

// placed reports whether r asks for a placed start (StartSessionIn).
func (r StartReq) placed() bool { return r.Dir != "" || r.Agent != "" || r.FolderID != 0 }

// knownAgent is kind when it names an agent a start can run, else "" (the
// default agent).
func knownAgent(kind string) string {
	if k, err := agentkind.ParseLaunchable(kind); err == nil {
		return string(k)
	}
	return ""
}

// errStartStale marks a start the start path deferred because what it read
// changed under it: the cap park found the cap changed on fresh reads (the
// target moved under another armed target, or its count is below the cap
// now), the claim found the target's armed target changed, or a restart met
// another start under way in this process or another restart of its session.
// No start, no card, nothing settled: the request is tried again next pass. It
// is wrapped with the target, its armed target and the reason.
var errStartStale = errors.New("the start's reads changed under it")

// errNestedCap refuses a next task (StartReq.NextTask) whose nearest armed
// target, nested under the DriveRoot, is at its daily cap; its cap card is
// settled. The DriveRoot's other leaves have a budget of their own, so the
// drive goes on with the next one.
var errNestedCap = errors.New("a nested armed target is at its daily cap")

// beforeCapPark runs between canStart's count and the cap park; tests use
// it to change the world there.
var beforeCapPark = func() {}

// errPlaceDeferred marks a start whose place could not be made now (the
// worktree list unreadable, the branch not fetched, its worktree not made):
// the start is asked again after StartRetryAfter, no attempt spent.
var errPlaceDeferred = errors.New("the start's place could not be made")

// errStartUnwanted marks a start its StartReq.Wanted refused: no start is
// under way, and the requesting item is already settled.
var errStartUnwanted = errors.New("the start is no longer wanted")

// unwanted reports whether r's Wanted refuses the start now. Every place that
// settles the requesting item asks it first: a request taken away meanwhile
// was settled by Wanted, and a park or a card would tell the owner of a start
// nobody asks for.
func (r StartReq) unwanted() bool { return r.Wanted != nil && !r.Wanted() }

// placeCardPrefix leads placeCard's text.
const placeCardPrefix = "Watchman could not make a place for "

// placeCard is the owner's card text for a place branchCheckout could not
// make on branch (spec 2026-12-02 §6b): the drive's card, which only the owner
// reads. err is branchCheckout's, its errPlaceDeferred lead dropped.
func placeCard(branch string, err error) string {
	return placeText(branch, logredact.Full(err))
}

// placeText is placeCard's text with the error shown as detail.
func placeText(branch, detail string) string {
	detail = strings.TrimPrefix(detail, errPlaceDeferred.Error()+": ")
	return watchman.Clip(placeCardPrefix+branch+": "+detail, errorTextLimit)
}

// checkoutBusyError refuses a start in a named checkout for now: it waits for
// Session (fixPlaceTaken). Nothing was claimed and no try is spent.
type checkoutBusyError struct{ Session int64 }

func (e checkoutBusyError) Error() string {
	return "the start waits for session " + strconv.FormatInt(e.Session, 10)
}

// busyCardPrefix leads the text of a checkoutBusyError (fixWaitText).
const busyCardPrefix = "Waiting for session #"

// fixWaitText is what the 6 h park of a fix on branch tells the owner when err
// was its latest refusal: the place error (placeText, in its Error() view: the
// goal chat's prompt has the park's reason) or the session the fix
// waits for. It does not say where that session works: it may be an earlier
// start of this fix in another checkout, or have a run the host cannot tell
// of. "" for any other refusal: the fix's own reason stands.
func fixWaitText(branch string, err error) string {
	var busy checkoutBusyError
	switch {
	case errors.Is(err, errPlaceDeferred):
		return placeText(branch, err.Error())
	case errors.As(err, &busy):
		return watchman.Clip(busyCardPrefix+strconv.FormatInt(busy.Session, 10)+" before a fix of "+branch, errorTextLimit)
	}
	return ""
}

// isFixWait reports whether text is fixWaitText's.
func isFixWait(text string) bool {
	return strings.HasPrefix(text, placeCardPrefix) || strings.HasPrefix(text, busyCardPrefix)
}

// branchCheckout is the checkout of folder's repository that has branch
// checked out (git worktree list, from folder). When none does, it fetches
// the branch and makes a worktree with that branch checked out
// (TwinDeps.BranchWorktree), so a session on it works on the branch itself,
// never on a fresh one. Any failure is errPlaceDeferred: the caller defers
// the start, never starts it elsewhere.
func (t *Twin) branchCheckout(ctx context.Context, folder, branch string) (string, error) {
	if folder == "" || branch == "" {
		return "", fmt.Errorf("%w: no folder or branch to start on", errPlaceDeferred)
	}
	out, err := t.read(ctx, folder, "git", "worktree", "list", "--porcelain")
	if err != nil {
		return "", logredact.Errorf("%w: listing the worktrees of %s: %w", errPlaceDeferred, logredact.Text(folder), err)
	}
	if dir := worktreeOfBranch(string(out), branch); dir != "" {
		return dir, nil
	}
	if t.d.BranchWorktree == nil {
		return "", fmt.Errorf("%w: no checkout holds %s and no worktree maker is wired", errPlaceDeferred, branch)
	}
	if err := t.d.Fetch(ctx, folder, branch); err != nil {
		return "", fmt.Errorf("%w: fetching %s: %w", errPlaceDeferred, branch, err)
	}
	dir, err := t.d.BranchWorktree(ctx, folder, branch)
	if err != nil {
		return "", fmt.Errorf("%w: making a worktree on %s: %w", errPlaceDeferred, branch, err)
	}
	log.Printf("watchman start: made a worktree on %s", branch)
	return dir, nil
}

// worktreeOfBranch reads `git worktree list --porcelain`: the path of the
// worktree that has branch checked out, skipping a bare or prunable one
// (its directory is gone); "" = none.
func worktreeOfBranch(porcelain, branch string) string {
	var dir string
	var match, skip bool
	end := func() string {
		if match && !skip {
			return dir
		}
		dir, match, skip = "", false, false
		return ""
	}
	for _, l := range strings.Split(porcelain, "\n") {
		switch {
		case l == "":
			if d := end(); d != "" {
				return d
			}
		case strings.HasPrefix(l, "worktree "):
			dir = strings.TrimPrefix(l, "worktree ")
		case l == "branch refs/heads/"+branch:
			match = true
		case l == "bare" || l == "prunable" || strings.HasPrefix(l, "prunable "):
			skip = true
		}
	}
	return end()
}

// canStart reports whether a start for r may be made now, without making it:
// the target is still armed, its nearest armed target
// (db.WatchmanArmedAncestor) and everything under it have fewer live sessions
// (LiveForTarget) than the project's parallel_sessions, the daily cap of that
// armed target is not reached and the retry rule allows another try. An armed
// target at the cap gets its cap card here (once a day), so a caller that
// stops short on a false answer leaves the owner one card.
func (t *Twin) canStart(ctx context.Context, r StartReq) (ok bool, err error) {
	ok, _, err = t.canStartCarded(ctx, r)
	return ok, noStaleErr(err)
}

// noStaleErr is err, except errStartStale, which is no error for a caller
// that simply tries again next pass.
func noStaleErr(err error) error {
	if errors.Is(err, errStartStale) {
		return nil
	}
	return err
}

// canStartCarded is canStart that also says whether a refusal left (or
// already had) a card for the owner: the cap card, or the spent retries'.
// errStartStale: a read changed under it (the cap park's) — neither a
// start nor a card; the caller tries again next pass, settling nothing.
func (t *Twin) canStartCarded(ctx context.Context, r StartReq) (ok, carded bool, err error) {
	root, err := t.armedRoot(r)
	if err != nil || root == 0 {
		return false, false, err
	}
	return t.canStartUnder(ctx, &r, root)
}

// armedRoot is r's armed target: the nearest of r.TargetID and its ancestors
// that is armed itself (its live check, launch lock, daily budget and cap
// card, D3); 0 = none (nothing starts). A start armed by a session alone
// (r.sessionID) has r.TargetID itself.
func (t *Twin) armedRoot(r StartReq) (int64, error) {
	switch r.Cause {
	case db.WatchmanStartDrive, db.WatchmanStartFix, db.WatchmanStartRestart:
	default:
		return 0, fmt.Errorf("watchman start on target %d: unknown cause %q", r.TargetID, r.Cause)
	}
	root, err := t.d.DB.WatchmanArmedAncestor(r.TargetID)
	if err != nil {
		return 0, fmt.Errorf("watchman start on target %d: %w", r.TargetID, err)
	}
	if root == 0 && r.sessionID() != 0 {
		armed, err := t.d.DB.WatchmanStartArmed(r.sessionID(), r.TargetID)
		if err != nil {
			return 0, fmt.Errorf("watchman start on target %d: %w", r.TargetID, err)
		}
		if armed {
			return r.TargetID, nil
		}
	}
	return root, nil
}

// canStartUnder is canStartCarded with r's armed target already resolved:
// the live count and the cap on root, the retry rule on r's own target. It
// records root and the sessions it saw gone on r, for the claim.
func (t *Twin) canStartUnder(ctx context.Context, r *StartReq, root int64) (ok, carded bool, err error) {
	r.root = root
	if room, err := t.hasRoom(ctx, r); err != nil || !room {
		return false, false, err
	}
	// The agent is asked on every pass and before any claim: a refusal leaves
	// one card (or the item parked) and no state that delays a later start, so
	// the pass after the owner sets another agent starts.
	if t.d.CheckAgent != nil {
		if refusal := unguardedRefusal(t.d.CheckAgent(ctx, r.Agent)); refusal != nil {
			carded, err = t.settleRefused(ctx, *r, 0, refusal)
			return false, carded, err
		}
	}
	now := t.d.Clock()
	since := now.Add(-startWindow)
	if r.Replacing != 0 {
		// Another writer (a check-in, or the stall watch) restarts the session or
		// just did: not a failure of this start. The claim asks again.
		c, err := t.d.DB.WatchmanRestartClaimFor(r.Replacing, now.Add(-db.WatchmanRestartAgainAfter))
		if err != nil {
			return false, false, err //nolint:wrapcheck // WatchmanRestartClaimFor names the session
		}
		if c != nil && !c.Failed {
			return false, false, fmt.Errorf("%w: target %d: session %d was restarted just now", errStartStale, r.TargetID, r.Replacing)
		}
	}
	n, err := t.d.DB.CountWatchmanStartsUnder(root, since)
	if err != nil {
		return false, false, err
	}
	if n >= MaxStartsPerDay {
		beforeCapPark()
		carded, err = t.parkCap(ctx, *r, now)
		return false, carded, err
	}
	if r.step != nil { // its own tries, one each pass, end in its own error
		return true, false, nil
	}
	failed, last, lastID, err := t.d.DB.WatchmanFailedStarts(r.TargetID, r.Cause, r.ItemID, since)
	if err != nil {
		return false, false, err
	}
	if failed >= MaxAttempts {
		// The final failure's card may be missing (the daemon died between the
		// failed claim and the card): write it, once, without starting.
		carded, err = t.giveUp(ctx, *r, lastID, unconfirmedStart, now)
		return false, carded, err
	}
	if failed > 0 && now.Before(last.Add(StartRetryAfter)) {
		return false, false, nil
	}
	if r.Cause == db.WatchmanStartFix {
		// The claim's own count, before the fix's worktree is made. After the
		// cap, as in the claim: a spent budget ends in its card, not in a wait.
		if room, err := t.d.DB.WatchmanStartRoom(ctx, r.claim(root, now)); err != nil || !room {
			return false, false, err //nolint:wrapcheck // WatchmanStartRoom wraps
		}
	}
	// A restart takes its own session's checkout; an umbrella session's is
	// known on the second look, once it is made.
	if r.Cause == db.WatchmanStartFix || r.Dir != "" && r.Replacing == 0 {
		if err := t.fixPlaceTaken(ctx, *r, now); err != nil {
			return false, false, err
		}
	}
	return true, false, nil
}

// fixPlaceTaken refuses (checkoutBusyError) a fix or umbrella start that must
// wait for another session, so that two never work in one checkout: one that works in
// r.Dir (its folder or its agent's directory is in that checkout), whatever
// its target, or one an earlier start of the same item launched before the
// daemon died with the claim unmarked (db.WatchmanFixSession.OwnStart). Such
// a session holds the start while its run is live, while its row is too young
// for the run to be there yet, or while a restart is owed that will start its
// replacement there (restartsIn). A run the host cannot tell of holds it too. Sessions in
// other checkouts hold nothing. r.Dir is "" on the look before the place is
// made.
//
// Other writers of the checkout: another Watchman start on this goal waits on
// the start lock, held from here to the launch; a session the owner or
// another goal starts in it after this read is not seen, and runs beside.
func (t *Twin) fixPlaceTaken(ctx context.Context, r StartReq, now time.Time) error {
	sessions, err := t.d.DB.WatchmanFixSessions(ctx, r.TargetID, r.ItemID, now)
	if err != nil {
		return err //nolint:wrapcheck // WatchmanFixSessions wraps
	}
	want := ""
	if r.Dir != "" {
		want = checkoutRoot(r.Dir)
	}
	for _, s := range sessions {
		there := want != "" && (workbenchgit.SamePath(checkoutRoot(s.Folder), want) ||
			s.AgentCwd != "" && workbenchgit.SamePath(checkoutRoot(s.AgentCwd), want))
		if !there && !s.OwnStart {
			continue
		}
		busy := s.Launching || s.Restarting && (s.OwnStart || t.restartsIn(ctx, s.ID, want))
		if !busy && t.d.Live != nil {
			run, ok, err := t.d.Live(ctx, s.ID)
			if err != nil {
				log.Printf("watchman start on target %d: reading the live run of session %d: %v", r.TargetID, s.ID, err)
				return checkoutBusyError{Session: s.ID}
			}
			busy = ok && !run.Exited
		}
		if busy {
			return checkoutBusyError{Session: s.ID}
		}
	}
	return nil
}

// restartsIn reports whether the restart owed to session id starts in the
// checkout want: the place knownRestartPlace reads, not every directory the session
// worked in. A place that cannot be read or resolved now counts as want: the
// restart, a tick later, may resolve it there.
func (t *Twin) restartsIn(ctx context.Context, id int64, want string) bool {
	s, armed, err := t.d.DB.WatchmanArmedSession(id)
	if err == nil && armed { // through its parent alone Watchman restarts nothing
		armed, err = t.d.DB.WatchmanSessionOwnArmed(ctx, id)
	}
	if err == nil && !armed { // taken back since the list was read: no restart comes
		return false
	}
	dir := ""
	if err == nil {
		dir, _, err = knownRestartPlace(ctx, t.d.DB, s)
	}
	if err != nil {
		log.Printf("watchman start: the place of session %d's restart: %v", id, err)
		return true
	}
	return workbenchgit.SamePath(checkoutRoot(dir), want)
}

// checkoutRoot is the root of the checkout dir is in, links resolved; dir
// itself when it is in none or cannot be read.
func checkoutRoot(dir string) string {
	dir = filepath.Clean(dir)
	if resolved, err := filepath.EvalSymlinks(dir); err == nil {
		dir = resolved
	}
	if root, _, found, err := gitdir.FindWorkTree(dir); err == nil && found {
		return root
	}
	return dir
}

// hasRoom is the start path's look at parallel_sessions ahead of the claim,
// which counts again in its transaction: fewer live sessions under r.goal()
// than the project's setting, and, with r.Alone, the claim's own count: the
// places it counts beside them (a launch, an owed restart, a claim in flight)
// included, and none on r's own target. canStartUnder makes that count for a
// fix after the cap; a hand-over prepares nothing ahead of the claim, so it
// needs none. Never asked of a restart; no room while the setting
// cannot be read, no try spent. It notes on r the sessions with no live run,
// read before the runs are: one that appears later is counted by the claim.
func (t *Twin) hasRoom(ctx context.Context, r *StartReq) (bool, error) {
	fail := func(err error) (bool, error) {
		return false, fmt.Errorf("watchman start on target %d: reading the live sessions of target %d: %w", r.TargetID, r.goal(), err)
	}
	bound, err := t.d.DB.WatchmanTargetSessions(r.goal())
	if err != nil {
		return fail(err)
	}
	var live []int64
	if t.d.LiveForTarget != nil {
		if live, err = t.d.LiveForTarget(ctx, r.goal(), r.Replacing); err != nil {
			return fail(err)
		}
	}
	if r.Replacing != 0 {
		return true, nil
	}
	r.gone = slices.DeleteFunc(bound, func(id int64) bool { return slices.Contains(live, id) })
	limit, err := t.d.DB.WatchmanParallelSessions(ctx, t.d.DB, r.WorkbenchID)
	if err != nil {
		log.Printf("watchman start on target %d: %v", r.TargetID, err)
		if r.unwanted() { // the merge setting beside it may be unread too: Wanted holds the item
			return false, errStartUnwanted
		}
		return false, nil // with the setting unread nothing starts, as nothing merges
	}
	if len(live) >= limit {
		return false, nil
	}
	if !r.Alone {
		return true, nil
	}
	return t.d.DB.WatchmanStartRoom(ctx, r.claim(r.root, t.d.Clock()))
}

// parkCap settles a cap hit on r.root (db.ParkWatchmanCap): one cap card a
// day on that armed target, the requesting item superseded. Nothing is
// written when the target was disarmed meanwhile (carded false), or moved
// under another armed target, or the count there is below the cap now
// (errStartStale: the item stays open and the next pass decides again). A cap
// settled on a target nested under r.DriveRoot is errNestedCap.
func (t *Twin) parkCap(ctx context.Context, r StartReq, now time.Time) (carded bool, err error) {
	if r.unwanted() {
		return false, errStartUnwanted
	}
	res, err := t.d.DB.ParkWatchmanCap(ctx, db.WatchmanStartCard{WorkbenchID: r.WorkbenchID, TargetID: r.TargetID, RootID: r.root, ItemID: r.ItemID, SessionID: r.sessionID(),
		ParkReason: "the target keeps restarting — last cause: " + r.CapCause}, MaxStartsPerDay, now.Add(-startWindow), now)
	switch {
	case err != nil:
		return false, err
	case res == db.WatchmanCapMoved || res == db.WatchmanCapBelowCap:
		return false, fmt.Errorf("%w: target %d, armed target %d: %s", errStartStale, r.TargetID, r.root, res)
	case r.goal() != r.root:
		return res == db.WatchmanCapCarded, errNestedCap
	}
	return res == db.WatchmanCapCarded, nil
}

// lockStarts takes the in-process start lock of every key (a target id; a
// repeat is taken once) or none: false when any is held by a start under
// way. release frees what was taken.
func (t *Twin) lockStarts(keys ...int64) (release func(), ok bool) {
	var held []int64
	release = func() {
		for _, k := range held {
			t.targetStarts.Delete(k)
		}
	}
	for _, k := range keys {
		if slices.Contains(held, k) {
			continue
		}
		if _, busy := t.targetStarts.LoadOrStore(k, true); busy {
			release()
			return nil, false
		}
		held = append(held, k)
	}
	return release, true
}

// startForTarget makes one automatic start on r.TargetID through StartSession
// when canStart allows it. The start is claimed first, atomically against the
// daily cap, parallel_sessions and the target's arming, so a crash between the
// claim and the start still counts; a failed start stays counted and, on the
// MaxAttempts-th failure for the same (target, cause, item), ends in one
// card — or, with r.FailPark, in the requesting item parked. started is false
// when nothing was started; sid is the session a start made. err only for a
// start that failed short of that final card, for a read that failed, for
// errStartStale (a read changed under it — the cap at the park, the armed
// target at the claim — or a restart met another start under way: nothing
// settled, try again next pass), for checkoutBusyError, for
// errStartUnwanted, or, with r.DriveRoot, for errNestedCap.
//
// The card writer finishes the requesting item without a lease check: a
// caller whose own finish of that item then reports a stale lease treats it
// as already finished.
func (t *Twin) startForTarget(ctx context.Context, r StartReq) (started bool, sid int64, err error) {
	if r.placed() && t.d.StartSessionIn == nil {
		return false, 0, fmt.Errorf("watchman start on target %d: no placed start is wired", r.TargetID)
	}
	root, err := t.armedRoot(r)
	if err != nil || root == 0 {
		return false, 0, err
	}
	// One start at a time per armed target (its live count and its cap; the
	// claim's transaction decides between processes), per leaf (a leaf
	// moved under another armed target during a launch still waits for it) and
	// per goal the drive runs on (its places). All are held through the
	// launch; a held one refuses at once, so the order cannot deadlock.
	keys := []int64{r.TargetID, root}
	if r.DriveRoot != 0 {
		keys = append(keys, r.DriveRoot)
	}
	release, free := t.lockStarts(keys...)
	if !free {
		// A start for this leaf or under this armed target is under way in this
		// process. The session a restart replaces is stopped already, so its
		// caller is told to come back rather than that nothing will start.
		if r.Replacing != 0 {
			return false, 0, fmt.Errorf("%w: target %d: another start is under way", errStartStale, r.TargetID)
		}
		return false, 0, nil
	}
	defer release()
	// The target's open tasks are checked against main by the relevance
	// pass (only enqueued here: nothing runs between the claim and the
	// launch, and nothing it finds stops the start).
	t.oweSweep(r.TargetID)
	if ok, _, err := t.canStartUnder(ctx, &r, root); err != nil || !ok {
		return false, 0, err // errStartStale included: the caller tries again next pass
	}
	if r.unwanted() {
		return false, 0, errStartUnwanted
	}
	if r.step != nil {
		beforeStartClaim()
	}
	now := t.d.Clock()
	id, res, err := t.d.DB.ClaimWatchmanStartArmed(ctx, r.claim(root, now), MaxStartsPerDay, now.Add(-startWindow))
	if err != nil {
		return false, 0, err
	}
	switch res {
	case db.WatchmanClaimMade:
	case db.WatchmanClaimDisarmed: // taken back since canStart: nothing starts, no card
		return false, 0, nil
	case db.WatchmanClaimHeld: // a session was stopped as unchecked, or (AskHold) a plan held the target, since the look
		return false, 0, nil
	case db.WatchmanClaimAtLimit: // another writer took the last place since canStart: the next pass counts again
		return false, 0, nil
	case db.WatchmanClaimTaken:
		if r.Replacing != 0 { // another writer's restart of the session: settled by that claim
			return false, 0, fmt.Errorf("%w: target %d: session %d was restarted meanwhile", errStartStale, r.TargetID, r.Replacing)
		}
		return false, 0, nil // the leaf is no longer free since the drive's look: the next pass takes the next one
	case db.WatchmanClaimMoved: // its armed target changed since the resolve: the next pass resolves again
		return false, 0, fmt.Errorf("%w: target %d: its armed target %d changed before the claim", errStartStale, r.TargetID, root)
	case db.WatchmanClaimCapped: // another writer took the last slot since canStart
		_, err := t.parkCap(ctx, r, now) // errStartStale included: the caller tries again next pass
		return false, 0, err
	default: // an outcome this path does not know never launches
		return false, 0, fmt.Errorf("watchman start on target %d: unknown claim outcome %d", r.TargetID, res)
	}
	if r.step != nil {
		if ok, err := t.claimStep(ctx, r.step, id); err != nil || !ok {
			return false, 0, err
		}
	}
	// A place Watchman makes is unattended: its checkout runs no filter
	// driver of the repository's but git-lfs's standard one (spec
	// 2026-12-02 §2a). The start links its claim to the session's row as it
	// writes it (db.LinkWatchmanStartTx).
	var stale error  // the last look's errStartStale: no agent was launched
	var unused int64 // the session it refused
	startCtx := db.WithWatchmanStartClaim(workbenchgit.WithUnattendedCheckout(ctx), id)
	if r.placed() {
		place := StartPlace{WorkbenchID: r.WorkbenchID, TargetID: r.TargetID, Brief: r.Brief, Dir: r.Dir, Agent: r.Agent,
			FolderID: r.FolderID, ParentSessionID: r.ParentSessionID, TargetInherited: r.TargetInherited, Restart: r.Replacing != 0}
		if r.BeforeLaunch != nil {
			place.BeforeLaunch = func(ctx context.Context, newID int64) error {
				err := r.BeforeLaunch(ctx, newID)
				if errors.Is(err, errStartStale) {
					stale, unused = err, newID
				}
				return err
			}
		}
		handed := false
		if r.HandOver != nil {
			place.HandOver = func(ctx context.Context, newID int64) error {
				err := r.HandOver(ctx, newID)
				handed = err == nil
				return err
			}
		}
		sid, err = t.d.StartSessionIn(startCtx, place)
		if handed && sid != 0 && errors.Is(err, ErrAlreadyRuns) {
			// The owner opened the new session between its hand-over and this
			// launch: it runs and has the stopped one's work.
			log.Printf("watchman start on target %d: session %d was launched by another client after its hand-over", r.TargetID, sid)
			err = nil
		}
	} else {
		sid, err = t.d.StartSession(startCtx, r.WorkbenchID, r.TargetID, r.Brief)
	}
	// The outcome is written now, in one statement each way. A crash before it
	// leaves a claim with neither ok nor failed, linked to its session or not:
	// read as "may have started", never as a success.
	if errors.Is(err, ErrTargetMoved) {
		// No row was written, and the claim counts for a target the session does
		// not work on: it goes, and the next pass claims for the present one. A
		// daemon that dies before the drop leaves a claim that holds one place
		// for db.WatchmanStartInFlight.
		return false, 0, errors.Join(fmt.Errorf("%w: target %d: %w", errStartStale, r.TargetID, err),
			t.dropClaim(context.WithoutCancel(ctx), id))
	}
	if err != nil && stale != nil {
		// The start gave way at its last look: no try is spent, and the claim
		// goes with the session, which never ran: the next pass makes its own. A
		// daemon that dies before the drop leaves both; the claim then reads as
		// one that may have started.
		return false, 0, errors.Join(stale, t.d.DB.DropWatchmanStartSession(context.WithoutCancel(ctx), id, unused))
	}
	if err != nil {
		// The agent changed since canStart asked (or nothing asks there): the
		// start's own refusal is the last word, and its claim goes with it.
		if refusal := unguardedRefusal(err); refusal != nil {
			_, serr := t.settleRefused(ctx, r, id, refusal)
			return false, 0, serr
		}
		if ferr := t.d.DB.FailWatchmanStart(id, sid); ferr != nil {
			log.Printf("watchman start on target %d: %v", r.TargetID, ferr)
		}
		if r.step != nil {
			return false, 0, err // startNext counts its tries
		}
		return false, 0, t.startFailed(ctx, r, id, err)
	}
	if err := t.d.DB.MarkWatchmanStartMade(ctx, id, sid, r.Agent); err != nil {
		return true, sid, fmt.Errorf("watchman start on target %d made, marking it: %w", r.TargetID, err)
	}
	return true, sid, nil
}

// claimStep claims a hand-over's owed start beside its start claim id, which
// is dropped when the step is not to be started any more (taken back, over,
// started elsewhere). A daemon that dies between the two leaves the step owed
// and a claim that holds one place for db.WatchmanStartInFlight.
func (t *Twin) claimStep(ctx context.Context, step *handoverStep, id int64) (bool, error) {
	tries, claimed, err := t.d.DB.ClaimWatchmanItemStep(step.it.ID, pendingStart, startingMark)
	if err != nil || !claimed {
		return false, errors.Join(err, t.dropClaim(context.WithoutCancel(ctx), id))
	}
	step.claimed, step.tries = true, tries
	return true, nil
}

// startFailed settles a failed start id: an error for the caller while tries
// remain, the final card (or the item's park) on the MaxAttempts-th.
func (t *Twin) startFailed(ctx context.Context, r StartReq, id int64, startErr error) error {
	now := t.d.Clock()
	failed, _, _, err := t.d.DB.WatchmanFailedStarts(r.TargetID, r.Cause, r.ItemID, now.Add(-startWindow))
	if err != nil {
		return fmt.Errorf("watchman start on target %d failed (%v): %w", r.TargetID, startErr, err)
	}
	if failed < MaxAttempts {
		return fmt.Errorf("watchman start on target %d failed (try %d of %d): %w", r.TargetID, failed, MaxAttempts, startErr)
	}
	text := logredact.Full(startErr) // the card, which only the owner reads
	if r.FailPark != "" && r.ItemID != 0 {
		text = startErr.Error() // the item's park reason: the goal chat's prompt has it
	}
	_, err = t.giveUp(ctx, r, id, watchman.Clip(text, errorTextLimit), now)
	return err
}

// unguardedRefusal is err when it refuses an agent with nothing that checks
// its tool calls against Watchman's limits, else nil.
func unguardedRefusal(err error) *workbenchfolders.Refusal {
	var r *workbenchfolders.Refusal
	if errors.As(err, &r) && r.Code == workbenchfolders.CodeAgentUnguarded {
		return r
	}
	return nil
}

// defaultAgentHint follows a refusal's sentence on a card whose request runs
// the default agent and is asked again every pass. A request that names its
// agent, or that the refusal ends (a parked item), is not started by a switch
// of the default, so its text has no such hint.
const defaultAgentHint = " Or set another default agent, and Watchman starts it."

// refusalCardText is the card's text for a refused start of the agent
// requested ("" = the default one).
func refusalCardText(refusal *workbenchfolders.Refusal, requested string) string {
	hint := ""
	if requested == "" {
		hint = defaultAgentHint
	}
	return startFailedPrefix + watchman.Clip(logredact.Full(refusal), errorTextLimit) + hint
}

// settleRefused settles a start of an unguarded agent (db.ParkWatchmanRefusal):
// the claim, if one was made, deleted, and with it the requesting item parked
// (r.FailPark, of an agent the request names) or one card for the owner; a
// fix of the default agent keeps its item open beside the card. A stopping
// daemon still finishes it, and a claim it could not settle is deleted on its
// own. What remains is a
// claim left behind when the daemon dies between the claim and here, or when
// both deletes fail: it reads as a failed start, so the request waits
// StartRetryAfter once and one slot of the day's cap is spent. A stall
// restart left that way parks with unconfirmedStart (reconcileRestart), as
// for any start the daemon died in: nothing records that it was refused.
func (t *Twin) settleRefused(ctx context.Context, r StartReq, claim int64, refusal *workbenchfolders.Refusal) (carded bool, err error) {
	ctx = context.WithoutCancel(ctx)
	if r.step != nil {
		r.step.refused = true
		t.keepOwed(ctx, r.step, claim, refusal)
		return false, nil
	}
	if r.unwanted() {
		return false, errors.Join(errStartUnwanted, t.dropClaim(ctx, claim))
	}
	p := db.WatchmanRefusal{WorkbenchID: r.WorkbenchID, TargetID: r.TargetID, ItemID: r.ItemID, Cause: r.Cause,
		Requested: r.Agent, Agent: refusal.Agent, ClaimID: claim, Reason: refusalCardText(refusal, r.Agent)}
	if r.FailPark != "" && r.ItemID != 0 {
		if r.Agent == "" {
			p.KeepItem = true
		} else {
			p.ParkItem, p.Reason = true, notStartedReason(r.FailPark, watchman.Clip(refusal.Error(), errorTextLimit))
		}
	}
	if carded, err = t.d.DB.ParkWatchmanRefusal(ctx, p, t.d.Clock()); err != nil {
		return false, errors.Join(err, t.dropClaim(ctx, claim))
	}
	return carded, nil
}

// dropClaim deletes a refused start's claim (0 = none was made).
func (t *Twin) dropClaim(ctx context.Context, claim int64) error {
	if claim == 0 {
		return nil
	}
	return t.d.DB.DropWatchmanStart(ctx, claim)
}

// notStartedReason is the park reason of an item whose session did not start.
func notStartedReason(failPark, text string) string {
	return failPark + " (the session did not start: " + text + ")"
}

// unconfirmedStart is the reason of a request settled from claims alone: the
// daemon may have died after StartSession succeeded and before the claim was
// marked, so a claim without ok does not prove no session started.
const unconfirmedStart = "a session may have started; Watchman could not confirm it"

// giveUp ends a request whose starts are spent: with r.FailPark and an item,
// the item parked; else the start-failure card on the failing start lastID.
// Idempotent: the card has one row per start, a done item is left alone. A
// target taken back since the caller's arming read gets nothing written.
func (t *Twin) giveUp(ctx context.Context, r StartReq, lastID int64, text string, now time.Time) (carded bool, err error) {
	if r.unwanted() {
		return false, errStartUnwanted
	}
	if r.FailPark != "" && r.ItemID != 0 {
		reason := notStartedReason(r.FailPark, text)
		if text == unconfirmedStart {
			reason = r.FailPark + " (" + text + ")"
		}
		parked, err := t.d.DB.ParkWatchmanItemOpen(ctx, r.ItemID, r.TargetID, reason, now)
		return parked, err
	}
	return t.d.DB.ParkWatchmanStartCard(ctx, db.WatchmanStartCard{WorkbenchID: r.WorkbenchID, TargetID: r.TargetID, RefID: lastID,
		Category: db.WatchmanCardStartFailed, ParkReason: startFailedPrefix + text, ItemID: r.ItemID}, now)
}
