package watchmanact

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os/exec"
	"reflect"
	"strings"
	"time"

	"watchtower/internal/askanswer"
	"watchtower/internal/db"
	"watchtower/internal/digest"
	"watchtower/internal/logredact"
	"watchtower/internal/watchman"
)

// A permission prompt of an armed session (spec 2026-11-16-watchman-design
// §§4, 5; spec 2026-12-25-watchman-fewer-handoffs "Permission prompts"): Go
// gives the request the guard's class (watchman.Classify, strict) before the
// model and again after its allow. The owner's action denies it for the owner
// (parked), as does a failed read; a rewrite and a clipped request are denied
// with a line that tells the agent what to do instead. Every write is
// askanswer.ClosePermission, decided_by watchman, with the item's finish in
// the same transaction (WATCHMAN-02).
//
// What the owner wrote in the session counts as owner_wait.go says: the agent
// waits, so nothing of it parks the prompt but a conversation that is gone.
//
// Writers of the request row: the Mac (Workchat card, SessionControl), the
// phone (hub), the twin (here), the hook's own closes (expired, answered on
// the Mac). All go through the `status = 'pending'` compare-and-set: the
// first wins, a loser writes nothing — the twin's item is then journalled
// owner first, or, when the hook stopped waiting (expired) or the session
// was deleted, dropped before a decision and finished superseded after one.

// The twin's choices on a permission prompt.
const (
	PermissionAllow = "allow"
	PermissionDeny  = "deny"
)

var permissionOptions = []string{PermissionAllow, PermissionDeny}

const (
	// errVerdictChanged is the error of a request whose verdict was another
	// one after the model's allow.
	errVerdictChanged       = "what the call reaches changed while it was checked"
	reasonUnreadablePrefix  = "the hard-limit check could not read "
	permissionLiveReadLimit = 30 * time.Second // each live git or gh read
)

// permission decides a leased permission item: the request read (gone: the
// item goes; no longer pending: someone answered first), the attempt and
// learning parks, then decidePermission and its write.
func (j *job) permission(ctx context.Context) {
	req, err := j.t.d.DB.GetPermissionRequest(j.it.RefID)
	switch {
	case errors.Is(err, db.ErrPermissionRequestNotFound):
		j.drop()
		return
	case err != nil:
		j.fail(ctx, err)
		return
	}
	if req.TerminalCallID != "" {
		j.drop() // a terminal dialog (#3700): only the terminal answers it
		return
	}
	j.perm = req
	if req.Status != db.PermissionPending {
		j.permissionLost(j.outcome(OutcomeOwnerFirst))
		return
	}
	if j.it.Attempts > MaxAttempts {
		j.park(ctx, failedReason(j.it.Error))
		return
	}
	learning, err := j.t.d.DB.WatchmanStillLearning(j.it.WorkbenchID)
	if err != nil {
		j.fail(ctx, err)
		return
	}
	if learning {
		// What Go settles for the agent alone needs no learning.
		if v, unreadable := j.t.permissionVerdict(ctx, j.it, req); unreadable == "" && v.Class == watchman.ClassRewrite {
			line := watchman.RewriteText(v)
			j.endPermission(ctx, sentBack(nil, line, j.now()), line)
			return
		}
		j.park(ctx, LearningReason)
		return
	}
	o, line, spent, err := j.t.decidePermission(ctx, j.it, req, j.decideWaiting)
	if err != nil {
		j.dec = &watchman.Decision{Usage: spent} // only the cost counts
		j.permissionNotDecided(ctx, err)
		return
	}
	if o.Outcome == OutcomeParked {
		j.parked = &o
	}
	j.endPermission(ctx, o, line)
}

// permissionNotDecided ends a prompt that got no decision. A refusal of the
// moment (tryAgainError) is a call sent back to the agent, not left to the
// owner.
func (j *job) permissionNotDecided(ctx context.Context, err error) {
	var gone goneError
	var again tryAgainError
	switch {
	case errors.Is(err, errItemTakenBack):
		j.release()
	case errors.As(err, &gone):
		j.parkAs(ctx, gone.reason, db.OwnerLinesGone)
	case errors.As(err, &again):
		o := sentBack(j.dec, again.reason(), j.now())
		o.Error = again.errText
		j.endPermission(ctx, o, permissionDenyLine(j.perm, again.reason()))
	default:
		j.decideFailed(ctx, err)
	}
}

