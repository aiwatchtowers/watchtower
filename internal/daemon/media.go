package daemon

import (
	"context"
	"errors"
	"time"
)

// mediaCycleBudget bounds one cycle's media pass (checked before each new
// item; a started item finishes).
const mediaCycleBudget = 2 * time.Minute

// phaseMediaDescribe describes the cycle's new images (internal/media). Part
// of Knowledge search: off = no sweep, no model call, no row and no
// pipeline_runs row. On, it first sweeps the link rows and external "url:"
// image rows an older binary may have left (KB-04: none is ever opened),
// before HasPending, so an idle cycle sweeps too. Errors are logged: the
// knowledge index runs next whatever happened here. Off on the always-on
// host (knowledgeOffOnAOH): no sweep, no model call, no row. A cycle with nothing to
// work and a clean check writes no pipeline_runs row; a failed sweep or
// HasPending writes one carrying the error, and with pending work the
// describe run goes on and its row carries the sweep's and the run's
// errors. A shutdown during the sweep, the check or the run is not a
// failure: it logs nothing and leaves no error on a run row, and no run
// starts after it; a sweep that had already failed for real still writes
// its row, carrying the sweep's error only.
func (d *Daemon) phaseMediaDescribe(ctx context.Context) {
	if !d.config.Knowledge.Enabled || d.mediaPipe == nil || d.db == nil || ctx.Err() != nil {
		return
	}
	if why := d.knowledgeOffOnAOH(); why != "" {
		d.logger.Printf("media: skipping: %s", why)
		return
	}
	sweepErr := d.sweepMedia(ctx)
	var pending bool
	var err error
	if ctx.Err() == nil { // shutdown during the sweep: no check
		pending, err = d.mediaPipe.HasPending(ctx)
		if isBenignShutdownErr(ctx, err) {
			err = nil // shutdown during the check: not a failure
		}
		if err != nil {
			d.logger.Printf("media: %v", err)
		}
	}
	if ctx.Err() != nil || err != nil || !pending {
		if failed := errors.Join(sweepErr, err); failed != nil {
			d.trackedPipelineRun("media-describe", func() pipelineRunStats { return pipelineRunStats{err: failed} })
		}
		return // idle cycle or shutdown: no pipeline_runs row
	}
	d.trackedPipelineRun("media-describe", func() pipelineRunStats {
		st, err := d.mediaPipe.Run(ctx, mediaCycleBudget)
		if err != nil && !isBenignShutdownErr(ctx, err) {
			d.logger.Printf("media: %v", err)
		} else {
			err = nil
		}
		if st.Incomplete {
			d.logger.Printf("media: cycle budget reached (%d described, %d copied), continuing next cycle", st.Described, st.Copied)
		}
		return pipelineRunStats{items: st.Described + st.Copied, inTok: st.InTok, outTok: st.OutTok, cost: st.Cost,
			err: errors.Join(sweepErr, err)}
	})
}

// sweepMedia deletes the cycle's stray link media and returns the sweep's
// error for the run row (nil after a clean sweep or on shutdown); a
// non-zero count and a failure are logged.
func (d *Daemon) sweepMedia(ctx context.Context) error {
	sweep := d.sweepLinkMedia
	if sweep == nil {
		sweep = d.mediaPipe.Sweep
	}
	n, err := sweep(ctx)
	switch {
	case isBenignShutdownErr(ctx, err):
		return nil
	case err != nil:
		d.logger.Printf("media: sweeping link media: %v", err)
		return err
	case n > 0:
		d.logger.Printf("media: swept %d link media rows (links are never opened)", n)
	}
	return nil
}
