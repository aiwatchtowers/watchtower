package automations

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"watchtower/internal/aiconsent"
	"watchtower/internal/automations/blocks"
	"watchtower/internal/db"
)

// runEnd is how a run ends: its terminal status, error kind and message.
type runEnd struct {
	status, kind, msg string
	// abandoned: the script goroutine was left behind (AbandonedRuns).
	abandoned bool
}

func failedEnd(kind string, err error) *runEnd {
	return &runEnd{status: db.RunFailed, kind: kind, msg: err.Error()}
}

// claimKind is how a run came to runClaimed.
type claimKind struct {
	// inline is ExecuteInline's run (the CLI's dry run) or
	// ExecuteBuiltinInline's (a slot run): a ctx that ends there is the
	// caller stopping, and the run does not stay waiting for a resume.
	inline bool
	// resumeReason is set for a run resumed after a restart: the reason it
	// waited with, which it gets back when the daemon stops again before
	// its replay reached the wait.
	resumeReason string
	// owner: the inline caller's ctx serves the owner's gesture (D3), so the
	// run is owner-started whatever its trigger.
	owner bool
	// epoch is the writer-lease epoch the run was claimed (or resumed)
	// under; its wait leaves without a write once the lease is held under
	// another one (leaseMovedLeave), and a running journalled run stops
	// once the lease is lost or moves (fenceLive).
	epoch uint64
	// voidMark is db.HandbackSkipMark read before the claim (0 with no
	// barrier, -1 when unreadable: every void counts): the barrier before
	// the run's External effects refuses a fenced void above it
	// (beforeEffect), one that dropped this attempt's changes.
	voidMark int64
	// effectEpoch is ExecutorOptions.EffectLease's epoch when an inline run
	// was claimed (effectFenced); 0 without EffectLease.
	effectEpoch uint64
	// aoh: claimed on the always-on host (HostLease.AOH): Env.AOHHost.
	aoh bool
}

// runClaimed executes a run this executor claimed and finishes it. Every
// claimed run reaches a terminal status here: a finish the database refuses
// is retried, then written as a plain failed/backend end without the commit
// (writeFinish); only when that fails too does the run stay active until the
// next daemon start ends it as interrupted. The exception is a run that
// waits when the daemon stops and can resume (AUTO-08, board #795): it is
// left waiting, and the next daemon resumes it. So is a journalled run the
// writer lease left (fenceLive, leaseMovedLeave): it writes nothing more,
// its row is the holder's. The caller (goRun, runInline) wakes the poll
// once the run is no longer live.
func (e *Executor) runClaimed(ctx context.Context, runID int64, a *db.Automation, how claimKind) {
	run, err := e.db.GetAutomationRun(runID)
	if errors.Is(err, db.ErrAutomationRunNotFound) {
		return // deleted with its workbench (cascade): nothing left to finish
	}
	if err != nil {
		e.logger.Printf("automations: run %d: reading the claimed run: %v", runID, err)
		e.finish(ctx, runID, a, how, db.RunFinish{Status: db.RunFailed, ErrorKind: db.ErrKindBackend, Error: err.Error()}, nil, false)
		return
	}
	ctx = runOrigin(ctx, run, how)
	env, sb, end := e.prepare(ctx, run, a, how)
	if end != nil {
		e.finish(ctx, runID, a, how, db.RunFinish{Status: end.status, ErrorKind: end.kind, Error: end.msg}, nil, false)
		return
	}
	v, runErr := e.runSandbox(env, sb)
	if e.runGone(runID) {
		return
	}
	if e.leaseMoved(runID) {
		if rw, _ := env.Ctx.Value(runWaitKey{}).(*runWait); rw != nil && rw.left.Load() {
			e.logger.Printf("automations: run %d left: the writer lease moved while it waited; the holder resumes it", runID)
		} else {
			e.logger.Printf("automations: run %d stopped: the writer lease moved while it ran; the holder ends it", runID)
		}
		return
	}
	if e.leftWaiting(ctx, env, how) {
		return
	}
	f, commit, abandoned := e.outcome(ctx, env, v, runErr, how.inline)
	e.finish(ctx, runID, a, how, f, commit, abandoned)
}