// endPermission writes o on the request and its item, with line ("" = none)
// for the agent, then types that when the request was closed here.
func (j *job) endPermission(ctx context.Context, o db.WatchmanOutcome, line string) {
	stored, closed := j.closePermission(ctx, o.Outcome == OutcomeAnswered && o.Choice == PermissionAllow, o, line)
	if closed && line != "" {
		j.tellDenied(ctx, stored)
	}
}

// tellDenied types l, what the agent does instead of the denied call, while
// the session is still handed over (WATCHMAN-04), and records how it ended. The
// line is stored: one this process loses, by a restart or a failed read, is
// typed by DeliverLines.
func (j *job) tellDenied(ctx context.Context, l db.WatchmanLine) {
	t := j.t
	var marked, over bool
	still := func() bool {
		if marked { // held after it: nothing was typed
			return true
		}
		armed, err := t.d.DB.WatchmanSessionArmed(l.SessionID)
		if err == nil && armed {
			marked, err = t.d.DB.MarkWatchmanLine(l, t.d.Clock())
		}
		over = err == nil && !armed
		if err != nil {
			log.Printf("watchman twin: item %d: %v", l.ItemID, err)
		}
		return marked
	}
	ended := func(delivery string, sure bool) {
		err := t.d.DB.NoteWatchmanItemDelivery(l.ItemID, delivery)
		switch {
		case delivery == askanswer.DeliveryHeld:
			if err != nil {
				log.Printf("watchman twin: %v", err)
			}
			return
		case lineTyped(delivery):
			err = errors.Join(err, t.d.DB.EndWatchmanLine(l.ID, l.SessionID, delivery, t.d.Clock()))
		case delivery == askanswer.DeliveryUnknown:
			err = errors.Join(err, t.d.DB.EndWatchmanLine(l.ID, l.SessionID, db.WatchmanLineUnsure, t.d.Clock()))
		case over:
			err = errors.Join(err, t.d.DB.EndWatchmanLine(l.ID, 0, db.WatchmanLineOver, t.d.Clock()))
		case marked && !sure && delivery == askanswer.DeliveryNoSession:
			// It may have been typed: the mark stays, as of a line that was lost.
		case marked:
			err = errors.Join(err, t.d.DB.GiveBackWatchmanLines(l))
		}
		if err != nil {
			log.Printf("watchman twin: %v", err)
		}
		t.ownLines.Delete(l.ID)
	}
	delivery, unsure := t.d.Answerer.DeliverLineTracked(ctx, l.SessionID, l.Line, still, func(delivery string) { ended(delivery, false) })
	if unsure {
		delivery = askanswer.DeliveryUnknown
	}
	ended(delivery, true)
}

