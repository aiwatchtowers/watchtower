package localonly

import (
	"context"
	"errors"
	"time"

	"watchtower/internal/aiconsent"
	"watchtower/internal/db"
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
func NoteCall(ctx context.Context, d *db.DB, logf func(format string, args ...any), tag string, err error) {
	var wait *Waiting
	var noteErr error
	switch {
	case err == nil || IsItemError(err):
		noteErr = clearWaiting(d, tag)
	case errors.As(err, &wait) && waitsInBackground(ctx):
		noteErr = d.MarkLocalWaiting(tag, "", time.Now())
	}
	if noteErr != nil {
		logf("local-only: %v", noteErr)
	}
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
