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
		p.markWaiting(tag, transcriptID)
	}
}

func (p *Pipeline) markWaiting(tag string, id int64) {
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
		p.markWaiting(tag, transcriptID)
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
	var item *localonly.ItemError
	var reply unusableReply
	switch {
	case ctx.Err() != nil:
		return nil //nolint:nilerr // err is the outcome to record, and a call cut short is none
	case cloudTimedOut(err):
		return p.db.TranscriptTimedOut(tag, id, time.Now())
	case localTimedOut(err):
		return p.db.TranscriptTried(tag, id, time.Now())
	case !recordingFailed(err):
		return nil // the row stays
	case errors.As(err, &item) && item.Kind == localonly.TooLong:
		return p.db.SkipTranscript(tag, id, db.TranscriptTooLong, time.Now())
	case item != nil || (errors.As(err, &reply) && p.staysLocal(ctx, tag)):
		return p.db.SkipTranscript(tag, id, db.TranscriptFailed, time.Now())
	}
	return p.db.ClearLocalState(tag, strconv.FormatInt(id, 10))
}

// cloudTimedOut reports a cloud call that ran into the cap on daemon calls
// (digest.WithCallTimeout, the only source of this category). A connection
// that timed out is an outage and has another one.
func cloudTimedOut(err error) bool {
	var call callError
	var failure *providers.Failure
	return errors.As(err, &call) && errors.As(err, &failure) && failure.Category == providers.Timeout
}

// localTimedOut reports a prompt the local model was given and did not answer
// in time, or, when the server did not answer the check after it, any wait
// that came up once the prompt was sent: the recording may be the cause.
func localTimedOut(err error) bool {
	if wait := localonly.AsWait(err); wait != nil {
		return wait.Sent
	}
	var item *localonly.ItemError
	return errors.As(err, &item) && item.Kind == localonly.TimedOut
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
	if errors.Is(err, digest.ErrAICall) || digest.ProviderDeferred(err) || errors.Is(err, aiconsent.ErrPaused) ||
		errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	// Any other category is a provider that serves nobody now: login, policy,
	// model, network.
	var failure *providers.Failure
	return !errors.As(err, &failure) ||
		slices.Contains([]providers.ErrorCategory{providers.ContextLimit, providers.InvalidOutput, providers.Unknown}, failure.Category)
}