// runOrigin marks the run's ctx for the per-call consent check (spec §4.3):
// owner-started for an owner trigger (manual, button, dry_run, reply) or an
// owner caller (how.owner); else admitted as unit "run:<id>", since the run
// was claimed under consent and finishes even when the owner pauses
// meanwhile (D12).
func runOrigin(ctx context.Context, run *db.AutomationRun, how claimKind) context.Context {
	if how.owner || !aiconsent.BackgroundTrigger(run.Trigger) {
		return aiconsent.WithOwnerStarted(ctx)
	}
	return aiconsent.WithAdmitted(ctx, fmt.Sprintf("run:%d", run.ID))
}

// leftWaiting handles a run the daemon's stop leaves active: a wait that
// stays waiting for its resume (its active time so far is recorded), or a
// resumed run whose replay had not reached its wait yet (it goes back to
// waiting, for the next start to judge again). It reports whether the run
// was left so.
func (e *Executor) leftWaiting(ctx context.Context, env *Env, how claimKind) bool {
	rw, _ := env.Ctx.Value(runWaitKey{}).(*runWait)
	left := rw != nil && rw.left.Load()
	resumedReplay := how.resumeReason != "" && ctx.Err() != nil && env.Replay != nil && !env.Replay.Live()
	if (left || resumedReplay) && e.fenced(env.Automation, how, e.writer.lease) {
		// Not marked moved (markLeaseMoved): both cases are reached only
		// while the executor stops (stayWaiting needs its stopping signal,
		// resumedReplay a stopped run ctx), so no later poll of this
		// executor exists to sweep it; the next start's sweep does.
		e.logger.Printf("automations: run %d left: the writer lease moved; the holder resumes or ends it", env.Run.ID)
		return true
	}
	switch {
	case left:
		if err := e.db.AddAutomationRunUsage(env.Run.ID, db.RunUsage{ActiveMS: env.Meter.ActiveMS()}); err != nil {
			e.logger.Printf("automations: run %d: recording its active time: %v", env.Run.ID, err)
		}
		e.logger.Printf("automations: run %d stays waiting; the next daemon start resumes it", env.Run.ID)
		return true
	case resumedReplay:
		if err := e.db.SetAutomationRunWaiting(env.Run.ID, how.resumeReason); err != nil {
			e.logger.Printf("automations: run %d: returning it to waiting: %v", env.Run.ID, err)
			return false
		}
		if err := e.db.AddAutomationRunUsage(env.Run.ID, db.RunUsage{ActiveMS: env.Meter.ActiveMS()}); err != nil {
			e.logger.Printf("automations: run %d: recording its active time: %v", env.Run.ID, err)
		}
		e.logger.Printf("automations: run %d stopped during its replay; it stays waiting for the next start", env.Run.ID)
		return true
	}
	return false
}

// runGone reports whether the run's row is gone: a workbench delete removes
// its automations' runs by cascade (PROJ-02) while one may be in flight. The
// run then ends quietly — its journal writes failed against the vanished
// rows, and there is nothing left to finish or report.
func (e *Executor) runGone(runID int64) bool {
	_, err := e.db.GetAutomationRun(runID)
	return errors.Is(err, db.ErrAutomationRunNotFound)
}

