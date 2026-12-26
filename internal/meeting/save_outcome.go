package meeting

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"time"

	"watchtower/internal/aiconsent"
	"watchtower/internal/db"
	"watchtower/internal/digest"
	"watchtower/internal/localonly"
	"watchtower/internal/providers"
)

// refusedSend is the send check's error: no model was given the prompt.
type refusedSend struct{ error }

func (e refusedSend) Unwrap() error { return e.error }

// callError is a model call that brought no result. Any other error of a
// generation (its lock, the database) says nothing about the recording.
type callError struct{ error }

func (e callError) Unwrap() error { return e.error }

// unusableReply is an answer that came and cannot be read.
type unusableReply struct{ error }

func (e unusableReply) Unwrap() error { return e.error }

func callFailed(err error) error {
	var refused refusedSend
	if errors.As(err, &refused) {
		return refused // without the words around it: no call was made
	}
	return callError{err}
}

func (p *Pipeline) staysLocal(ctx context.Context, tag string) bool {
	return digest.StaysLocal(digest.WithSource(ctx, tag), p.generator)
}

// KeepUntilDone writes the waiting row of tag before the app's own generation
// after a save, when that runs on the local model: a call of many minutes may
// be cut off by a restart, and the daemon then makes the result. The result
// takes the row with it.
func (p *Pipeline) KeepUntilDone(ctx context.Context, tag string, transcriptID int64) {
	if p.staysLocal(ctx, tag) {
		p.MarkWaiting(tag, transcriptID)
	}
}

// MarkWaiting writes the waiting row of tag for a result that was not tried.
func (p *Pipeline) MarkWaiting(tag string, id int64) {
	if _, err := p.db.MarkTranscriptWaiting(tag, id, time.Now()); err != nil {
		p.warnf("%v", err)
	}
}

// KeepForLater records how the app's own generation of tag after a save ended
// with err, and reports whether a waiting row is left, from which the daemon
// makes the result (RetryWaiting).
func (p *Pipeline) KeepForLater(ctx context.Context, tag string, transcriptID int64, err error) (waiting bool) {
	if err == nil {
		return false
	}
	if localonly.AsWait(err) != nil || localTimedOut(err) {
		p.MarkWaiting(tag, transcriptID)
	}
	if err := p.settle(ctx, tag, transcriptID, err); err != nil {
		p.warnf("%v", err)
	}
	waiting, err = p.db.IsTranscriptWaiting(tag, transcriptID)
	if err != nil {
		p.warnf("%v", err)
	}
	return waiting
}

// RetryWaiting makes a recap or chapters (tag) that waited for the local
// model, on whatever model the settings name now. It does not queue for a busy
// local model: it would hold up the owner's button for this recording. The row
// goes with the result, with a recording that can have none, with one the
// model failed at, and with the third timeout of the cloud model. After any
// other error it stays.
func (p *Pipeline) RetryWaiting(ctx context.Context, tag string, transcriptID int64) error {
	g := recapGeneration
	if tag == chaptersGeneration.tag {
		g = chaptersGeneration
	}
	err := p.generate(localonly.WithoutQueue(ctx), g, transcriptID, true)
	if settleErr := p.settle(ctx, tag, transcriptID, err); settleErr != nil {
		return errors.Join(err, notSettled{settleErr})
	}
	return err
}

// notSettled is a failed write of how a generation ended.
type notSettled struct{ error }

func (e notSettled) Unwrap() error { return e.error }

