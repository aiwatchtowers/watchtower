package watchmanact

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log"
	"slices"
	"strings"

	"watchtower/internal/askanswer"
	"watchtower/internal/asks"
	"watchtower/internal/db"
	"watchtower/internal/logredact"
	"watchtower/internal/providers"
	"watchtower/internal/sessionfeed"
	"watchtower/internal/watchman"
	"watchtower/internal/workbenchfolders"
)

// Item outcomes the twin writes (watchman_items.outcome).
const (
	OutcomeAnswered   = "answered"
	OutcomeHanded     = "handed"
	OutcomeParked     = "parked"
	OutcomeOwnerFirst = "owner_first"
	// OutcomeSuperseded: the ask was withdrawn or replaced after the twin decided it.
	OutcomeSuperseded = "superseded"
)

// Copy (spec 2026-11-16-watchman-design, verbatim).
const (
	// ParkedPrefix starts the answer of a parked item: "Parked for the owner: <reason>".
	ParkedPrefix = db.WatchmanParkedPrefix
	// HandedPrefix starts the answer of a handed item: "Handed to the owner: <what he must do>".
	HandedPrefix = db.WatchmanHandedPrefix
	// CheckAnswerText answers a check the twin cannot run.
	CheckAnswerText = "The owner is away — verify what you can yourself (tests, screenshots, make desktop-shots) and continue"
	// checkOwnerWrote follows it in a session the owner wrote in since its
	// hand-over.
	checkOwnerWrote = ". What the owner wrote in this session comes first: if they said to wait with this, wait."
	// LearningReason parks a permission prompt of a workbench Watchman is
	// still learning; its other items wait queued (RunOnce).
	LearningReason = "Watchman is still learning this workbench"
)

// The twin's options on a finish handover (spec §3).
const (
	HandoverContinue = "Continue in a new session"
	HandoverPark     = "Park for the morning"
	HandoverAccept   = "Accept as done"
)

// HandoverOptions are the handover choices, in order.
var HandoverOptions = []string{HandoverContinue, HandoverPark, HandoverAccept}

// Builder copy: park reasons the spec leaves to the builder.
const (
	reasonUnreadableAsk  = "the ask could not be read"
	reasonUnmappable     = "the twin's answer did not fit the ask's questions"
	reasonRunIsOwners    = "the twin told the agent to run it, and the ask names a merge or a command that is only yours"
	reasonLabelFailed    = "the hard-limit check did not answer"
	reasonNoTarget       = "the session has no target to continue on"
	reasonParkForMorning = "the twin left this handover for the morning"
	// reasonThroughParent parks the handover of a session covered through its
	// parent alone (spec 4.3a): what comes next may be a start.
	reasonThroughParent = "Watchman has this session through its parent only, so a next session is yours to start"
	// reasonBrowserGrant parks a browser grant ask (BROWSER-04): only the
	// owner answers it, so the twin leaves it open, with no model call.
	reasonBrowserGrant = "a browser grant is the owner's alone"
	refusedPrefix      = "the AI provider refused: "
	// pendingStart is a "Continue" handover's error until its next session
	// started: written with the answer, claimed as startingMark by a start,
	// cleared when it succeeds, back to pending when it fails (retried by
	// the next pass, at most MaxAttempts tries).
	pendingStart = db.WatchmanStartPending
	startingMark = db.WatchmanStartClaimed
	// mayHaveStarted replaces a startingMark found with no start running (a
	// crash mid-start): never retried, so nothing starts twice.
	mayHaveStarted = "next session may have started — check the workbench"
	// startTakenBack ends an owed start whose session and target are no
	// longer armed.
	startTakenBack    = "Next session not started: Watchman was taken back"
	startFailedPrefix = "starting the next session: "
	handoverBriefHead = sessionfeed.WatchmanPrefix + "The previous session on this target handed its work over to a new session:\n\n"
)