// decidePermission is the twin's decision on request req of item it, with
// no write: parked (deny) when the request is the owner's or something it
// rests on cannot be read; denied with line, the text for the agent, when it
// goes back to be rewritten; otherwise the model decides between allow and
// deny, a deny with its line too. An allow is checked again on fresh reads (the live branch, its shared
// branches, the folders and the owner's limits may have moved while the model
// ran) and stands only with the same verdict. A model that hands the request
// to the owner is handed (deny), but a call Go could not judge is only denied:
// the owner is not asked about it. The error is the model's.
//
// waiting runs the model's part with what the owner wrote, more than once when
// he writes meanwhile (job.decideWaiting), and its error is returned too. spent
// is what the calls cost, also with an error.
func (t *Twin) decidePermission(ctx context.Context, it db.WatchmanItem, req *db.PermissionRequest,
	waiting func(context.Context, func([]watchman.OwnerLine) (settled bool, err error)) error) (o db.WatchmanOutcome, line string, spent *digest.Usage, err error) {
	now := t.d.Clock()
	// settled is Go's own end of the request; false when the model's answer
	// counts.
	settled := func(v watchman.Verdict, unreadable string, dec *watchman.Decision) bool {
		switch {
		case unreadable != "":
			o = outcomeOf(dec, OutcomeParked, now)
			o.ParkReason = unreadable
		case v.Class == watchman.ClassOwner:
			o = outcomeOf(dec, OutcomeParked, now)
			o.ParkReason = limitReason(v.Limit)
		case v.Class == watchman.ClassRewrite:
			line = watchman.RewriteText(v)
			o = sentBack(dec, line, now)
		default:
			return false
		}
		return true
	}
	verdict, unreadable := t.permissionVerdict(ctx, it, req)
	if settled(verdict, unreadable, nil) {
		return o, line, nil, nil
	}
	err = waiting(ctx, func(lines []watchman.OwnerLine) (bool, error) {
		o, line = db.WatchmanOutcome{}, "" // of the decision before it
		dec, err := t.d.Decide(ctx, watchman.Item{
			WorkbenchID: it.WorkbenchID, ItemID: it.ID, SessionID: it.SessionID, TargetID: it.TargetID, Category: watchman.CategoryPermission,
			Options:   permissionOptions,
			Situation: permissionSituation(verdict, req), DecidedBefore: now, OwnerLines: lines,
		})
		spent = addUsage(spent, dec.Usage)
		dec.Usage = spent
		if err != nil {
			return false, err //nolint:wrapcheck // the model's, read by its type
		}
		if dec.Choice == PermissionAllow {
			again, unreadable := t.permissionVerdict(ctx, it, req)
			if settled(again, unreadable, &dec) {
				return true, nil
			}
			if !reflect.DeepEqual(again, verdict) {
				o = sentBack(&dec, db.GuardNotChecked, now)
				o.Error = errVerdictChanged
				line = permissionDenyLine(req, db.GuardNotChecked)
				return true, nil
			}
		}
		if dec.Handoff == watchman.HandoffOwnerOnly {
			if verdict.Class != watchman.ClassReview {
				o = outcomeOf(&dec, OutcomeHanded, now)
				return false, nil
			}
			dec.Choice = PermissionDeny
		}
		if dec.Choice != PermissionAllow {
			line = permissionDenyLine(req, dec.Rationale)
		}
		o = outcomeOf(&dec, OutcomeAnswered, now)
		return false, nil
	})
	if err != nil {
		return db.WatchmanOutcome{}, "", spent, err
	}
	return o, line, spent, nil
}

// permissionDenyLine is the line of a denied request, as a refused check's:
// without it the agent has only the hook's text, which after the model's own
// deny says the owner decides.
func permissionDenyLine(req *db.PermissionRequest, reason string) string {
	call := req.Summary
	if req.ToolName == "Bash" {
		call = withoutDescription(call)
	}
	return guardAnswerLine(false, watchman.Redact(call), cmp.Or(strings.TrimSpace(watchman.Redact(reason)), db.GuardRefusedNoWhy))
}

// sentBack is a deny that is not the model's, for reason: no decision of the
// twin's, so its choice is db.GuardRewrite and nobody judges, counts or
// learns it. Of dec, the model's answer when it was asked, only the cost
// counts.
func sentBack(dec *watchman.Decision, reason string, now time.Time) db.WatchmanOutcome {
	d := watchman.Decision{Choice: db.GuardRewrite, Rationale: reason, Category: watchman.CategoryPermission}
	if dec != nil {
		d.Usage = dec.Usage
	}
	return outcomeOf(&d, OutcomeAnswered, now)
}

// permissionSituation is request req as the model reads it, its description
// included; a call Go stopped opens with the guard's fact line. The stored
// summary is short (the hook cuts it), so nothing is cut here: the model
// judges the whole call.
func permissionSituation(v watchman.Verdict, req *db.PermissionRequest) string {
	text := "Tool: " + req.ToolName + "\n" + strings.TrimSpace(req.Summary)
	if v.Class == watchman.ClassReview {
		text = guardFact(v.Limit, v.Word) + "\n" + text
	}
	return watchman.Redact(text)
}

// permissionVerdict is the class of request req on fresh reads, a clipped
// one's included. unreadable says what could not be read (fail closed: the
// request parks); v counts only when it is "".
func (t *Twin) permissionVerdict(ctx context.Context, it db.WatchmanItem, req *db.PermissionRequest) (v watchman.Verdict, unreadable string) {
	ask, err := t.permissionAsk(ctx, req)
	if err != nil {
		log.Printf("watchman twin: item %d: %v", it.ID, err)
		return v, reasonUnreadablePrefix + reasonText(err)
	}
	extra, err := t.d.DB.WatchmanExtraLimits()
	if err != nil {
		log.Printf("watchman twin: item %d: %v", it.ID, err)
		return v, reasonUnreadablePrefix + "the owner's limits"
	}
	v = watchman.Classify(ask, extra)
	if req.SummaryClipped {
		v = clippedVerdict(v)
	}
	return v, ""
}

