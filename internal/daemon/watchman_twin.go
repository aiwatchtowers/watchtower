package daemon

import (
	"context"
	"time"

	"watchtower/internal/aiconsent"
	"watchtower/internal/askanswer"
	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/digest"
	"watchtower/internal/ownerlines"
	"watchtower/internal/prompts"
	"watchtower/internal/watchman"
	"watchtower/internal/watchmanact"
	"watchtower/internal/watchmangoal"
)

// WatchmanTwin is the twin worker the daemon drives (watchmanact.Twin).
type WatchmanTwin interface {
	RunOnce(ctx context.Context) int
	Wait()
	// RetryHeld retries the held lines; a native one runs in the background
	// (Wait waits for it), so a blocked delivery never stops the loop.
	RetryHeld(ctx context.Context)
	// CheckStalls is the stall watch's tick (spec 2026-11-21-watchman-tuning
	// §4b): a stopped handed agent is pinged, at most 3 times, then parked.
	CheckStalls(ctx context.Context)
	// RelevancePass runs the owed relevance work — the merge gate's leaves,
	// the leaf starts, the owed sweeps (spec 2026-12-01-watchman-autofinish
	// §3), bounded per pass; one pass at a time.
	RelevancePass(ctx context.Context)
	// HoldPlanTasks sets the missing holds from the plans' "Depends on:"
	// lines (spec 2026-12-29-watchman-manager §4.4) and returns the intent of
	// each task it judged; Drive follows it and starts no other task of a
	// plan, so one that waits for another is not started.
	HoldPlanTasks(ctx context.Context) (checked map[int64]string)
	// Drive is the drive step (spec 2026-12-01-watchman-autofinish §4):
	// the next session of an armed target, its umbrella's final merge and
	// "Target #N finished".
	Drive(ctx context.Context, checked map[int64]string)
	// ReadGuardPRs reads the pull requests of the owner's stopped merges
	// that are due, in the background (Wait waits for it).
	ReadGuardPRs(ctx context.Context)
	// DeliverLines types the lines the owner's buttons left for the agents.
	DeliverLines(ctx context.Context)
	// CheckBlocks ends the blocks of tasks whose reason is gone, asks the
	// agents about the others and stamps those that need the owner.
	CheckBlocks(ctx context.Context)
	// CloseMerged closes the armed sessions whose work is done and merged
	// (spec 2026-12-29-watchman-manager §4.6) and returns how many.
	CloseMerged(ctx context.Context) (closed int, err error)
	// SettleCloses ends the closes a dead process left half-way: their
	// sessions are shown again, or said closed.
	SettleCloses(ctx context.Context)
}

// sessionCloser is watchmanact.TwinDeps.CloseSession.
type sessionCloser = func(ctx context.Context, r watchmanact.CloseRequest) error

// SetWatchmanClose wires the close of a session after its merge. Call it
// before SetWatchmanTwin.
func (d *Daemon) SetWatchmanClose(closeSession sessionCloser) {
	d.watchmanClose = closeSession
}

// watchmanStallTick is how often the twin worker checks the armed sessions
// for a stopped agent (the stall watch).
const watchmanStallTick = 60 * time.Second

// watchmanRelevanceTick is how often the relevance pass runs without a wake
// (the leaf starts are read from the status history each pass).
const watchmanRelevanceTick = 60 * time.Second

// watchmanLinesTick is how often the sessions are looked at whose owner's lines
// are due to be saved, without a twin pass.
const watchmanLinesTick = 60 * time.Second

// OwnerLineSaver keeps what the owner wrote in the sessions Watchman covers
// (ownerlines.Reader).
type OwnerLineSaver interface {
	SaveDue(ctx context.Context) error
}