// settle records the outcome err of a generation for a recording that waits.
// One the model failed at waits no more and is not tried again by itself
// (digest.LimitOnce); after the local model the reason is kept for the app to
// show. A timeout ends the wait only the third time, and only the cloud
// model's, which is paid for. The error settle returns is its own write's.
func (p *Pipeline) settle(ctx context.Context, tag string, id int64, err error) error {
	if ctx.Err() == nil {
		// Only shown, so a failed write changes nothing for the recording.
		if noteErr := localonly.NoteReason(p.db, tag, strconv.FormatInt(id, 10), err); noteErr != nil {
			p.warnf("%v", noteErr)
		}
	}
	var item *localonly.ItemError
	var reply unusableReply
	switch {
	case ctx.Err() != nil:
		return nil //nolint:nilerr // err is the outcome to record, and a call cut short is none
	case digest.HitCallCap(err):
		return p.db.TranscriptTimedOut(tag, id, time.Now())
	case localTimedOut(err):
		return p.db.TranscriptTried(tag, id, time.Now())
	case localBrokeOff(err):
		// Behind the others, but as if rested already.
		return p.db.TranscriptTried(tag, id, time.Now().Add(-localRest))
	case !recordingFailed(err):
		return nil // the row stays
	case errors.As(err, &item) && item.Kind == localonly.TooLong:
		return p.db.SkipTranscript(tag, id, db.TranscriptTooLong, time.Now())
	case item != nil || (errors.As(err, &reply) && p.staysLocal(ctx, tag)):
		return p.db.SkipTranscript(tag, id, db.TranscriptFailed, time.Now())
	}
	return p.db.ClearLocalState(tag, strconv.FormatInt(id, 10))
}

// localRest is how long the daemon leaves a recording alone that the local
// model gave no answer for in time: each try keeps the model busy for as long
// as a whole pass.
const localRest = 24 * time.Hour

// WaitingResults returns the waiting recaps and chapters the daemon can make
// now, in the order to make them. One the local model timed out on rests for
// localRest, only while its call would stay on this Mac.
func (p *Pipeline) WaitingResults(ctx context.Context) ([]db.WaitingTranscript, error) {
	rows, err := p.db.WaitingTranscripts()
	if err != nil {
		return nil, err
	}
	now := time.Now()
	return slices.DeleteFunc(rows, func(w db.WaitingTranscript) bool {
		// A try in the future was noted before the clock was moved back.
		rests := w.LocalTry.After(now.Add(-localRest)) && !w.LocalTry.After(now)
		return rests && p.staysLocal(ctx, w.Tag)
	}), nil
}

// localTimedOut reports a prompt the local model was given and did not answer
// in time, also when the server did not answer the check after it either.
func localTimedOut(err error) bool {
	if wait := localonly.AsWait(err); wait != nil {
		return wait.Sent && errors.Is(wait.Cause, context.DeadlineExceeded)
	}
	var item *localonly.ItemError
	return errors.As(err, &item) && item.Kind == localonly.TimedOut
}

// localBrokeOff reports a server that went away during the call. Mostly it was
// restarted, but the recording may be the cause.
func localBrokeOff(err error) bool {
	wait := localonly.AsWait(err)
	return wait != nil && wait.Sent
}

// StopsPass reports whether err, of RetryWaiting, would meet the next
// recording too: no model can be reached or used now, or the database or the
// locks fail. A timeout of the cloud model stops it as well: the pass has no
// time left.
func StopsPass(err error) bool {
	var unsettled notSettled
	if errors.As(err, &unsettled) {
		return true
	}
	return err != nil && !isUnusable(err) && !recordingFailed(err) &&
		!errors.Is(err, ErrGenerating) && !errors.Is(err, ErrTranscriptChanged)
}

// recordingFailed reports a call that a working model could not do for this
// recording: no answer that can be used, or a text too long.
func recordingFailed(err error) bool {
	var call callError
	if !errors.As(err, &call) {
		return false
	}
	if localonly.IsItemError(err) {
		return true
	}
	var refused *localonly.CloudOnly // no model was asked
	if errors.As(err, &refused) || errors.Is(err, digest.ErrAICall) || digest.ProviderDeferred(err) ||
		errors.Is(err, aiconsent.ErrPaused) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	// Any other category is a provider that serves nobody now: login, policy,
	// model, network.
	var failure *providers.Failure
	return !errors.As(err, &failure) ||
		slices.Contains([]providers.ErrorCategory{providers.ContextLimit, providers.InvalidOutput, providers.Unknown}, failure.Category)
}