// clippedVerdict is the verdict of a request whose stored text was cut
// short, v being the one of the text that is left: always a rewrite. An
// owner's action in sight is one he cannot be shown whole; otherwise the
// hidden tail may hold one.
func clippedVerdict(v watchman.Verdict) watchman.Verdict {
	switch v.Class {
	case watchman.ClassRewrite:
		return v
	case watchman.ClassOwner:
		v.Class, v.Why = watchman.ClassRewrite, watchman.WhyNotWhole
		return v
	case watchman.ClassPass, watchman.ClassReview: // below
	}
	return watchman.Verdict{Class: watchman.ClassRewrite, Limit: watchman.LimitUnreadable, Why: watchman.WhyHidden}
}

// permissionAsk is request req as the hard-limit table reads it: the
// session's folder and worktrees and its workbench's folder; a shell
// command a branch-dependent row can hit also gets the session's live
// branch and the branches it shares (liveBranchInfo). The error names what
// could not be read.
func (t *Twin) permissionAsk(ctx context.Context, req *db.PermissionRequest) (watchman.PermissionAsk, error) {
	s, err := t.d.DB.GetTerminalSession(req.TerminalSessionID)
	if err != nil {
		return watchman.PermissionAsk{}, fmt.Errorf("the session: %w", err)
	}
	wb, err := t.d.DB.GetWorkbench(req.WorkbenchID)
	if err != nil {
		return watchman.PermissionAsk{}, fmt.Errorf("the workbench: %w", err)
	}
	wts, err := t.d.DB.SessionWorktrees(ctx, req.TerminalSessionID)
	if err != nil {
		return watchman.PermissionAsk{}, fmt.Errorf("the session's worktrees: %w", err)
	}
	ask := watchman.PermissionAsk{
		Tool: req.ToolName, Summary: req.Summary, SummaryClipped: req.SummaryClipped,
		WorkbenchFolder: wb.FolderPath, Worktrees: []string{s.FolderPath},
		// Cwd stays unknown: the row does not record where the call starts,
		// so a relative path is unplaced and the path rows stop it. Input
		// stays unknown too: of a file tool only the path is stored.
	}
	if req.ToolName == "Bash" {
		ask.Summary = withoutDescription(req.Summary)
	}
	ask.UID, ask.TempDir = watchman.UserPlaces()
	for _, w := range wts {
		ask.Worktrees = append(ask.Worktrees, w.Root)
	}
	// Only a command a branch-dependent row can hit pays for the live reads
	// (git, and gh over the network).
	if req.ToolName == "Bash" && watchman.BranchDependent(ask) {
		dir := s.FolderPath
		ask.Branch = t.liveBranchInfo(ctx, dir)
	}
	return ask, nil
}

// liveBranch is the branch checked out in dir, "" when it cannot be read
// (the table then treats it as shared).
func (t *Twin) liveBranch(ctx context.Context, dir string) string {
	ctx, cancel := context.WithTimeout(ctx, permissionLiveReadLimit)
	defer cancel()
	out, err := t.d.Run(ctx, dir, "git", "rev-parse", "--abbrev-ref", "HEAD")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// liveBranchInfo is the session's branch at dir and the branches it shares
// with others, read live: the default branches, the base of the current
// branch's PR, and the current branch itself when an open PR builds on it.
// The two gh lookups run apart. Shared stays nil (unknown: every
// destructive ref move then parks) when the branch is unknown or detached
// or a lookup that could add a shared branch failed; an open PR on top of
// the current branch still marks it shared then (Current "": the table's
// most closed view, the current branch shared and the rest unknown).
func (t *Twin) liveBranchInfo(ctx context.Context, dir string) *watchman.BranchInfo {
	current := t.liveBranch(ctx, dir)
	b := &watchman.BranchInfo{Current: current}
	if current == "" || current == "HEAD" {
		return b
	}
	base, hasPR, ownErr := t.ownPRBase(ctx, dir)
	onTop, topErr := t.prOnTop(ctx, dir, current)
	switch {
	case topErr != nil:
		return b
	case ownErr != nil:
		if onTop {
			b.Current = ""
		}
		return b
	}
	b.Shared = []string{"main", "master"}
	if hasPR {
		b.Shared = append(b.Shared, base)
	}
	if onTop {
		b.Shared = append(b.Shared, current)
	}
	return b
}

// ownPRBase is the base of the current branch's PR at dir; hasPR false
// with no error when gh says the branch has none.
func (t *Twin) ownPRBase(ctx context.Context, dir string) (base string, hasPR bool, err error) {
	rctx, cancel := context.WithTimeout(ctx, permissionLiveReadLimit)
	defer cancel()
	out, err := t.d.Run(rctx, dir, "gh", "pr", "view", "--json", "baseRefName", "--jq", ".baseRefName")
	if err != nil {
		if noPullRequest(err) {
			return "", false, nil
		}
		return "", false, err
	}
	base = strings.TrimSpace(string(out))
	if base == "" || strings.ContainsAny(base, " \t\n") {
		return "", false, fmt.Errorf("unreadable PR base %q", watchman.Clip(base, 80))
	}
	return base, true, nil
}

// noPullRequest reports gh's answer for a branch with no PR (not a
// failed read).
func noPullRequest(err error) bool {
	text := logredact.Full(err)
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		text += " " + string(ee.Stderr)
	}
	return strings.Contains(text, "no pull requests found")
}

