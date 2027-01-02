package daemon

import (
	"context"
	"errors"
	"time"

	"watchtower/internal/watchmanact"
)

// WatchmanAwakeReason names the daemon's keep-awake assertion while anything
// is handed to Watchman (spec 2026-11-16-watchman-design §2: one assertion
// owner, its own reason).
const WatchmanAwakeReason = "Watchtower: Watchman has a session"

// watchmanGapMin is how far the wall clock must run ahead of the monotonic
// one between two upkeeps to count as a sleep: the monotonic clock stops
// while a Mac sleeps, so a long cycle is never mistaken for one.
const watchmanGapMin = 10 * time.Minute

// watchmanUpkeepState is what phaseWatchmanUpkeep keeps between cycles.
type watchmanUpkeepState struct {
	awake   func(reason string) (release func(), err error)  // nil = no keep-awake (not wired)
	hooks   func(ctx context.Context, worktree string) error // nil = no git hooks (until Task 6 wires them)
	release func()                                           // the hold taken; nil = none
	now     func() time.Time                                 // the wall clock, nil = time.Now; a seam for tests

	// The previous upkeep: its wall time (no monotonic reading), its
	// monotonic time and whether anything was armed then; seen is false
	// before the first.
	seen      bool
	lastWall  time.Time
	lastMono  time.Duration
	lastArmed bool
}

// SetWatchmanAwake wires the keep-awake hold (platform.NewAwake().Hold);
// nil = the daemon holds nothing.
func (d *Daemon) SetWatchmanAwake(awake func(reason string) (release func(), err error)) {
	d.watchmanUpkeep.awake = awake
}

// SetWatchmanHooks wires the git hooks' installer the upkeep runs for every
// armed session's worktree each cycle; nil = none.
func (d *Daemon) SetWatchmanHooks(ensure func(ctx context.Context, worktree string) error) {
	d.watchmanUpkeep.hooks = ensure
}

// phaseWatchmanUpkeep runs every cycle (spec §2, §7): while any arming row
// exists it holds the keep-awake under WatchmanAwakeReason and releases it
// when the last row goes; it rewrites the arm sidecar from the database;
// it records the span the Mac slept through while something was armed; and
// it makes sure every armed worktree has the git hooks. Every failure is
// logged and retried the next cycle; nothing here stops the cycle.
func (d *Daemon) phaseWatchmanUpkeep(ctx context.Context) {
	if d.db == nil || ctx.Err() != nil {
		return
	}
	st := &d.watchmanUpkeep
	// A handover held for a finish that can no longer pass (its session
	// ended without one, went, or was taken back) is closed first: a queued
	// handover keeps its session's arming row.
	if n, err := d.db.CloseStaleWatchmanHandovers(time.Now()); err != nil {
		d.logger.Printf("watchman upkeep: %v", err)
	} else if n > 0 {
		d.logger.Printf("watchman upkeep: %d held handover(s) closed", n)
	}
	// Nobody waits for a check of a call whose session ended.
	if n, err := d.db.CloseStaleGuardChecks(time.Now()); err != nil {
		d.logger.Printf("watchman upkeep: %v", err)
	} else if n > 0 {
		d.logger.Printf("watchman upkeep: %d open check(s) of ended sessions closed", n)
	}
	// Rows nothing can be decided for any more (the session ended or went,
	// the target went) go first, so they hold nothing awake, but after the
	// goal chats' lines: a goal whose last row goes is told nothing more. A
	// session that ends between the two steps can still lose its line.
	if d.watchmanFeedWritten(ctx) {
		if n, err := d.db.PruneWatchmanArmingAt(d.watchmanNow()); err != nil {
			d.logger.Printf("watchman upkeep: %v", err)
		} else if n > 0 {
			d.logger.Printf("watchman upkeep: %d arming row(s) of ended sessions or removed targets dropped", n)
		}
	}
	// Instructions outlive Take back (D7) but not their session or target.
	if n, err := d.db.PruneWatchmanInstructions(); err != nil {
		d.logger.Printf("watchman upkeep: %v", err)
	} else if n > 0 {
		d.logger.Printf("watchman upkeep: %d instruction(s) of deleted sessions or removed targets dropped", n)
	}
	// The stall watch's counts go with the arming (spec 2026-11-21 §4b).
	if n, err := d.db.PruneWatchmanStalls(); err != nil {
		d.logger.Printf("watchman upkeep: %v", err)
	} else if n > 0 {
		d.logger.Printf("watchman upkeep: %d stall count(s) of taken back or ended sessions dropped", n)
	}
	// What the owner wrote in a session goes once no goal handed over is left
	// above it. Before the Undo copies: one that can still be used keeps it.
	if n, err := d.db.PruneOwnerLines(ctx, d.watchmanNow()); err != nil {
		d.logger.Printf("watchman upkeep: %v", err)
	} else if n > 0 {
		d.logger.Printf("watchman upkeep: the saved owner's lines of %d session(s) dropped, no goal handed over is left above", n)
	}
	// A Take back's Undo copy lives 38 s (watchman mode spec §4).
	if _, err := d.db.PruneWatchmanTakebacks(d.watchmanNow()); err != nil {
		d.logger.Printf("watchman upkeep: %v", err)
	}
	// A goal goes with its target; its criteria's history goes here.
	if n, err := d.db.PruneWatchmanCriterionEvents(); err != nil {
		d.logger.Printf("watchman upkeep: %v", err)
	} else if n > 0 {
		d.logger.Printf("watchman upkeep: %d criterion event(s) of removed goals dropped", n)
	}
	arming, err := watchmanact.RefreshSidecar(ctx, d.config.WorkspaceDir(), d.db)
	if err != nil {
		d.logger.Printf("watchman upkeep: %v", err)
		// The hold and the gap do not depend on the sidecar.
		if arming == nil {
			if arming, err = d.db.ListWatchmanArming(); err != nil {
				d.logger.Printf("watchman upkeep: %v", err)
				return
			}
		}
	}
	armed := len(arming) > 0
	d.watchmanHold(armed)
	d.watchmanRecordGap(armed)

	sessions, err := d.db.WatchmanArmedSessions()
	if err != nil {
		d.logger.Printf("watchman upkeep: %v", err)
		return
	}
	if st.hooks == nil {
		return
	}
	done := map[string]bool{}
	for _, s := range sessions {
		if done[s.Folder] || ctx.Err() != nil {
			continue
		}
		done[s.Folder] = true
		if err := st.hooks(ctx, s.Folder); err != nil {
			var unsupported *watchmanact.GuardUnsupportedError
			if errors.As(err, &unsupported) { // its text names the repository (FILES-01)
				d.logger.Printf("watchman upkeep: git hooks for session %d: the guard cannot be installed in its repository", s.SessionID)
				continue
			}
			d.logger.Printf("watchman upkeep: git hooks for session %d: %v", s.SessionID, err)
		}
	}
}