// prepare re-parses the run's snapshot (never the file) and builds its
// sandbox. A non-nil runEnd ends the run before any script code runs: a
// snapshot that does not parse (failed/not_runnable), start-form values the
// snapshot's form refuses (failed/input), a malformed event payload or an unreadable
// store (failed/backend), a script that does not compile (failed/script).
func (e *Executor) prepare(ctx context.Context, run *db.AutomationRun, a *db.Automation, how claimKind) (*Env, *Sandbox, *runEnd) {
	b := e.b
	if b.ForJob != nil {
		ctx, b = b.ForJob(ctx, b)
	}
	r, err := ParseRecipe(a.Slug, []byte(run.RecipeSnapshot), ScopeOf(*a))
	if err != nil {
		return nil, nil, failedEnd(db.ErrKindNotRunnable, fmt.Errorf("the recipe does not parse: %w", err))
	}
	m, err := ParseManifest(r.Permissions, r.Outputs, r.Scope)
	if err != nil {
		return nil, nil, failedEnd(db.ErrKindNotRunnable, fmt.Errorf("the permission manifest does not parse: %w", err))
	}
	// Every run, a resumed one too, passes here: a reply run of a snapshot
	// without inbox:reply never reaches its script.
	if run.Trigger == db.TriggerReply {
		if _, err := m.AllowInboxReply(); err != nil {
			return nil, nil, failedEnd(db.ErrKindPermission, err)
		}
		if end := e.replyCardChanged(run); end != nil {
			return nil, nil, end
		}
	}
	trig, err := triggerInfo(run, a, r)
	var ie *inputError
	switch {
	case errors.As(err, &ie):
		return nil, nil, failedEnd(db.ErrKindInput, err)
	case err != nil:
		return nil, nil, failedEnd(db.ErrKindBackend, err)
	}
	meter := e.newMeter(run, r)
	state, err := e.db.GetAutomationState(a.ID)
	if err != nil {
		return nil, nil, failedEnd(db.ErrKindBackend, err)
	}
	dry := run.Trigger == db.TriggerDryRun
	journal := NewJournal(e.db, run.ID, dry).UseClock(e.clock)
	rw := &runWait{runID: run.ID, meter: meter, pauseTimeout: pauseTimeout(r), journal: journal, local: localRun(*run, a),
		journalled: a.Scope != string(ScopeWorkbench), epoch: how.epoch}
	if !how.inline {
		rw.stopping = ctx.Done()
	}
	env := &Env{
		Ctx: withRunWait(ctx, rw),
		Run: run, Automation: a, Recipe: r, Manifest: m, DryRun: dry,
		Journal: journal,
		Meter:   meter, Buffer: NewCommitBuffer(state), Wait: e.Waiter(), Trigger: trig,
		AOHHost: how.aoh,
	}
	if !dry {
		env.beforeEffect = e.beforeEffect(a, run.ID, how)
		env.effectFence = e.effectFence(a, how)
	}
	if !dry {
		env.Replay = newRecorder()
	}
	if how.resumeReason != "" {
		if end := e.prepareResume(env); end != nil {
			return nil, nil, end
		}
	}
	sb, err := NewSandbox(env, e.modules(b))
	if err != nil {
		return nil, nil, classifyRunError(err)
	}
	return env, sb, nil
}

// prepareResume sets a resumed run up for its replay: the player over its
// log and journal, and the meter carrying what the run already spent (its
// replayed calls spend nothing). A log that does not fit the journal ends
// the run failed/interrupted, as a restart did before.
func (e *Executor) prepareResume(env *Env) *runEnd {
	run := env.Run
	steps, err := e.db.ListAutomationRunSteps(run.ID)
	if err != nil {
		return failedEnd(db.ErrKindBackend, err)
	}
	records, err := e.db.ListAutomationRunReplay(run.ID)
	if err != nil {
		return failedEnd(db.ErrKindBackend, err)
	}
	player, err := newPlayer(records, steps, func(replayed int) {
		e.logger.Printf("automations: run %d resumed after restart (replayed %d steps)", run.ID, replayed)
	})
	if err != nil {
		return &runEnd{status: db.RunFailed, kind: db.ErrKindInterrupted,
			msg: "interrupted by a daemon restart: " + err.Error()}
	}
	env.Replay = player
	env.Meter.carry(run.InputTokens+run.OutputTokens, time.Duration(run.ActiveMS)*time.Millisecond)
	return nil
}

// newMeter starts the run's meter on its snapshotted budgets (the recipe's
// when the run carries none). There is no daily cap across runs (D25, ask
// #294).
func (e *Executor) newMeter(run *db.AutomationRun, r *Recipe) *Meter {
	budget := Budget{Tokens: run.BudgetTokens, Minutes: run.BudgetMinutes}
	if budget.Tokens <= 0 {
		budget.Tokens = r.Budget.Tokens
	}
	if budget.Minutes <= 0 {
		budget.Minutes = r.Budget.Minutes
	}
	return NewMeter(budget, e.clock)
}

func pauseTimeout(r *Recipe) time.Duration {
	h := r.PauseTimeoutHours
	if h <= 0 {
		h = DefaultPauseTimeoutHours
	}
	return time.Duration(h) * time.Hour
}