// limitReasons are the park reasons of the hard limits: the ask-text table's
// and the permission table's (watchman.Classify).
var limitReasons = map[watchman.HardLimit]string{
	watchman.LimitMainRef:       "a merge, push or rebase onto main",
	watchman.LimitRelease:       "a release",
	watchman.LimitTag:           "a tag",
	watchman.LimitTestFlight:    "a TestFlight upload",
	watchman.LimitOutward:       "a message outside the workbench",
	watchman.LimitUnreadable:    "a command that cannot be read",
	watchman.LimitSendPack:      "a git send-pack",
	watchman.LimitForcePush:     "a force push",
	watchman.LimitResetShared:   "a forced move of a shared branch",
	watchman.LimitDeleteOutside: "a delete outside the session's worktrees",
	watchman.LimitStandingGrant: "an edit of the agent's own permissions",
	watchman.LimitKeyFiles:      "a file with keys or passwords",
	watchman.LimitSystemFiles:   "a change to a system or settings file",
	watchman.LimitOutsideFolder: "a file outside the workbench folder and its worktrees",
	watchman.LimitOwner:         "a limit the owner added",
}

func limitReason(l watchman.HardLimit) string {
	if r, ok := limitReasons[l]; ok {
		return r
	}
	return string(l)
}

// askLimitReason is limitReason for an ask: the ask-text table no longer
// parks a merge (Watchman merges the PR itself), so main_ref there is a push
// or rebase only.
func askLimitReason(l watchman.HardLimit) string {
	if l == watchman.LimitMainRef {
		return "a push or rebase onto main"
	}
	return limitReason(l)
}

// handle decides one leased item. Its context ends with the lease: an
// attempt that runs past it writes nothing (the item was retaken).
func (t *Twin) handle(ctx context.Context, it db.WatchmanItem) {
	j := &job{t: t, parent: ctx, it: it, lease: *it.LeaseUntil}
	ctx, cancel := context.WithTimeout(ctx, j.lease.Sub(j.now()))
	defer cancel()
	if it.Kind == "permission" {
		j.permission(ctx)
		return
	}
	if it.Kind == "guard" {
		j.guardCheck(ctx)
		return
	}
	ask, err := t.d.DB.GetOwnerAskByID(it.RefID)
	if it.Kind == "handover" && it.Error == db.WatchmanHandoverHeld {
		j.closeHeld(ctx, ask, err)
		return
	}
	switch {
	case errors.Is(err, db.ErrAskNotFound):
		j.drop()
		return
	case err != nil:
		j.fail(ctx, err)
		return
	}
	j.ask = ask
	switch ask.Status {
	case "open":
	case "withdrawn":
		j.drop()
		return
	default: // answered or delivered before the twin took it
		if it.Kind == "handover" {
			// A handover beside the twin's own earlier answer to the ask
			// (finish_session after the question was decided): decided
			// without answering the ask again.
			ours, err := t.d.DB.WatchmanAskAnsweredByTwin(it.RefID)
			if err != nil {
				j.fail(ctx, err)
				return
			}
			if ours {
				j.answered = true
				break
			}
		}
		j.finishAlone(j.outcome(OutcomeOwnerFirst))
		return
	}
	if !j.notBrowserGrant(ctx) {
		return
	}
	if it.Attempts > MaxAttempts {
		j.park(ctx, failedReason(it.Error))
		return
	}
	var p asks.Payload
	if err := json.Unmarshal([]byte(ask.Payload), &p); err != nil {
		j.park(ctx, reasonUnreadableAsk)
		return
	}
	switch it.Kind {
	case "check":
		// No model weighs the owner's lines here: the agent is told to.
		lines, ok := j.ownerLines(ctx)
		if !ok {
			return
		}
		text := CheckAnswerText
		if len(lines) > 0 {
			text += checkOwnerWrote
		}
		if !j.ownerQuietSince(ctx) {
			return
		}
		j.answerText(ctx, p, text, j.outcome(OutcomeAnswered))
	case "review_doc":
		j.decideReviewDoc(ctx, p)
	case "handover":
		j.decideHandover(ctx, p)
	default:
		j.decideQuestion(ctx, p)
	}
}