// SetWatchmanTwin wires the twin worker (spec 2026-11-16-watchman-design
// §4) over its own Answerer (its own held-line key; the hub keeps another)
// and start, the session start of a handover the twin continues. Call it
// after SetDB. The decisions run on watchmanTwinGenerator: strong tier for
// watchman.decide, light for the watchman.label park check. A diff review
// reads the session's review place (LiveReviewPlace) and its PR's base
// through gh (GHPRBase). live reads a session's live run from the same
// session port the Answerer delivers through (the stall watch; nil = off).
// checkAgent refuses an agent Watchman may not start (TwinDeps.CheckAgent).
// activity reads the tool call a session has open (the long-call pass; nil = off).
// lines reads what the owner wrote in a session, for the decisions; its saving
// runs beside the twin worker (startWatchmanTwin).
func (d *Daemon) SetWatchmanTwin(a *askanswer.Answerer, live func(ctx context.Context, sessionID int64) (askanswer.LiveRun, bool, error),
	start func(ctx context.Context, workbenchID, targetID int64, brief string) (int64, error),
	stop func(ctx context.Context, sessionID int64, launch uint64) error,
	startIn func(ctx context.Context, p watchmanact.StartPlace) (int64, error),
	checkAgent func(ctx context.Context, agent string) error,
	feed func(ctx context.Context, sessionID int64, n int) ([]string, error),
	activity watchmangoal.ActivityFunc, lines *ownerlines.Reader) {
	d.watchmanTwin = watchmanact.NewTwin(d.watchmanTwinDeps(a, live, start, stop, startIn, checkAgent, feed, activity, lines))
	if lines != nil { // a nil *Reader in the interface would not be nil
		d.watchmanLines = lines
	}
}

// watchmanTwinDeps is SetWatchmanTwin's wiring, apart from the Twin it feeds
// so a test can read what is wired.
func (d *Daemon) watchmanTwinDeps(a *askanswer.Answerer, live func(ctx context.Context, sessionID int64) (askanswer.LiveRun, bool, error),
	start func(ctx context.Context, workbenchID, targetID int64, brief string) (int64, error),
	stop func(ctx context.Context, sessionID int64, launch uint64) error,
	startIn func(ctx context.Context, p watchmanact.StartPlace) (int64, error),
	checkAgent func(ctx context.Context, agent string) error,
	feed func(ctx context.Context, sessionID int64, n int) ([]string, error),
	activity watchmangoal.ActivityFunc, lines *ownerlines.Reader) watchmanact.TwinDeps {
	return watchmanact.TwinDeps{
		DB:       d.db,
		Answerer: a,
		Decide: func(ctx context.Context, it watchman.Item) (watchman.Decision, error) {
			gen, store := d.watchmanTwinGenerator(ctx), prompts.New(d.db, nil)
			return watchmanact.LiveDecide(ctx, d.db, gen, store, watchman.NewLLMLabeler(gen, store), d.logger.Printf, it)
		},
		Parked: func(ctx context.Context, text string) (bool, string, error) {
			labeler := watchman.NewLLMLabeler(d.watchmanTwinGenerator(ctx), prompts.New(d.db, nil))
			return watchmanact.LabelParked(labeler)(ctx, text)
		},
		StartSession:   start,
		StopSession:    stop,
		CloseSession:   d.watchmanClose,
		StartSessionIn: startIn,
		CheckAgent:     checkAgent,
		AIAllowed: func() bool {
			read := d.consent
			if read == nil {
				read = aiconsent.Current
			}
			return read().Allowed()
		},
		Feed:     feed,
		Activity: activity,
		LiveForTarget: func(ctx context.Context, root, except int64) ([]int64, error) {
			return liveOnTarget(ctx, d.db, live, root, except)
		},
		ReviewPlace:    watchmanact.LiveReviewPlace(d.db),
		PRBase:         watchmanact.GHPRBase(watchmanact.ExecRun),
		ReadRun:        watchmanact.GitRead,
		BranchWorktree: watchmanact.BranchWorktreeIn,
		Live:           live,
		Wake:           d.wakeWatchmanTwin,
		Relevance: func(ctx context.Context, in watchman.RelevanceInput) (watchman.RelevanceVerdict, error) {
			return watchmanact.LiveRelevance(d.watchmanTwinGenerator(ctx), prompts.New(d.db, nil))(ctx, in)
		},
		WakeRelevance: d.wakeWatchmanRelevance,
		OwnerLines:    lines,
	}
}

// liveOnTarget is the start path's live count (TwinDeps.LiveForTarget): the
// sessions bound to targetID or anywhere in its subtree, armed or not, other
// than except, whose run the session host still holds and has not seen exit
// (watchmanact.TargetLive; nil live = none is live).
func liveOnTarget(ctx context.Context, database *db.DB, live func(ctx context.Context, sessionID int64) (askanswer.LiveRun, bool, error),
	targetID, except int64) ([]int64, error) {
	return watchmanact.TargetLive(ctx, database, live, targetID, except)
}