// triggerInfo builds the script's trigger object. An event run's event_json
// must decode as db.AutomationEventPayload with every event an object (S5);
// so must a dry run's, when it carries one (the events an event recipe's dry
// run plays). A reply run's must decode as db.ReplyPayload. Every run of a
// slot automation (RunsAtSlot) carries its input instead, {"builtin": …}.
// A recipe with a start form gets trigger.input first, from the run's
// input_json checked against the snapshot's form (runInput); values that do
// not fit, values queued for a form the snapshot no longer has included,
// are an *inputError.
func triggerInfo(run *db.AutomationRun, a *db.Automation, r *Recipe) (TriggerInfo, error) {
	t := TriggerInfo{
		Kind: run.Trigger, RunID: run.ID, OriginRunID: run.OriginRunID(), ScheduledFor: run.ScheduledFor,
		CatchUp: run.Trigger == db.TriggerCatchUp, DryRun: run.Trigger == db.TriggerDryRun,
	}
	if len(r.Inputs) > 0 || run.InputJSON != nil {
		in, err := runInput(run, a, r)
		if err != nil {
			return t, err
		}
		t.Input = in
	}
	if a.RunsAtSlot() {
		in, err := builtinInputOf(run.EventJSON)
		t.Builtin = in
		return t, err
	}
	if run.Trigger == db.TriggerButton && r.Trigger.Button != nil {
		t.Button = r.Trigger.Button.Label
	}
	if run.Trigger == db.TriggerReply {
		reply, err := replyInfo(run.EventJSON)
		t.Reply = reply
		return t, err
	}
	if run.Trigger != db.TriggerEvent && (run.Trigger != db.TriggerDryRun || run.EventJSON == "") {
		return t, nil
	}
	var p db.AutomationEventPayload
	if err := json.Unmarshal([]byte(run.EventJSON), &p); err != nil {
		return t, fmt.Errorf("decoding the run's event payload: %w", err)
	}
	t.Events = make([]map[string]any, 0, len(p.Events))
	for i, raw := range p.Events {
		var ev map[string]any
		if err := json.Unmarshal(raw, &ev); err != nil || ev == nil {
			return t, fmt.Errorf("decoding the run's event payload: event %d is not an object", i)
		}
		t.Events = append(t.Events, ev)
	}
	t.Truncated = p.Truncated
	return t, nil
}

// inputChangedMsg ends a run whose queued values no longer fit the form of
// the snapshot it claimed (the recipe changed between queue and claim).
const inputChangedMsg = "the start form changed after this run was queued; run it again"

// inputError is a run's start-form values the snapshot's form refuses; the
// run ends failed/input before its script.
type inputError struct{ msg string }

func (e *inputError) Error() string { return e.msg }

// runInput is trigger.input for a run of a recipe with a start form, or of
// a row that carries values: the row's values validated against the
// snapshot's form, or its defaults when the row has none (a schedule,
// event, sync or reply run). A NULL row whose required field has no default
// gets "<name> needs its start form: <label>" (D12); stored values that no
// longer fit, or that a snapshot without a form cannot take, get
// inputChangedMsg. A snapshot without a form and a NULL row is nil, nil.
func runInput(run *db.AutomationRun, a *db.Automation, r *Recipe) (map[string]any, error) {
	var raw []byte
	if run.InputJSON != nil {
		raw = append([]byte{}, *run.InputJSON...) // non-nil even for "": stored, so not "no values"
	}
	in, err := ValidateInput(r.Inputs, raw)
	switch {
	case err == nil:
		return in, nil
	case raw == nil:
		return nil, &inputError{msg: a.Name + " " + err.Error()}
	}
	return nil, &inputError{msg: inputChangedMsg}
}

// replyCardChangedMsg is the error of a reply run cancelled because its card
// changed between the press and the run's start.
const replyCardChangedMsg = "The card changed after the button was pressed; nothing ran. Press the button on the updated card."

// replyCardChanged ends a reply run before its script when the pressed card
// no longer carries the content hash the press was checked against: a
// living rewrite changed it, or output.remove deleted the row. The run ends
// cancelled/cancelled; a payload without content_hash (a card from before
// content hashes, a press from before this check) runs as before. Every
// start passes here, a resumed one too. The card is found by
// ReplyOutputLocalID: a run the peer queued names it by the peer's id.
func (e *Executor) replyCardChanged(run *db.AutomationRun) *runEnd {
	var p db.ReplyPayload
	if err := json.Unmarshal([]byte(run.EventJSON), &p); err != nil {
		return failedEnd(db.ErrKindBackend, fmt.Errorf("decoding the run's reply payload: %w", err))
	}
	if p.Reply.ContentHash == "" {
		return nil
	}
	id, err := e.db.ReplyOutputLocalID(run, p.Reply)
	var o *db.AutomationOutput
	if err == nil {
		o, err = e.db.GetAutomationOutput(id)
	}
	switch {
	case errors.Is(err, db.ErrOutputNotFound):
	case err != nil:
		return failedEnd(db.ErrKindBackend, err)
	case o.ContentHash == p.Reply.ContentHash:
		return nil
	}
	return &runEnd{status: db.RunCancelled, kind: db.ErrKindCancelled, msg: replyCardChangedMsg}
}