// notBrowserGrant is false when the item's ask asks for a browser grant
// (BROWSER-04), after parking it with its ask left open: the twin never
// answers one, and never calls a model for it. A failed check fails the
// attempt (retried); the last attempt parks with the ask left open too, so
// an unknown ask is never read as "not a grant" nor answered with the
// failure. Both parks of an open ask recheck it open in their transaction
// (keepAskOpen): an owner who answered meanwhile is journalled owner_first
// (WATCHMAN-02).
func (j *job) notBrowserGrant(ctx context.Context) bool {
	grant, err := j.t.d.DB.IsBrowserGrantAsk(ctx, j.it.RefID)
	// Only an ask still open is rechecked: a handover beside the twin's own
	// answer (j.answered) has a closed ask the owner never answered.
	keepOpen := j.ask != nil && j.ask.Status == "open" && !j.answered
	switch {
	case err != nil:
		// Presetting j.parked is load-bearing: it routes fail's last attempt
		// to finishParked (the ask left open) instead of j.park, which would
		// answer a possible grant ask with the failure.
		o := j.outcome(OutcomeParked)
		o.ParkReason = failedReason(watchman.Clip(reasonText(err), errorTextLimit))
		j.parked = &o
		j.keepAskOpen = keepOpen
		j.fail(ctx, err)
		return false
	case grant:
		o := j.outcome(OutcomeParked)
		o.ParkReason = reasonBrowserGrant
		j.parked = &o
		j.keepAskOpen = keepOpen
		j.finishParked(ctx, o)
		return false
	}
	return true
}

// closeHeld settles a held handover the lease took because its ask no
// longer waits for the finish, with no model call: an ask gone or
// withdrawn closes it superseded, one the owner answered owner-first. Any
// other state (a race with the lease's own check) gives it back.
func (j *job) closeHeld(ctx context.Context, ask *db.OwnerAsk, err error) {
	switch {
	case errors.Is(err, db.ErrAskNotFound) || (err == nil && ask.Status == "withdrawn"):
		j.finishAlone(j.outcome(OutcomeSuperseded))
	case err != nil:
		j.fail(ctx, err)
	case ask.Status == "open":
		j.release()
	default:
		ours, err := j.t.d.DB.WatchmanAskAnsweredByTwin(ask.ID)
		switch {
		case err != nil:
			j.fail(ctx, err)
		case ours:
			j.release()
		default:
			j.finishAlone(j.outcome(OutcomeOwnerFirst))
		}
	}
}

// ownerClosed reports an ask-bound item whose ask the owner closed himself
// (answered, withdrawn or gone): leased while its workbench is still
// learning, it closes owner_first, superseded or goes with no model call
// (handle, closeHeld for a held handover). A handover beside the twin's own
// earlier answer is not: it would be decided, so it waits for the learning.
// ask and err are the lease filter's one read of the ask (readLeaseAsk); a
// read error is not closed (the item stays queued).
func (t *Twin) ownerClosed(it db.WatchmanItem, ask *db.OwnerAsk, err error) bool {
	switch {
	case errors.Is(err, db.ErrAskNotFound):
		return true
	case err != nil:
		log.Printf("watchman twin: item %d: %v", it.ID, err)
		return false
	case ask.Status == "open":
		return false
	case it.Kind != "handover" || ask.Status == "withdrawn":
		return true
	}
	ours, err := t.d.DB.WatchmanAskAnsweredByTwin(ask.ID)
	if err != nil {
		log.Printf("watchman twin: item %d: %v", it.ID, err)
		return false
	}
	return !ours
}

// situation is the redacted ask text the model decides on (title, summary,
// changes, questions with their options).
func (j *job) situation(p asks.Payload) string {
	return watchman.Redact(watchman.AskSituation(j.ask.Title, j.ask.Summary, j.ask.Changes, p.Questions))
}

// checkText is what the Go table reads before the model (and, redacted, the
// label call): the title, the summary and the questions' text — not an
// option the agent offers nor the changes field, which are not a decision
// yet (the choice is checked after the model).
func (j *job) checkText(p asks.Payload) string {
	return AskCheckText(j.ask.Title, j.ask.Summary, p)
}