// watchmanFeedPasses bounds the feed's passes in one upkeep: a pass writes a
// goal's first lines only (20 status changes).
const watchmanFeedPasses = 5

// watchmanFeedWritten writes the lines the goal chats lack and says whether
// none is left, so the arming rows of ended sessions may go. False (a pass
// failed, or lines still come) leaves every row to the next cycle, where a
// row of an ended session costs only the keep-awake hold. The check-in's own
// goroutine may run the same pass at once: the first write of a line wins.
// With no feed wired there is nothing to wait for.
func (d *Daemon) watchmanFeedWritten(ctx context.Context) bool {
	if d.watchmanCheckin == nil || d.watchmanCheckin.Feed == nil {
		return true
	}
	for range watchmanFeedPasses {
		n, err := d.watchmanCheckin.Feed(ctx, d.watchmanCheckin.Now())
		if err != nil {
			d.logger.Printf("watchman upkeep: arming rows kept, the goal chats' lines failed: %v", err)
			return false
		}
		if n == 0 {
			return true
		}
	}
	return false
}

// watchmanHold takes the keep-awake hold while armed and releases it when
// not. A refused hold is logged and taken again the next cycle.
func (d *Daemon) watchmanHold(armed bool) {
	st := &d.watchmanUpkeep
	switch {
	case armed && st.release == nil && st.awake != nil:
		release, err := st.awake(WatchmanAwakeReason)
		if err != nil {
			d.logger.Printf("watchman upkeep: keep-awake %q not taken, retrying next cycle: %v", WatchmanAwakeReason, err)
			return
		}
		st.release = release
	case !armed && st.release != nil:
		st.release()
		st.release = nil
	}
}

// watchmanNow is the upkeep's wall clock (tests replace it).
func (d *Daemon) watchmanNow() time.Time {
	if now := d.watchmanUpkeep.now; now != nil {
		return now()
	}
	return time.Now()
}

// watchmanRecordGap records a watchman_gaps row when the Mac slept between
// the previous upkeep and this one while something was armed: the wall
// clock ran watchmanGapMin or more ahead of the monotonic clock. The span is
// [previous upkeep + the monotonic time that ran since, now]: exactly as
// long as the sleep, but shifted later by the awake time between the wake
// and this upkeep (usually seconds: the daemon runs a cycle on wake), so it
// starts and ends at most that much after the real sleep did.
// A forward jump of the wall clock (a manual change, an NTP step of 10 min
// or more) also reads as a sleep and records a false gap.
func (d *Daemon) watchmanRecordGap(armed bool) {
	st := &d.watchmanUpkeep
	wall, mono := d.watchmanNow().Round(0), d.monoNow() // Round(0): wall-clock arithmetic only
	if st.seen && st.lastArmed {
		ran := mono - st.lastMono
		if slept := wall.Sub(st.lastWall) - ran; slept >= watchmanGapMin {
			if err := d.db.AddWatchmanGap(st.lastWall.Add(ran), wall); err != nil {
				d.logger.Printf("watchman upkeep: %v", err)
			}
		}
	}
	st.seen, st.lastWall, st.lastMono, st.lastArmed = true, wall, mono, armed
}