// wakeWatchmanTwin asks the twin worker's loop for another pass, as a wait
// point's writer does (non-blocking; a pass already asked for absorbs it):
// the twin calls it when a decision ends and when an item it put back comes
// due, so a queued item never waits for the next cycle.
func (d *Daemon) wakeWatchmanTwin() {
	if ch := d.watchmanWakeCh; ch != nil {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

// watchmanTwinGenerator is the Watchman generator outside the cycle's worker
// pool: a twin call queued behind the cycle's pipelines would run past the
// label check's timeout (which parks) or the item's lease. At most
// watchmanact.MaxDeciding items call at once.
func (d *Daemon) watchmanTwinGenerator(ctx context.Context) digest.Generator {
	return digest.WithCallTimeout(watchmanGeneratorFactory(config.RoutingSnapshot(ctx, d.config)), digest.DaemonAICallTimeout)
}

// startWatchmanTwin runs the twin worker beside the sync loop: once at start,
// then on every Watchman wake (a wait point's writer) and every cycle's
// nudge, without waiting for the cycle; and every watchmanStallTick the
// held-line retries and the stall watch (CheckStalls) on the same goroutine,
// so they never overlap a pass. The returned stop cancels it and waits for the
// items still deciding (killed instead, their leases expire).
func (d *Daemon) startWatchmanTwin(ctx context.Context) (stop func()) {
	if d.watchmanTwin == nil || d.db == nil {
		return func() {}
	}
	if d.watchmanWakeCh == nil {
		d.watchmanWakeCh = make(chan struct{}, 1)
	}
	d.watchmanTwinCycle = make(chan struct{}, 1)
	if d.watchmanRelWake == nil {
		d.watchmanRelWake = make(chan struct{}, 1)
	}
	runCtx, cancel := context.WithCancel(ctx)
	relDone := make(chan struct{})
	go func() {
		defer close(relDone)
		d.runWatchmanRelevance(runCtx)
	}()
	d.watchmanLinesWake = make(chan struct{}, 1)
	linesDone := make(chan struct{})
	go func() {
		defer close(linesDone)
		d.runWatchmanOwnerLines(runCtx)
	}()
	done := make(chan struct{})
	go func() {
		defer close(done)
		tick := time.NewTicker(watchmanStallTick)
		defer tick.Stop()
		for {
			d.phaseWatchmanTwin(runCtx)
			if !d.awaitWatchmanTwinPass(runCtx, tick.C) {
				return
			}
		}
	}()
	return func() {
		cancel()
		<-done
		<-relDone
		<-linesDone
		d.watchmanTwin.Wait()
	}
}

// runWatchmanRelevance runs the relevance pass on its own goroutine, off the
// twin's dispatch pass: once at start, then on every relevance wake (work
// was enqueued) and every watchmanRelevanceTick, one pass at a time, until
// ctx ends.
func (d *Daemon) runWatchmanRelevance(ctx context.Context) {
	tick := time.NewTicker(watchmanRelevanceTick)
	defer tick.Stop()
	for {
		d.phaseWatchmanRelevance(ctx)
		select {
		case <-ctx.Done():
			return
		case <-d.watchmanRelWake:
		case <-tick.C:
		}
	}
}

// runWatchmanOwnerLines saves the owner's lines that are due on its own
// goroutine, since a read may take long and the twin's loop must not wait for
// it: once at start, then after every start of a twin pass and every
// watchmanLinesTick, until ctx ends. It calls no model, so background AI does
// not gate it. A failed save is tried again by a later pass.
func (d *Daemon) runWatchmanOwnerLines(ctx context.Context) {
	if d.watchmanLines == nil {
		return
	}
	tick := time.NewTicker(watchmanLinesTick)
	defer tick.Stop()
	for {
		// The error names sessions and the kinds of failures only (FILES-01).
		if err := d.watchmanLines.SaveDue(ctx); err != nil && ctx.Err() == nil {
			d.logger.Printf("watchman twin: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-d.watchmanLinesWake:
		case <-tick.C:
		}
	}
}

// phaseWatchmanRelevance is one relevance pass under the current routing,
// only while background AI is allowed (BGAI-01: it calls the model).
func (d *Daemon) phaseWatchmanRelevance(ctx context.Context) {
	if ctx.Err() != nil {
		return
	}
	if d.routingJob != nil {
		ctx, _ = d.routingJob(ctx, ctx)
	}
	read := d.consent
	if read == nil {
		read = aiconsent.Current
	}
	if !read().Allowed() {
		return
	}
	d.watchmanTwin.RelevancePass(aiconsent.WithAdmitted(ctx, "phase:watchman-relevance"))
}

// wakeWatchmanRelevance asks for a relevance pass soon (non-blocking; a wake
// already pending absorbs it; a no-op before the loop starts).
func (d *Daemon) wakeWatchmanRelevance() {
	if ch := d.watchmanRelWake; ch != nil {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

// awaitWatchmanTwinPass waits for the next pass's reason — a Watchman wake
// or a cycle's nudge — and on each tick meanwhile tries the held lines again,
// types the lines of the owner's buttons, checks the blocked tasks, runs the
// stall watch and reads the stopped merges that are due. A paused sync runs no
// cycle and an agent that left its prompt wakes nothing, so the tick is all a
// held line has then. None calls the model, so background AI does not gate
// them. False once ctx ends.
func (d *Daemon) awaitWatchmanTwinPass(ctx context.Context, tick <-chan time.Time) bool {
	for {
		select {
		case <-ctx.Done():
			return false
		case <-d.watchmanWakeCh:
			return true
		case <-d.watchmanTwinCycle:
			return true
		case <-tick:
			d.watchmanTwin.RetryHeld(ctx)
			d.watchmanTwin.DeliverLines(ctx)
			d.watchmanTwin.CheckBlocks(ctx)
			d.watchmanTwin.CheckStalls(ctx)
			d.watchmanTwin.ReadGuardPRs(ctx)
		}
	}
}

// nudgeWatchmanTwin asks the twin worker for a pass this cycle (no-op when
// the twin is not wired; a pass already asked for absorbs it).
func (d *Daemon) nudgeWatchmanTwin() {
	select {
	case d.watchmanTwinCycle <- struct{}{}:
	default:
	}
}

// phaseWatchmanTwin is one pass of the twin worker: bind the helpers of
// covered sessions to their parents' targets (BindArmedChildren; first, so
// that the scan sees them as covered), queue the wait points of
// armed sessions no writer queued (spec §7), retry the twin's held lines,
// lease what may decide now, then hold the tasks that wait by their plan,
// drive the armed targets and close the sessions whose work is merged. Each pass binds the current routing (as a cycle
// does), so a routing reload reaches the next decisions. Logs carry counts,
// never text.
func (d *Daemon) phaseWatchmanTwin(ctx context.Context) {
	if ctx.Err() != nil {
		return
	}
	if d.routingJob != nil {
		ctx, _ = d.routingJob(ctx, ctx)
	}
	select { // a turn's end wakes the twin, and is when lines are due
	case d.watchmanLinesWake <- struct{}{}:
	default:
	}
	// A failure is made up for by the next pass.
	if _, err := d.db.BindArmedChildren(ctx); err != nil {
		d.logger.Printf("watchman twin: %v", err)
	}
	if n, err := d.db.ScanWatchmanWaitPoints(time.Now(), watchman.ItemQuestion); err != nil {
		d.logger.Printf("watchman twin: scanning wait points: %v", err)
	} else if n > 0 {
		d.logger.Printf("watchman twin: queued %d missed wait points", n)
	}
	d.watchmanTwin.RetryHeld(ctx)
	// None calls the model, so background AI does not gate them.
	d.watchmanTwin.DeliverLines(ctx)
	d.watchmanTwin.CheckBlocks(ctx)
	d.watchmanTwin.ReadGuardPRs(ctx)
	d.watchmanTwin.SettleCloses(ctx)
	// Deciding is background AI (BGAI-01): while it is paused the items stay
	// queued, as in Off or Away, and the next allowed pass takes them. The
	// reader is called directly (not consentNow, whose log state belongs to
	// the cycle goroutine).
	read := d.consent
	if read == nil {
		read = aiconsent.Current
	}
	if !read().Allowed() {
		return
	}
	admitted := aiconsent.WithAdmitted(ctx, "phase:watchman-twin")
	if n := d.watchmanTwin.RunOnce(admitted); n > 0 {
		d.logger.Printf("watchman twin: deciding %d items", n)
	}
	// Starting a session is background AI too: only on an allowed pass. The
	// holds come right before it, in this one loop.
	checked := d.watchmanTwin.HoldPlanTasks(admitted)
	d.watchmanTwin.Drive(admitted, checked)
	n, err := d.watchmanTwin.CloseMerged(admitted)
	if n > 0 {
		d.logger.Printf("watchman twin: closed %d sessions after their merge", n)
	}
	if err != nil && ctx.Err() == nil {
		d.logger.Printf("watchman twin: closing merged sessions: %T", err)
	}
}