// decideQuestion is a question ask: parked by the Go table or the label
// before the model, decided, parked by either after it, then answered. An
// ask naming a behavior contract or a guard test carries the contract fact
// line and the owner choice. Its questions may be answered "run it yourself"
// (watchman.ChoiceRunYourself) unless the ask names a merge or an owner's
// command (watchman.RunYourselfFits); then that answer parks the item.
func (j *job) decideQuestion(ctx context.Context, p asks.Payload) {
	dir, err := j.t.sessionInventoryDir(ctx, j.it)
	unresolved := errors.Is(err, errDocFolderUnresolved)
	if unresolved {
		log.Printf("watchman twin: item %d: %v", j.it.ID, err)
	} else if err != nil {
		j.fail(ctx, err)
		return
	}
	fact := askFact(dir, !unresolved, askFactText(*j.ask, p))
	options := questionOptions(p)
	mayRun, err := watchman.RunYourselfFits(ctx, j.t.d.DB, *j.ask, p)
	if err != nil {
		log.Printf("watchman twin: item %d: %q is not offered: %v", j.it.ID, watchman.ChoiceRunYourself, err)
	}
	if mayRun {
		options = watchman.WithRunYourself(options)
	}
	if !j.decide(ctx, p, watchman.Item{Options: withOwner(options, fact)}, fact) {
		return
	}
	if !mayRun && saysRunYourself(j.dec.Choice) {
		j.park(ctx, reasonRunIsOwners)
		return
	}
	ans, err := answerFromDecision(p, *j.dec)
	if err != nil {
		log.Printf("watchman twin: item %d: %s", j.it.ID, reasonUnmappable)
		j.park(ctx, reasonUnmappable)
		return
	}
	j.answer(ctx, &askanswer.AnswerRequest{Answer: ans}, j.outcome(OutcomeAnswered))
}

// decideHandover is a finish handover: continue in a new session on the
// item's target, park it for the morning, or accept it as done.
//
// "Continue" is a start, and a parent gives no right to one (spec 4.3a): the
// handover of a session covered through its parent alone is parked for the
// owner with no model call.
func (j *job) decideHandover(ctx context.Context, p asks.Payload) {
	own, err := j.t.d.DB.WatchmanItemArmed(j.it.SessionID, j.it.TargetID)
	if err != nil {
		j.fail(ctx, err)
		return
	}
	if !own {
		j.park(ctx, reasonThroughParent)
		return
	}
	if !j.decide(ctx, p, watchman.Item{Category: watchman.CategoryFinish, Options: HandoverOptions}, "") {
		return
	}
	switch j.dec.Choice {
	case HandoverContinue:
		if j.it.TargetID == 0 {
			j.park(ctx, reasonNoTarget)
			return
		}
		// The start is owed from the answer's own transaction on, so a crash
		// before it is retried by the next pass (retryStarts).
		o := j.outcome(OutcomeAnswered)
		o.Error = pendingStart
		if !j.answerText(ctx, p, HandoverContinue, o) {
			return
		}
		j.t.startNext(ctx, j.it, j.ask)
	case HandoverPark:
		reason := strings.TrimSpace(j.dec.Rationale)
		if reason == "" {
			reason = reasonParkForMorning
		}
		j.park(ctx, reason)
	default:
		j.answerText(ctx, p, HandoverAccept, j.outcome(OutcomeAnswered))
	}
}