// replyInfo decodes a reply run's event_json into the script's
// trigger.reply. Data is the stored action's data (null when it has none).
func replyInfo(eventJSON string) (map[string]any, error) {
	var p db.ReplyPayload
	if err := json.Unmarshal([]byte(eventJSON), &p); err != nil {
		return nil, fmt.Errorf("decoding the run's reply payload: %w", err)
	}
	var data any
	if len(p.Reply.Data) > 0 {
		if err := json.Unmarshal(p.Reply.Data, &data); err != nil {
			return nil, fmt.Errorf("decoding the run's reply payload: data: %w", err)
		}
	}
	return map[string]any{
		"output_id": p.Reply.OutputID, "action": p.Reply.Action, "value": p.Reply.Value, "data": data,
		"card": map[string]any{"title": p.Reply.Card.Title, "link": p.Reply.Card.Link},
	}, nil
}

// runSandbox runs the script while a watcher re-reads the run's status every
// PollInterval and on Wake: a run ended from outside (a CLI cancel) is
// interrupted.
func (e *Executor) runSandbox(env *Env, sb *Sandbox) (any, error) {
	done, watched := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(watched)
		e.watchStatus(env.Run.ID, sb, done)
	}()
	v, err := sb.Run()
	close(done)
	<-watched
	return v, err
}

func (e *Executor) watchStatus(runID int64, sb *Sandbox, done <-chan struct{}) {
	for {
		nudge := e.nudged()
		ended, err := e.runEnded(runID)
		if err != nil {
			e.logger.Printf("automations: run %d: re-reading its status: %v", runID, err)
		}
		if ended {
			sb.Interrupt(InterruptCancel)
			return
		}
		select {
		case <-done:
			return
		case <-nudge:
		case <-e.clock.After(PollInterval):
		}
	}
}

// runEnded reports whether the run is no longer active (cancelled, ended by
// anyone but this executor, or its row deleted with its workbench).
func (e *Executor) runEnded(runID int64) (bool, error) {
	r, err := e.db.GetAutomationRun(runID)
	if errors.Is(err, db.ErrAutomationRunNotFound) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	return r.Status != db.RunRunning && r.Status != db.RunWaiting, nil
}

// outcome maps the script's result to the run's finish: success commits the
// buffer (never for a dry run), also when the journal failed to write (the
// run's error then notes the incomplete journal); a cancel
// that came from the daemon stopping (ctx done) is interrupted, not
// cancelled.
func (e *Executor) outcome(ctx context.Context, env *Env, v any, runErr error, inline bool) (db.RunFinish, *db.RunCommit, bool) {
	f := db.RunFinish{ActiveMS: env.Meter.ActiveMS()}
	if env.Replay != nil && !env.Replay.Live() && ranDifferently(runErr) {
		// A resumed run's script diverged from its log, or ended before it
		// reached the call it waited in: nothing it did was executed.
		f.Status, f.ErrorKind = db.RunFailed, db.ErrKindScript
		f.Error = (&replayDivergence{seq: env.Replay.replayPos()}).Error()
		return f, nil, false
	}
	jerr := env.Journal.Err()
	if jerr != nil {
		e.logger.Printf("automations: run %d: writing its journal: %v", env.Run.ID, jerr)
	}
	if runErr == nil {
		f.Status, f.Summary = db.RunSucceeded, runSummary(env.Buffer, v)
		if jerr != nil {
			// The script's registry writes and shell() commands already
			// happened: failing the run would drop its state (a cursor) and
			// make the next run repeat them (board #562). It commits, and
			// its error says the journal is incomplete.
			f.Error = clipUTF8(journalIncompleteNote+jerr.Error(), SummaryClipBytes)
		}
		if env.DryRun {
			return f, nil, false
		}
		return f, env.Buffer.Commit(), false
	}
	end := classifyRunError(runErr)
	if u := env.unavailable.Load(); u != nil && interruptedFor(runErr, InterruptConnectionUnavailable) {
		end.msg = fmt.Sprintf("%sQuick Connection %q is not available on the always-on host", ConnectionUnavailablePrefix, u.name)
		if u.cause != "" {
			end.msg += ": " + u.cause
		}
		end.msg = clipUTF8(end.msg, SummaryClipBytes)
		if !env.DryRun {
			f.Card = unavailableCard(env, u.name)
		}
	}
	if end.status == db.RunCancelled && ctx.Err() != nil {
		end.status, end.kind, end.msg = db.RunFailed, db.ErrKindInterrupted, stoppedMessage(inline, env.DryRun)
	}
	f.Status, f.ErrorKind, f.Error = end.status, end.kind, end.msg
	return f, nil, end.abandoned
}