// prOnTop reports an open PR whose base is branch at dir.
func (t *Twin) prOnTop(ctx context.Context, dir, branch string) (bool, error) {
	rctx, cancel := context.WithTimeout(ctx, permissionLiveReadLimit)
	defer cancel()
	out, err := t.d.Run(rctx, dir, "gh", "pr", "list", "--base", branch, "--state", "open", "--limit", "1", "--json", "number")
	if err != nil {
		return false, err
	}
	var prs []struct {
		Number int `json:"number"`
	}
	if err := json.Unmarshal(out, &prs); err != nil {
		return false, err
	}
	return len(prs) > 0, nil
}

// closePermission writes the twin's allow or deny on the request with the
// item's finish o in the same transaction. A lost compare-and-set writes
// nothing (permissionLost); a lost lease writes nothing at all. It reports
// whether the request was closed here.
func (j *job) closePermission(ctx context.Context, allow bool, o db.WatchmanOutcome, line string) (stored db.WatchmanLine, done bool) {
	stored = db.WatchmanLine{SessionID: j.perm.TerminalSessionID, ItemID: j.it.ID, Line: line, CreatedAt: j.now()}
	closed, err := j.t.d.Answerer.ClosePermission(ctx, askanswer.PermissionDecision{
		RequestID: j.perm.ID, SessionID: j.perm.TerminalSessionID, Allow: allow, DecidedBy: askanswer.ByWatchman,
		Also: func(tx *sql.Tx) error {
			if err := j.finishTx(tx, o); err != nil || line == "" {
				return err
			}
			var err error
			if stored.ID, err = j.t.d.DB.AddWatchmanOwnLineTx(tx, stored.SessionID, stored.ItemID, line, stored.CreatedAt); err == nil {
				j.t.ownLines.Store(stored.ID, true) // before the commit shows it to DeliverLines
			}
			return err
		},
	})
	if (err != nil || !closed) && stored.ID != 0 {
		j.t.ownLines.Delete(stored.ID)
	}
	switch {
	case errors.Is(err, errLeaseLost):
		log.Printf("watchman twin: item %d: lease lost, nothing written", j.it.ID)
	case errors.Is(err, errKindChanged):
		j.release()
	case err != nil:
		j.fail(ctx, err)
	case !closed:
		j.permissionLost(o)
	}
	return stored, err == nil && closed
}

// permissionLost closes an item whose request was no longer pending: an
// answer of the Mac or the phone (or a newer prompt of the session) is the
// owner's, journalled owner first with a park's or a rewrite's text dropped; a
// hook that stopped waiting (expired) or a request gone with its session
// drops the item before any decision and finishes it superseded, its choice
// kept, after one.
func (j *job) permissionLost(o db.WatchmanOutcome) {
	o.ParkReason, o.Error = "", ""
	req, err := j.t.d.DB.GetPermissionRequest(j.it.RefID)
	if errors.Is(err, db.ErrPermissionRequestNotFound) || (err == nil && req.Status == db.PermissionExpired) {
		if o.Choice == "" {
			j.drop()
			return
		}
		o.Outcome = OutcomeSuperseded
		j.finishAlone(o)
		return
	}
	if o.Outcome == OutcomeParked || o.Choice == db.GuardRewrite {
		o.Choice, o.Rationale = "", ""
	}
	o.Outcome = OutcomeOwnerFirst
	j.finishAlone(o)
}