// decide runs the checks around the model: the Go table and the label call
// on the question (either parks), the model, the same two on question +
// choice, then a hand-back. fact, the contract fact line ("" when none), is
// the item's Fact: it leads the model's situation, never the label call's
// text or the precedent search; with it the owner choice — the whole reply,
// or one question's answer of several — parks the item before any mapping.
// The model reads what the owner wrote in the session (ownerLines), and nothing
// it chose is applied once he wrote more (ownerQuietSince); a hard limit parks
// whatever he wrote.
// It returns true with j.dec set when the caller answers with the choice;
// false when the item was parked, handed, queued again or lost.
func (j *job) decide(ctx context.Context, p asks.Payload, it watchman.Item, fact string) bool {
	text, situation := j.checkText(p), j.situation(p)
	if l, ok := watchman.AskParkedBy(text); ok {
		j.park(ctx, askLimitReason(l))
		return false
	}
	if j.labelParks(ctx, watchman.Redact(text)) || j.reviewLeftToOwner(ctx) {
		return false
	}
	if it.Situation != "" { // the goal's criteria not met, for the model only; first, past any clip
		it.Situation += "\n\n"
	}
	it.Situation += situation
	it.WorkbenchID, it.DecidedBefore = j.it.WorkbenchID, j.now()
	it.Fact, it.Contract = fact, fact != ""
	it.ItemID, it.SessionID, it.TargetID = j.it.ID, j.it.SessionID, j.it.TargetID
	lines, ok := j.ownerLines(ctx)
	if !ok {
		return false
	}
	it.OwnerLines = lines
	dec, err := j.t.d.Decide(ctx, it)
	if err != nil {
		j.decideFailed(ctx, err)
		return false
	}
	j.dec = &dec
	if fact != "" && (isOwner(dec.Choice) || answersOwner(p, dec.Choice)) {
		if j.ownerQuietSince(ctx) {
			j.park(ctx, reasonGoalLeavesToOwner)
		}
		return false
	}
	if l, ok := watchman.AskParkedBy(text + "\n" + dec.Choice); ok {
		j.park(ctx, askLimitReason(l))
		return false
	}
	// The label after the model sees the whole situation, options included,
	// with the choice.
	if j.labelParks(ctx, situation+"\n"+watchman.Redact(dec.Choice)) || !j.ownerQuietSince(ctx) {
		return false
	}
	if dec.Handoff == watchman.HandoffOwnerOnly {
		j.handBack(ctx, p, dec)
		return false
	}
	return true
}

// handBack leaves the step to the owner: the ask is answered with what he must
// do. A document review takes no text answer, so it is left as park leaves it:
// its ask open and its session told, the item released while its loop runs.
func (j *job) handBack(ctx context.Context, p asks.Payload, dec watchman.Decision) {
	o := j.outcome(OutcomeHanded)
	if j.it.Kind != "review_doc" {
		j.answerText(ctx, p, HandedPrefix+watchman.Clip(strings.TrimSpace(dec.Rationale), errorTextLimit), o)
		return
	}
	if j.loopReopened() {
		j.release()
		return
	}
	j.finishParked(ctx, o)
}

// labelParks runs the light-tier check on text and parks when it says so,
// fails or runs past labelTimeout — even with a late answer (fail closed). A
// stopping worker is not a park: the item is released. true when the item
// was handled.
func (j *job) labelParks(ctx context.Context, text string) bool {
	lctx, cancel := context.WithTimeout(ctx, labelTimeout)
	defer cancel()
	parked, reason, err := j.t.d.Parked(lctx, text)
	switch {
	case ctx.Err() != nil:
		j.fail(ctx, ctx.Err())
		return true
	case err != nil, lctx.Err() != nil:
		j.park(ctx, reasonLabelFailed)
		return true
	case parked:
		j.park(ctx, reason)
		return true
	}
	return false
}

// decideFailed handles a Decide error: a provider refusal is retried once
// after ProviderRetry, then parked with the provider's reason, as is one of the
// MaxAttempts-th attempt; anything else is a failed attempt.
func (j *job) decideFailed(ctx context.Context, err error) {
	var f *providers.Failure
	if ctx.Err() == nil && errors.As(err, &f) && providerRefused(f) {
		reason := refusedPrefix + watchman.Clip(f.Error(), errorTextLimit)
		if strings.HasPrefix(j.it.Error, refusedPrefix) || j.it.Attempts >= MaxAttempts {
			j.park(ctx, reason)
			return
		}
		j.requeue(j.now().Add(ProviderRetry), reason)
		return
	}
	j.fail(ctx, err)
}

// providerRefused reports a provider that would not run the call (a limit,
// an outage, no fallback) rather than a call that ran and answered badly or
// was stopped.
func providerRefused(f *providers.Failure) bool {
	switch f.Category {
	case providers.Cancelled, providers.Timeout, providers.InvalidOutput, providers.ContextLimit:
		return false
	case providers.Quota, providers.RateLimit, providers.Overload, providers.Auth, providers.Model, providers.Policy,
		providers.Budget, providers.Transport, providers.Capability, providers.Unknown:
		return true
	}
	return true // a category added later: treat it as a refusal
}