// interruptedFor reports whether err is an interrupt for reason.
func interruptedFor(err error, reason InterruptReason) bool {
	var ri *RunInterrupted
	return errors.As(err, &ri) && ri.Reason == reason
}

// Text of the card a connection_unavailable end leaves in the Inbox (owner
// ask #2590, AUTO-04 amendment). The phone line goes in the body: a card
// has no phone-only text.
const (
	unavailableCardTitle = "%s is not signed in on the always-on host"
	unavailableCardBody  = "%s ran on the always-on host and could not reach %s.\n\n" +
		"Sign in on the always-on host from Watchtower on your tower: Settings → Mobile."
	// UnavailableCardOpen is the card's Sign In link: the always-on host
	// section of Settings → Mobile on the tower.
	UnavailableCardOpen = "watchtower-nav://settings/mobile#always-on-host"
)

// UnavailableCardKey is the living key of the connection_unavailable card
// of connection: one card per (automation, connection), in the reserved
// system namespace (db.SystemOutputKeyPrefix) no recipe key can reach.
func UnavailableCardKey(connection string) string {
	return db.SystemOutputKeyPrefix + "connection_unavailable:" + connection
}

// unavailableCard is the system Inbox card of a run that ended
// connection_unavailable for connection: written with the run's end in one
// transaction (RunFinish.Card), so it lands once or not at all, and
// journalled with the run's other outputs. The recipe's buffered outputs
// are not part of it (AUTO-04). Done and Dismiss are every card's own.
//
// It is a living card under UnavailableCardKey, so a recipe that keeps
// running into the same missing connection (every 15 minutes, say) keeps
// one card instead of flooding the Inbox: each end rewrites it, with the
// latest run. A repeat while the card is open keeps it as it is (read
// state included). A card the owner closed (Done or Dismiss) before the
// run started comes back open, unread and at the top of the feed
// (db.reopenSystemCardTx), so a sign-in that expires again is never
// silent; one closed while the run was going stays closed.
func unavailableCard(env *Env, connection string) *db.AutomationOutput {
	name := env.Automation.Name
	if name == "" {
		name = env.Automation.Slug
	}
	o := db.AutomationOutput{Kind: outputKindInbox, AutomationID: env.Automation.ID, RunID: env.Run.ID,
		OutputKey: UnavailableCardKey(connection),
		Title:     fmt.Sprintf(unavailableCardTitle, connection),
		Body:      fmt.Sprintf(unavailableCardBody, name, connection),
		Actions: []db.InboxAction{{Kind: db.InboxActionLink, Label: "Sign In on the Always-on Host",
			Open: UnavailableCardOpen, Primary: true}}}
	o.ContentHash = blocks.ContentHash(o.Title, o.Body, nil, o.Priority, o.Link, o.Actions)
	return &o
}

// ranDifferently reports whether a resumed run's replay ended because its
// script ran differently: a divergence, a return, or an uncaught exception
// before its waiting call. A deadline, budget, cancel or memory interrupt,
// the step cap or an abandoned script keep their own end.
func ranDifferently(runErr error) bool {
	if runErr == nil {
		return true
	}
	var se *ScriptError
	if !errors.As(runErr, &se) {
		return false
	}
	return se.Message != errTooMuchMemory().Message && se.Message != errTooManySteps().Message
}

// stoppedMessage is the error of a run whose executor's ctx ended under it.
func stoppedMessage(inline, dry bool) string {
	switch {
	case inline && dry:
		return "the dry run was stopped before it finished"
	case inline:
		return "the run was stopped before it finished"
	}
	return "the daemon stopped while the run was in flight"
}

