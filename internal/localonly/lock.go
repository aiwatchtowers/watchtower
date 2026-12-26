package localonly

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"golang.org/x/sys/unix"

	"watchtower/internal/aiconsent"
	"watchtower/internal/config"
	"watchtower/internal/fsutil"
)

const (
	// lockFile is held during a local call, and during a cloud call made in
	// its place: one at a time on the whole Mac, for every workspace of the user.
	lockFile = "ai-local.lock"
	// ownerLockFile is held while an action the owner started loads the model
	// and waits for lockFile. Background work starts nothing meanwhile.
	ownerLockFile = "ai-local-owner.lock"

	// ownerWait bounds how long an owner's action waits for the two locks. The
	// time its own model takes to load is not part of it; the load of another
	// button's, which holds ownerLockFile meanwhile, is.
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

// lockPath is the file of a lock in the folder all workspaces share, as they
// share the model. Without a home folder it is "", which opens nothing. The
// folder is not created here: who has a workspace has it.
func lockPath(name string) string {
	root, err := config.DataRoot()
	if err != nil {
		return ""
	}
	return filepath.Join(root, name)
}

// lockable is the error a call would get when it opens the lock files. It takes
// no lock and creates no file, so a look at the state holds nobody up.
func lockable() error {
	for _, name := range []string{lockFile, ownerLockFile} {
		path := lockPath(name)
		f, err := os.OpenFile(path, os.O_RDWR, 0)
		if err == nil {
			_ = f.Close()
			continue
		}
		if path != "" && errors.Is(err, os.ErrNotExist) {
			// The first call creates it.
			err = unix.Access(filepath.Dir(path), unix.W_OK|unix.X_OK)
		}
		if err != nil {
			return fmt.Errorf("opening lock file: %w", err)
		}
	}
	return nil
}

// notBusy is a Waiting when ctx does not queue and a call is running. It is
// asked before the model is loaded, which a busy server does late.
func (g guard) notBusy(ctx context.Context) error {
	if queues(ctx) {
		return nil
	}
	held, err := fsutil.ProbeLockFile(lockPath(lockFile))
	if err == nil && held {
		err = errInUse
	}
	if err != nil {
		return g.notLocked(ctx, err)
	}
	return nil
}

func ownersAction(ctx context.Context) bool {
	origin, _ := aiconsent.OriginOf(ctx)
	return origin == aiconsent.OriginOwner
}

// goFirst takes the place of an owner's action before all background work: none
// starts until done, which the caller calls once it has the call lock. left is
// what remains of ownerWait. Any other call has no such place: done does
// nothing.
func (g guard) goFirst(run context.Context) (done func(), left time.Duration, err error) {
	if !ownersAction(run) || !queues(run) {
		return func() {}, 0, nil
	}
	start := time.Now()
	ctx, cancel := context.WithTimeout(run, ownerWait)
	defer cancel()
	done, err = fsutil.LockFile(ctx, lockPath(ownerLockFile))
	if err != nil {
		return nil, 0, g.notLocked(run, err)
	}
	return done, ownerWait - time.Since(start), nil
}

// lock takes the call lock. An owner's action waits at most left, background
// work as long as it takes, until run ends. waited tells that the lock was not
// free at once.
func (g guard) lock(run context.Context, left time.Duration) (unlock func(), waited bool, err error) {
	try := g.tryForBackground
	if ownersAction(run) {
		try = func() (func(), bool, error) { return fsutil.TryLockFile(lockPath(lockFile)) }
	}
	unlock, ok, err := try()
	switch {
	case err != nil || ok:
	case !queues(run):
		err = errInUse
	case ownersAction(run):
		waited = true
		ctx, cancel := context.WithTimeout(run, left)
		defer cancel()
		unlock, err = fsutil.LockFile(ctx, lockPath(lockFile))
	default:
		waited = true
		unlock, err = g.lockForBackground(run)
	}
	if err != nil {
		return nil, waited, g.notLocked(run, err)
	}
	if run.Err() != nil {
		unlock()
		return nil, waited, run.Err()
	}
	return unlock, waited, nil
}

// notLocked is the error of a call that did not get a lock: its caller's cancel,
// or a Waiting. Anything but another holder is trouble with the file itself.
func (g guard) notLocked(run context.Context, err error) error {
	switch {
	case run.Err() != nil:
		return run.Err()
	case errors.Is(err, errInUse) || errors.Is(err, context.DeadlineExceeded):
		return g.waiting(run, Busy, err)
	}
	return g.waiting(run, LockFileTrouble, err)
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
	unlock, ok, err = fsutil.TryLockFile(lockPath(lockFile))
	if err != nil || !ok {
		return nil, false, err
	}
	// Asked with the call lock held: an owner's action that comes later waits
	// for this one call only.
	ownerWaits, err := fsutil.ProbeLockFile(lockPath(ownerLockFile))
	if err != nil || ownerWaits {
		unlock()
		return nil, false, err
	}
	return unlock, true, nil
}