// park answers the ask "Parked for the owner: <reason>" (a permission
// prompt: denies it, decided by watchman) and finishes the item parked; a
// review — of a document (its ask takes no text answer) or of a diff (no
// ask) — keeps waiting for the owner, the item finished parked all the same
// and the session told (finishParked). A document review whose spec review
// is busy (queued, running or its author loop open: a loop that reopened
// meanwhile, or a spec or plan review with questions, which parks before
// decideReviewDoc's busy check) is released instead (loopReopened), every
// ReleaseBackoff, and decided again once the loop ends.
func (j *job) park(ctx context.Context, reason string) { j.parkAs(ctx, reason, "") }

// parkAs is park with errText as the item's error, by which a reader knows
// this kind of park.
func (j *job) parkAs(ctx context.Context, reason, errText string) {
	if j.it.Kind == "review_doc" && j.loopReopened() {
		j.release()
		return
	}
	o := j.outcome(OutcomeParked)
	o.ParkReason, o.Error = reason, errText
	j.parked = &o
	if j.perm != nil {
		j.closePermission(ctx, false, o, "")
		return
	}
	if j.ask == nil || j.it.Kind == "review_doc" {
		j.finishParked(ctx, o)
		return
	}
	var p asks.Payload
	if err := json.Unmarshal([]byte(j.ask.Payload), &p); err != nil {
		j.finishAlone(o)
		return
	}
	j.answerText(ctx, p, ParkedPrefix+reason, o)
}

// answerText answers the ask with one text (TextAnswer) and finishes the
// item with o; an ask a text cannot answer is finished without one, and so
// is a handover whose ask the twin already answered as a question (true
// once finished: there is nothing more to write on the ask).
func (j *job) answerText(ctx context.Context, p asks.Payload, text string, o db.WatchmanOutcome) bool {
	if j.answered {
		return j.finishAlone(o)
	}
	ans, ok := TextAnswer(j.ask.Kind, p, text)
	if !ok {
		j.finishAlone(o)
		return false
	}
	return j.answer(ctx, &askanswer.AnswerRequest{Answer: ans}, o)
}

// startNext starts the next session of a handover answered "Continue" on
// its target, with the handover text as the brief — only while the session
// is armed directly or that destination target is covered by an armed
// target (else the start is dropped as taken back). It goes through the start
// path (startForTarget), so parallel_sessions and the daily cap hold it like
// any other: refused by them it stays owed, no try spent, and the next pass
// asks again. The start is claimed first (pendingStart → startingMark, counted),
// so two passes never start it twice; success clears it, a failure makes it
// owed again, and the MaxAttempts-th failure ends it with the error. While
// nothing guards the default agent the start stays owed: no try is spent, one
// card tells the owner, and the first pass after he sets another agent starts
// it. Only a start refused that way ends unmade once nobody needs it
// (overStart). One start per item at a time in this process.
//
// A helper's target is its parent session's (helperStart): while a session
// works on it, the parent above all, a main session or a sub-session, the start
// stays owed, and the first pass after that session makes it. Nothing is
// written on a refusal, so a daemon restarted before that pass asks the same
// again. The writers of a sub-session's row are an agent's start_session, its
// restart, and a relaunch of an existing row (a reopen bumps launch_gen,
// created_at unchanged): a row there before the claim wins, for the claim
// reads them in its own transaction; one after it runs beside the started
// session. Known limit: a sub-session relaunched between the look at the host
// (goneSubSessions) and the claim is still counted gone, so both run.
//
// The owner may start a session on the target of a refused start himself
// meanwhile. Its row is there before the claim: he wins, for the claim reads
// the rows in its own transaction and counts his even when the run was not
// live yet at the look before it (db.WatchmanStart.Gone). Its row comes after
// the claim: the claimed start goes on and both run; the claim is held for
// the launch alone.
func (t *Twin) startNext(ctx context.Context, it db.WatchmanItem, ask *db.OwnerAsk) {
	t.mu.Lock()
	if t.starting[it.ID] {
		t.mu.Unlock()
		return
	}
	t.starting[it.ID] = true
	t.mu.Unlock()
	defer func() {
		t.mu.Lock()
		delete(t.starting, it.ID)
		t.mu.Unlock()
	}()
	if t.overStart(ctx, it) {
		return
	}
	helper, ok := t.helperStart(ctx, it)
	if !ok {
		return
	}
	if helper {
		gone, err := t.goneSubSessions(ctx, it)
		if err != nil {
			log.Printf("watchman twin: item %d: %v", it.ID, err)
			return
		}
		ctx = db.WithWatchmanGoneSubSessions(ctx, gone)
	}
	step := &handoverStep{it: it}
	started, _, err := t.startForTarget(ctx, StartReq{WorkbenchID: it.WorkbenchID, TargetID: it.TargetID, ItemID: it.ID, Cause: db.WatchmanStartDrive,
		Brief: handoverBriefHead + db.WatchmanAskText(ask.Title, ask.Summary), CapCause: "the next session after a hand-over", Alone: helper, step: step})
	switch {
	case started:
		if err != nil { // made, its claim not marked
			log.Printf("watchman twin: item %d: %v", it.ID, err)
		}
		t.endStart(ctx, it, startingMark, "")
	case step.refused: // settled by keepOwed
	case !step.claimed:
		if err := noStaleErr(err); err != nil {
			log.Printf("watchman twin: item %d: %v", it.ID, err)
		}
		// At the limit or the cap the start stays owed. A Take back or an act
		// of the owner since the checks above ends it (a start that moved the
		// error leaves it).
		if t.overStart(ctx, it) {
			return
		}
		if helper { // the claim refuses a target closed since the look above
			if _, ok := t.helperStart(ctx, it); !ok {
				return
			}
		}
		if armed, err := t.d.DB.WatchmanStartArmed(it.SessionID, it.TargetID); err == nil && !armed {
			t.endStart(ctx, it, pendingStart, startTakenBack)
		}
	case step.tries >= MaxAttempts:
		log.Printf("watchman twin: item %d: the next session did not start, giving up", it.ID)
		t.endStart(ctx, it, startingMark, watchman.Clip(startFailedPrefix+logredact.Full(err), errorTextLimit))
	default:
		log.Printf("watchman twin: item %d: the next session did not start, retried next pass", it.ID)
		t.setStartError(it.ID, startingMark, pendingStart)
	}
}