// classifyRunError maps a sandbox error to the run's end (spec §7.8).
func classifyRunError(err error) *runEnd {
	var ri *RunInterrupted
	var se *ScriptError
	var pe *PreParseError
	switch {
	case errors.As(err, &ri):
		end := interruptEnd(ri.Reason)
		end.msg, end.abandoned = ri.Error(), ri.Abandoned
		return end
	case errors.As(err, &se) && se.Name == ErrNamePermissionDenied:
		return failedEnd(db.ErrKindPermission, err)
	case errors.As(err, &se) && se.Name == ErrNamePrimitiveFailed:
		return failedEnd(db.ErrKindBackend, err)
	case errors.As(err, &se), errors.As(err, &pe):
		return failedEnd(db.ErrKindScript, err)
	default:
		return failedEnd(db.ErrKindBackend, err)
	}
}

func interruptEnd(r InterruptReason) *runEnd {
	switch r {
	case InterruptTimeout:
		return &runEnd{status: db.RunTimedOut, kind: db.ErrKindTimeout}
	case InterruptBudget:
		return &runEnd{status: db.RunBudgetExceeded, kind: db.ErrKindBudget}
	case InterruptExpired:
		return &runEnd{status: db.RunExpired, kind: db.ErrKindExpired}
	case InterruptMemory:
		return &runEnd{status: db.RunFailed, kind: db.ErrKindScript}
	case InterruptConnectionUnavailable:
		return &runEnd{status: db.RunFailed, kind: db.ErrKindBackend}
	default:
		return &runEnd{status: db.RunCancelled, kind: db.ErrKindCancelled}
	}
}

// runSummary is the last output.report title, else the returned value as
// text (marshalForStep: a string as is, anything else as JSON, nothing for no
// value), clipped to SummaryClipBytes.
func runSummary(b *CommitBuffer, returned any) string {
	outs := b.Outputs()
	for i := len(outs) - 1; i >= 0; i-- {
		if outs[i].Kind == outputKindReport {
			return clipUTF8(outs[i].Title, SummaryClipBytes)
		}
	}
	return clipUTF8(marshalForStep(returned), SummaryClipBytes)
}

// finish writes the run's terminal status (and commit). A run already ended
// by someone else (a CLI cancel, the stale-dry-run sweep) refuses with
// ErrRunNotActive: that is the expected end of a cancelled run, not an
// error. An abandoned script disables its automation.
//
// A journalled run's finish is fenced by the writer lease (spec §6.1,
// Task 21): the lease is asked once more before the write (the probe,
// which may run the daemon's deferred built-in sweep, so outside the
// transaction) and again inside it, under the write lock (finishFence:
// the in-memory LeaseNow). Not held, or held under another epoch than the
// run was claimed under: nothing is written — no end, no commit, no
// active time, no runaway disable — and the holder ends the row. What is
// left is the lease lapsing between the in-transaction check and the
// COMMIT: the lease lives in memory, not in the database, so the two are
// never one atomic step.
func (e *Executor) finish(ctx context.Context, runID int64, a *db.Automation, how claimKind, f db.RunFinish, commit *db.RunCommit, abandoned bool) {
	if e.fenced(a, how, e.writer.lease) {
		e.leaseMovedBeforeEnd(runID)
		return
	}
	now := e.clock.Now()
	f.Now = now
	f.Fence = e.finishFence(a, how)
	if abandoned {
		f.Error += "; the automation was disabled: " + runawayDisabledReason
	}
	err := e.writeFinish(ctx, runID, f, commit)
	switch {
	case errors.Is(err, errLeaseMoved):
		e.leaseMovedBeforeEnd(runID)
		return
	case errors.Is(err, db.ErrAutomationRunNotFound):
		return // deleted with its workbench meanwhile (runGone): nothing to record or disable
	case errors.Is(err, db.ErrRunNotActive):
		// Ended by someone else; still record the active time measured
		// here — unless the lease moved meanwhile: the other host ended it.
		if f.ActiveMS > 0 && !e.fenced(a, how, e.writer.lease) {
			if err := e.db.AddAutomationRunUsage(runID, db.RunUsage{ActiveMS: f.ActiveMS}); err != nil {
				e.logger.Printf("automations: run %d: recording its active time: %v", runID, err)
			}
		}
	case err != nil:
		e.logger.Printf("automations: run %d: finishing as %s: %v", runID, f.Status, err)
	}
	if !abandoned {
		return
	}
	e.logger.Printf("automations: run %d of %q: its script did not stop after the interrupt and was abandoned; automation disabled (%s)",
		runID, a.Slug, runawayDisabledReason)
	if err := e.db.DisableRunawayAutomation(a.ID, runawayDisabledReason, now); err != nil {
		e.logger.Printf("automations: disabling runaway automation %q: %v", a.Slug, err)
	}
}

