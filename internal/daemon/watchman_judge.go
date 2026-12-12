package daemon

import (
	"context"
	"time"

	"watchtower/internal/aiconsent"
	"watchtower/internal/prompts"
	"watchtower/internal/watchmanact"
)

// watchmanJudgeTick is how often the goals that are due are looked for: a
// due goal waits 2 minutes anyway (db.WatchmanJudgeDelay), so no wake.
const watchmanJudgeTick = 60 * time.Second

// SetWatchmanJudge wires the goal judge (spec 2026-12-09-watchman-mode-design
// §4) over deps; its database, generator, prompts, clock and the twin's wake
// are the daemon's. Call it after SetDB.
func (d *Daemon) SetWatchmanJudge(deps watchmanact.JudgeDeps) {
	deps.DB, deps.Prompts, deps.Clock = d.db, prompts.New(d.db, nil), time.Now
	// The arming rows are gone: what the twin held for them is looked at again.
	// The owner's push needs no call: the hub reads reached_at (WorkAlert).
	deps.Notify = func(int64) { d.wakeWatchmanTwin() }
	// Between two goals of a pass too: one run takes minutes.
	deps.Allowed = d.watchmanJudgeAllowed
	d.watchmanJudge = func(ctx context.Context, now time.Time) error {
		pass := deps
		pass.Gen = d.watchmanTwinGenerator(ctx)
		return watchmanact.RunDueJudges(ctx, pass, now)
	}
}

// startWatchmanJudge runs the judge on its own goroutine, off the twin's
// pass (a run reads git, gh and the model for minutes): once at start, then
// every watchmanJudgeTick, one pass at a time. The returned stop cancels it
// and waits; a run in hand writes nothing and stays due.
func (d *Daemon) startWatchmanJudge(ctx context.Context) (stop func()) {
	if d.watchmanJudge == nil || d.db == nil {
		return func() {}
	}
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		tick := time.NewTicker(watchmanJudgeTick)
		defer tick.Stop()
		for {
			d.phaseWatchmanJudge(runCtx)
			select {
			case <-runCtx.Done():
				return
			case <-tick.C:
			}
		}
	}()
	return func() {
		cancel()
		<-done
	}
}

func (d *Daemon) watchmanJudgeAllowed() bool {
	read := d.consent
	if read == nil {
		read = aiconsent.Current
	}
	return read().Allowed()
}

// phaseWatchmanJudge is one pass under the current routing, only while
// background AI is allowed (BGAI-01): paused, the goals stay due.
func (d *Daemon) phaseWatchmanJudge(ctx context.Context) {
	if ctx.Err() != nil {
		return
	}
	if d.routingJob != nil {
		ctx, _ = d.routingJob(ctx, ctx)
	}
	if !d.watchmanJudgeAllowed() {
		return
	}
	if err := d.watchmanJudge(aiconsent.WithAdmitted(ctx, "phase:watchman-judge"), time.Now()); err != nil {
		d.logger.Printf("watchman judge: %v", err)
	}
}