// helperStart reports whether it is the hand-over of a helper, a sub-session on
// the target its parent gave it (or a session whose row is gone, which may have
// been one: db.WatchmanStartAlone), whose next session starts only while no other
// session works there: no main session (StartReq.Alone) and, as this start is a
// hand-over's, no sub-session but the helper itself (db.WatchmanStart.Alone). A
// live one that only idles holds it too, with no limit. The wait may be long, so a target
// finished or dismissed meanwhile, by the parent or the owner, ends the owed
// start: ok is false then, and when the reads failed (still owed). The end is a
// compare-and-set on the owed step, so a start claimed meanwhile stays. A
// target closed after this look is refused by the step's claim
// (db.ClaimWatchmanItemStep).
func (t *Twin) helperStart(ctx context.Context, it db.WatchmanItem) (helper, ok bool) {
	helper, err := db.WatchmanStartAlone(ctx, t.d.DB, it.SessionID)
	if err != nil {
		log.Printf("watchman twin: item %d: %v", it.ID, err)
		return false, false
	}
	if !helper {
		return false, true
	}
	target, err := t.d.DB.GetTargetByID(int(it.TargetID))
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		log.Printf("watchman twin: item %d: %v", it.ID, err)
		return false, false
	}
	if target != nil && (target.Status == "done" || target.Status == "dismissed") {
		log.Printf("watchman twin: item %d: %s", it.ID, db.WatchmanOverTargetClosed)
		t.endStart(ctx, it, pendingStart, string(db.WatchmanOverTargetClosed))
		return false, false
	}
	return true, true
}

// goneSubSessions are the unfinished sub-sessions on it's target, but its own
// session, whose run the session host does not have (db.WatchmanStart.Gone is
// the same for the main sessions). One the host cannot tell of is not among
// them, so it holds the start until the host answers.
func (t *Twin) goneSubSessions(ctx context.Context, it db.WatchmanItem) ([]int64, error) {
	ids, err := t.d.DB.WatchmanSubSessionsOn(ctx, it.TargetID, it.SessionID)
	if err != nil || t.d.Live == nil {
		return nil, err //nolint:wrapcheck // WatchmanSubSessionsOn wraps
	}
	return slices.DeleteFunc(ids, func(id int64) bool {
		run, ok, err := t.d.Live(ctx, id)
		if err != nil {
			log.Printf("watchman twin: item %d: reading the live run of session %d: %v", it.ID, id, err)
		}
		return err != nil || ok && !run.Exited
	}), nil
}

