package localonly

import (
	"context"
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

// lock takes the call lock. The owner's action goes first and waits at most
// ownerWait; background work waits as long as it takes, until run ends.
func (g guard) lock(run context.Context) (unlock func(), err error) {
	if origin, _ := aiconsent.OriginOf(run); origin == aiconsent.OriginOwner {
		unlock, err = g.lockForOwner(run)
	} else {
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
		unlock, ok, err := fsutil.TryLockFile(filepath.Join(g.dir, lockFile))
		if err != nil {
			return nil, err
		}
		if ok {
			// Asked with the call lock held: an owner's action that comes later
			// waits for this one call only.
			ownerWaits, err := fsutil.ProbeLockFile(filepath.Join(g.dir, ownerLockFile))
			if err == nil && !ownerWaits {
				return unlock, nil
			}
			unlock()
			if err != nil {
				return nil, err
			}
		}
		select {
		case <-run.Done():
			return nil, run.Err()
		case <-time.After(lockPoll):
		}
	}
}
