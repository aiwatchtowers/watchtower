package localonly

import (
	"context"
	"errors"
	"path/filepath"
	"time"

	"watchtower/internal/aiconsent"
	"watchtower/internal/fsutil"
)

const (
	// lockFile is held during a local call: one at a time on the whole Mac.
	lockFile = "ai-local.lock"
	// ownerLockFile is held while an action the owner started waits for
	// lockFile. Background work starts nothing meanwhile.
	ownerLockFile = "ai-local-owner.lock"

	ownerWait = 10 * time.Minute
	lockPoll  = 25 * time.Millisecond
)

type withoutQueueKey struct{}

// WithoutQueue makes a call under ctx end with Busy at once when another call
// holds the local model. It is for work whose caller can put it off.
func WithoutQueue(ctx context.Context) context.Context {
	return context.WithValue(ctx, withoutQueueKey{}, true)
}

func queues(ctx context.Context) bool { return ctx.Value(withoutQueueKey{}) == nil }

var errInUse = errors.New("another call is running")

// notBusy is a Waiting when ctx does not queue and a call is running. It is
// asked before the model is loaded, which a busy server does late.
func (g guard) notBusy(ctx context.Context) error {
	if queues(ctx) {
		return nil
	}
	held, err := fsutil.ProbeLockFile(filepath.Join(g.dir, lockFile))
	if err == nil && held {
		err = errInUse
	}
	if err != nil {
		return g.waiting(ctx, Busy, err)
	}
	return nil
}

// lock takes the call lock. The owner's action goes first and waits at most
// ownerWait; background work waits as long as it takes, until run ends.
func (g guard) lock(run context.Context) (unlock func(), err error) {
	origin, _ := aiconsent.OriginOf(run)
	owner := origin == aiconsent.OriginOwner
	switch {
	case !queues(run):
		var ok bool
		if owner {
			unlock, ok, err = fsutil.TryLockFile(filepath.Join(g.dir, lockFile))
		} else {
			unlock, ok, err = g.tryForBackground()
		}
		if err == nil && !ok {
			err = errInUse
		}
	case owner:
		unlock, err = g.lockForOwner(run)
	default:
		unlock, err = g.lockForBackground(run)
	}
	if run.Err() != nil {
		if err == nil {
			unlock()
		}
		return nil, run.Err()
	}
	if err != nil {
		return nil, g.waiting(run, Busy, err)
	}
	return unlock, nil
}

func (g guard) lockForOwner(run context.Context) (func(), error) {
	ctx, cancel := context.WithTimeout(run, ownerWait)
	defer cancel()
	release, err := fsutil.LockFile(ctx, filepath.Join(g.dir, ownerLockFile))
	if err != nil {
		return nil, err
	}
	defer release()
	return fsutil.LockFile(ctx, filepath.Join(g.dir, lockFile))
}

func (g guard) lockForBackground(run context.Context) (func(), error) {
	for {
		if unlock, ok, err := g.tryForBackground(); err != nil || ok {
			return unlock, err
		}
		select {
		case <-run.Done():
			return nil, run.Err()
		case <-time.After(lockPoll):
		}
	}
}

// tryForBackground takes the call lock unless a call runs or an owner's action
// waits for it.
func (g guard) tryForBackground() (unlock func(), ok bool, err error) {
	unlock, ok, err = fsutil.TryLockFile(filepath.Join(g.dir, lockFile))
	if err != nil || !ok {
		return nil, false, err
	}
	// Asked with the call lock held: an owner's action that comes later waits
	// for this one call only.
	ownerWaits, err := fsutil.ProbeLockFile(filepath.Join(g.dir, ownerLockFile))
	if err != nil || ownerWaits {
		unlock()
		return nil, false, err
	}
	return unlock, true, nil
}