// keepOwed leaves a handover's start owed while nothing guards the default
// agent, with one card for the owner; the start's claim (0 = none was made) is
// deleted and a claimed step put back, its try unspent, also when the card
// cannot be written. A step not put back (the daemon died here, or the
// database refused both writes) becomes mayHaveStarted on the next pass, as
// any start the daemon died in.
func (t *Twin) keepOwed(ctx context.Context, step *handoverStep, claim int64, refusal *workbenchfolders.Refusal) {
	ctx = context.WithoutCancel(ctx)
	it := step.it
	_, err := t.d.DB.ParkWatchmanRefusal(ctx, db.WatchmanRefusal{WorkbenchID: it.WorkbenchID, TargetID: it.TargetID, ItemID: it.ID,
		SessionID: it.SessionID, Cause: db.WatchmanRefusedHandover, Agent: refusal.Agent, ClaimID: claim, ReturnStep: step.claimed,
		Reason: refusalCardText(refusal, "")}, t.d.Clock())
	if err != nil {
		err = errors.Join(err, t.dropClaim(ctx, claim))
	}
	if err != nil && step.claimed {
		err = errors.Join(err, t.d.DB.ReturnWatchmanHandoverStart(ctx, it.ID))
	}
	if err != nil {
		log.Printf("watchman twin: item %d: %v", it.ID, err)
	}
}

// endStart ends a handover's owed start with errText ("" = started), its
// refusal cards with it: they speak of a start nobody owes any more.
func (t *Twin) endStart(ctx context.Context, it db.WatchmanItem, was, errText string) {
	if err := t.d.DB.EndWatchmanHandoverStart(context.WithoutCancel(ctx), it.ID, it.TargetID, was, errText); err != nil {
		log.Printf("watchman twin: %v", err)
	}
}

// overStart ends it's owed start when it was refused and nobody needs it any
// more, or its ask is gone (db.EndWatchmanStartIfOver) and reports that nothing is to be started now:
// it ended, or that could not be read (still owed).
func (t *Twin) overStart(ctx context.Context, it db.WatchmanItem) bool {
	over, err := t.d.DB.EndWatchmanStartIfOver(context.WithoutCancel(ctx), it.ID, it.TargetID, t.d.Clock())
	if err != nil {
		log.Printf("watchman twin: item %d: %v", it.ID, err)
		return true
	}
	if over != "" {
		log.Printf("watchman twin: item %d: %s", it.ID, over)
	}
	return over != ""
}

// beforeStartClaim runs between the arming check and the start's claim; a
// seam for the race test.
var beforeStartClaim = func() {}

func (t *Twin) setStartError(id int64, was, errText string) {
	if _, err := t.d.DB.SetWatchmanItemError(id, was, errText); err != nil {
		log.Printf("watchman twin: %v", err)
	}
}

// retryStarts settles the owed starts: one claimed by a start no longer
// running here (a crash) becomes mayHaveStarted, never retried; an owed one
// is started.
func (t *Twin) retryStarts(ctx context.Context) {
	claimed, err := t.d.DB.DoneWatchmanItemsWithError("handover", startingMark)
	if err != nil {
		log.Printf("watchman twin: %v", err)
		return
	}
	for _, it := range claimed {
		t.mu.Lock()
		running := t.starting[it.ID]
		t.mu.Unlock()
		if !running {
			t.endStart(ctx, it, startingMark, mayHaveStarted)
		}
	}
	owed, err := t.d.DB.DoneWatchmanItemsWithError("handover", pendingStart)
	if err != nil {
		log.Printf("watchman twin: %v", err)
		return
	}
	for _, it := range owed {
		ask, err := t.d.DB.GetOwnerAskByID(it.RefID)
		if errors.Is(err, db.ErrAskNotFound) {
			t.overStart(ctx, it)
			continue
		}
		if err != nil || it.TargetID == 0 {
			continue
		}
		t.startNext(ctx, it, ask)
	}
}
