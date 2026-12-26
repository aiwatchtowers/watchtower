package localonly

import (
	"context"
	"errors"
	"sync/atomic"
	"time"

	"watchtower/internal/aiconsent"
	"watchtower/internal/db"
	"watchtower/internal/digest"
)

type backgroundWaitKey struct{}

// WithBackgroundWait marks the work under ctx as background for NoteCall
// although its calls count as the owner's: a reaction is the owner's request,
// but nobody is in front of a screen when the daemon gets to it.
func WithBackgroundWait(ctx context.Context) context.Context {
	return context.WithValue(ctx, backgroundWaitKey{}, true)
}

// NoteCall keeps the tag's waiting row in step with how a call of that tag
// ended. A background call that waits for the local model writes the row. A
// call that reached a model removes it, also when the model failed at that
// one item. Anything else leaves the row alone: an ordinary error says
// nothing about the local model, and an owner's action never waits.
//
// The write does not depend on ctx: a local call may end after the caller's
// deadline. A row that cannot be written is only logged, since it is there to
// be shown and decides nothing.
//
// err may join the errors of a whole run: with one wait among them, work waits.
func NoteCall(ctx context.Context, d *db.DB, logf func(format string, args ...any), tag string, err error) {
	if answerErr := NoteAnswer(d); answerErr != nil {
		logf("local-only: %v", answerErr)
	}
	var wait *Waiting
	var noteErr error
	switch {
	case errors.As(err, &wait):
		if waitsInBackground(ctx) {
			if noteErr = d.MarkLocalWaiting(tag, "", time.Now()); noteErr == nil {
				noteErr = NoteReason(d, tag, "", err)
			}
		}
	case err == nil || IsItemError(err):
		noteErr = clearWaiting(d, tag)
	}
	if noteErr != nil {
		logf("local-only: %v", noteErr)
	}
}

// answeredAt is when the local model last answered this process, in Unix
// nanoseconds; 0 when it never did. The guard has no database to note it in,
// and a pipeline does not know which model answered it.
var answeredAt atomic.Int64

// NoteAnswer takes ModelNotLoaded off all waiting work, whatever its kind, that
// met it before the local model last answered this process: the model loads. It
// writes only when there is such work.
func NoteAnswer(d *db.DB) error {
	at := answeredAt.Load()
	if at == 0 {
		return nil
	}
	return d.ForgetLocalReason(string(ModelNotLoaded), time.Unix(0, at))
}

// NoteReason keeps with a waiting item how its last call ended: the wait's
// reason, or none when the call reached the model and the item waits on. Any
// other error says nothing about the local model. The code alone is written,
// never the cause. It does what NoteAnswer does too.
func NoteReason(d *db.DB, tag, item string, err error) error {
	if err := NoteAnswer(d); err != nil {
		return err
	}
	var wait *Waiting
	if errors.As(err, &wait) {
		return d.NoteLocalWait(tag, item, string(wait.Reason), time.Now())
	}
	if IsItemError(err) {
		return d.NoteLocalWait(tag, item, "", time.Now())
	}
	return nil
}

// AsWait returns the wait err comes down to, nil when it holds none or another
// failure beside it. The owner is shown the wait's reason and not the errors
// around it.
func AsWait(err error) *Waiting {
	var wait *Waiting
	if digest.ProviderDeferred(err) && errors.As(err, &wait) {
		return wait
	}
	return nil
}

func waitsInBackground(ctx context.Context) bool {
	if marked, _ := ctx.Value(backgroundWaitKey{}).(bool); marked {
		return true
	}
	origin, _ := aiconsent.OriginOf(ctx)
	return origin == aiconsent.OriginBackground
}

// clearWaiting reads first, so a call with nothing to clear (every call while
// nothing is kept on this Mac) does not take the write lock.
func clearWaiting(d *db.DB, tag string) error {
	rows, err := d.LocalWaiting(tag)
	if err != nil {
		return err
	}
	for _, r := range rows {
		if r.Item == "" {
			return d.ClearLocalState(tag, "")
		}
	}
	return nil
}
