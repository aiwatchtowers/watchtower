package cmd

import (
	"context"
	"sync/atomic"

	"watchtower/internal/automations"
	"watchtower/internal/localonly"
	"watchtower/internal/logredact"
)

// reasonAlone is err, except that work kept on this Mac whose model is not
// available comes down to the reason, without the errors around it.
func reasonAlone(err error) error {
	if wait := localonly.AsWait(err); wait != nil {
		return wait
	}
	return err
}

// ownerError is err as the owner reads it: CLI stderr and HTTP bodies in full
// (logredact.Full), a wait as its reason alone.
func ownerError(err error) string { return logredact.Full(reasonAlone(err)) }

type primitiveWaitKey struct{}

// primitiveWait is the wait a run's built-in primitive failed with. The run
// itself keeps only the text of its error.
type primitiveWait struct {
	wait atomic.Pointer[localonly.Waiting]
}

// withPrimitiveWait makes the primitives run under ctx (notePrimitiveWaits)
// report a wait to the returned holder.
func withPrimitiveWait(ctx context.Context) (context.Context, *primitiveWait) {
	w := &primitiveWait{}
	return context.WithValue(ctx, primitiveWaitKey{}, w), w
}

// or returns the reported wait, else err.
func (w *primitiveWait) or(err error) error {
	if wait := w.wait.Load(); wait != nil {
		return wait
	}
	return err
}

// notePrimitiveWaits is fn that also reports a wait (withPrimitiveWait).
func notePrimitiveWaits(fn automations.PrimitiveFunc) automations.PrimitiveFunc {
	return func(ctx context.Context, call automations.PrimitiveCall) (automations.PrimitiveResult, error) {
		res, err := fn(ctx, call)
		if w, ok := ctx.Value(primitiveWaitKey{}).(*primitiveWait); ok {
			if wait := localonly.AsWait(err); wait != nil {
				w.wait.Store(wait)
			}
		}
		return res, err
	}
}
