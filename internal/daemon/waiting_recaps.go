package daemon

import (
	"context"
	"errors"
	"strconv"
	"time"

	"watchtower/internal/aiconsent"
	"watchtower/internal/digest"
	"watchtower/internal/logredact"
	"watchtower/internal/meeting"
	"watchtower/internal/prompts"
)

// waitingRecapsBudget bounds one cycle's pass (checked before each result; a
// started one finishes).
var waitingRecapsBudget = 10 * time.Minute

// waitingMeetingTags are the calls whose waiting rows the phase works off.
var waitingMeetingTags = []string{prompts.MeetingRecap, prompts.MeetingChapters}

// SetMeetingPipeline sets the pipeline that makes the recaps and chapters
// left waiting for the local model. nil disables the phase.
func (d *Daemon) SetMeetingPipeline(p *meeting.Pipeline) { d.meetingPipe = p }

// phaseWaitingRecaps makes the recaps, then the chapters, that waited for the
// local model when their recordings were saved, the longest waiting first.
// With Meetings no longer ticked the cloud model makes them. Without rows it
// calls no model and writes nothing.
func (d *Daemon) phaseWaitingRecaps(ctx context.Context) {
	if d.meetingPipe == nil || d.db == nil {
		return
	}
	end := time.Now().Add(waitingRecapsBudget)
	for _, tag := range waitingMeetingTags {
		rows, err := d.db.LocalWaiting(tag)
		if err != nil {
			d.logger.Printf("waiting recaps: %v", err)
			return
		}
		for _, row := range rows {
			if ctx.Err() != nil || !time.Now().Before(end) {
				return
			}
			if !d.makeWaiting(ctx, tag, row.Item) {
				return
			}
		}
	}
}

// makeWaiting makes one waiting result. It reports false when no other one
// can be made now either.
func (d *Daemon) makeWaiting(ctx context.Context, tag, item string) (goOn bool) {
	id, err := strconv.ParseInt(item, 10, 64)
	if err != nil {
		d.logger.Printf("waiting recaps: %s: %q is no recording, dropped", tag, item)
		if err := d.db.ClearLocalState(tag, item); err != nil {
			d.logger.Printf("waiting recaps: %v", err)
		}
		return true
	}
	err = d.meetingPipe.RetryWaiting(ctx, tag, id)
	switch {
	case err == nil:
		d.logger.Printf("waiting recaps: %s of recording %d is done", tag, id)
	case digest.ProviderDeferred(err) || errors.Is(err, aiconsent.ErrPaused) || errors.Is(err, meeting.ErrGenerating):
		// Nothing went wrong: the work waits on.
	case ctx.Err() == nil:
		d.logger.Printf("waiting recaps: %s of recording %d: %s", tag, id, logredact.Full(err))
	}
	return !meeting.StopsPass(err)
}