// leaseMovedBeforeEnd records a finish the writer-lease fence refused: the
// row stays active, and it is marked moved so that untrack has the next
// poll holding the lease sweep it — also when the lease comes back under
// the same epoch (a brief loss: a format block, a voided pending, a
// sleep's slack), where no new-epoch sweep would ever end it and it would
// hold a MaxConcurrent slot until a restart.
func (e *Executor) leaseMovedBeforeEnd(runID int64) {
	e.markLeaseMoved(runID)
	e.logger.Printf("automations: run %d: the writer lease moved before its end; the holder ends it", runID)
}

// fenced reports whether a's run claimed under how may no longer write:
// a journalled (non-workbench) run while lease says the writer lease is
// not held, or held under another epoch than the run's.
func (e *Executor) fenced(a *db.Automation, how claimKind, lease func() HostLease) bool {
	if a.Scope == string(ScopeWorkbench) {
		return false
	}
	l := lease()
	return !l.Held || l.Epoch != how.epoch
}

// finishFence is RunFinish.Fence for a's run claimed under how: nil for a
// workbench recipe's run (never journalled), else errLeaseMoved once the
// in-memory lease (leaseNow) says the run is fenced.
func (e *Executor) finishFence(a *db.Automation, how claimKind) func() error {
	if a.Scope == string(ScopeWorkbench) {
		return nil
	}
	return func() error {
		if e.fenced(a, how, e.leaseNow) {
			return errLeaseMoved
		}
		return nil
	}
}

// journalIncompleteNote starts the error of a succeeded run whose journal
// lost a write.
const journalIncompleteNote = "the run succeeded, but its journal is incomplete: "

// finishRetries is how many times a refused finish is retried before the
// plain failed end (writeFinish).
const finishRetries = 3

// finishRetryPause is the pause before retry n (1 s, 2 s, 3 s): a write lock
// another process held past busy_timeout is usually released by then. It
// ends early when ctx is done.
func finishRetryPause(ctx context.Context, attempt int) {
	select {
	case <-ctx.Done():
	case <-time.After(time.Duration(attempt) * time.Second):
	}
}

// retryableFinish reports whether a finish error may pass on a retry: not a
// run that is gone or already ended, not a finish the database refused
// before writing anything (db.ErrInvalidRunFinish: the same every time),
// and not one the writer-lease fence refused (errLeaseMoved: the run is
// the holder's now, so neither a retry nor the fallback end is written).
func retryableFinish(err error) bool {
	return err != nil && !errors.Is(err, db.ErrAutomationRunNotFound) && !errors.Is(err, db.ErrRunNotActive) &&
		!errors.Is(err, db.ErrInvalidRunFinish) && !errors.Is(err, errLeaseMoved)
}

// writeFinish writes f (and commit), retrying a refused write finishRetries
// times while ctx lasts (a daemon stopping leaves the run to the restart
// sweep). When a finish with a commit still fails, the run is ended
// failed/backend without the commit, so it does not hold its concurrency
// slots until the daemon restarts (AUTO-08); its state and outputs stay
// uncommitted (AUTO-04). So is a finish carrying a system card
// (RunFinish.Card, the connection_unavailable card): it ends failed/backend
// without the card. A finish without either is already that minimal write
// and keeps its own status and error.
func (e *Executor) writeFinish(ctx context.Context, runID int64, f db.RunFinish, commit *db.RunCommit) error {
	err := e.db.FinishAutomationRun(runID, f, commit)
	for attempt := 1; attempt <= finishRetries && retryableFinish(err) && ctx.Err() == nil; attempt++ {
		e.logger.Printf("automations: run %d: finishing as %s failed (attempt %d): %v", runID, f.Status, attempt, err)
		e.finishPause(ctx, attempt)
		err = e.db.FinishAutomationRun(runID, f, commit)
	}
	if (commit == nil && f.Card == nil) || !retryableFinish(err) {
		return err
	}
	e.logger.Printf("automations: run %d: finishing as %s failed (%v); ending it failed without its commit",
		runID, f.Status, err)
	fallback := db.RunFinish{Status: db.RunFailed, ErrorKind: db.ErrKindBackend, ActiveMS: f.ActiveMS, Now: f.Now, Fence: f.Fence,
		Error: clipUTF8(fmt.Sprintf("the run could not be finished as %s: %v", f.Status, err), SummaryClipBytes)}
	return e.db.FinishAutomationRun(runID, fallback, nil)
}
