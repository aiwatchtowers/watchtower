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
	if localonly.AsWait(err) != nil {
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
// goes with the result, with a recording that can have none, and with one the
// model failed at. After any other error it stays.
func (p *Pipeline) RetryWaiting(ctx context.Context, tag string, transcriptID int64) error {
	g := recapGeneration
	if tag == chaptersGeneration.tag {
		g = chaptersGeneration
	}
	err := p.generate(localonly.WithoutQueue(ctx), g, transcriptID, true)
	if settleErr := p.settle(ctx, tag, transcriptID, err); settleErr != nil {
		return errors.Join(err, settleErr)
	}
	return err
}

// settle ends the wait of a recording the model failed at, by the outcome err
// of its generation. It is not tried again by itself (digest.LimitOnce). After
// the local model the reason is kept for the app to show. The error settle
// returns is its own write's.
func (p *Pipeline) settle(ctx context.Context, tag string, id int64, err error) error {
	var item *localonly.ItemError
	var reply unusableReply
	switch {
	case ctx.Err() != nil || !recordingFailed(err):
		return nil //nolint:nilerr // err is the outcome to record, and this one leaves the row
	case errors.As(err, &item) && item.Kind == localonly.TooLong:
		return p.db.SkipTranscript(tag, id, db.TranscriptTooLong, time.Now())
	case item != nil || (errors.As(err, &reply) && p.staysLocal(ctx, tag)):
		return p.db.SkipTranscript(tag, id, db.TranscriptFailed, time.Now())
	}
	return p.db.ClearLocalState(tag, strconv.FormatInt(id, 10))
}

// StopsPass reports whether err, of RetryWaiting, would meet the next
// recording too: no model can be reached or used now, or the database or the
// locks fail.
func StopsPass(err error) bool {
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
