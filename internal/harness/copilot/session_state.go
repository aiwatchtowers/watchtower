package copilot

import (
	"context"
	"errors"
	"io/fs"
	"log"
	"os"
	"path/filepath"

	"watchtower/internal/fsutil"
)

// Copilot writes every session, the prompt included, as plain text to
// session-state/<id> of its home. In the private home nobody reads that
// afterwards (the usage comes from the prompt's answer), so a background
// call removes its own folder when it ends.
//
// A killed Watchtower leaves its folder, and so does a call that failed
// before its session id was known. Each live call holds a shared flock beside
// the home; whoever gets the exclusive one knows that no call is live, in any
// process, and removes them all. The kernel drops a dead holder's lock.

const sessionStateDir = "session-state"

// sessionLease is a live call's share of the private home.
type sessionLease struct {
	home   string
	unlock func()
}

func sessionLockPath(home string) string { return home + ".lock" }

// leaseSessions sweeps leftovers if no call is live, then takes the lease. A
// call without it must not run: another one's sweep could take its folder.
func leaseSessions(ctx context.Context, home string) (*sessionLease, error) {
	sweepSessions(home)
	unlock, err := fsutil.LockFileShared(ctx, sessionLockPath(home))
	if err != nil {
		return nil, err
	}
	return &sessionLease{home: home, unlock: unlock}, nil
}

// remove removes the folder of the call's own session; "" is none. Call it
// once the call's process group is gone. The id is the agent's word, so one
// that is no plain name is left to the sweep.
func (l *sessionLease) remove(id string) {
	if id == "" || id == "." || !filepath.IsLocal(id) || filepath.Base(id) != id {
		return
	}
	noteLeft(removeSessions(l.home, id))
}

// release ends the lease and, when it was the last one, sweeps.
func (l *sessionLease) release() {
	l.unlock()
	sweepSessions(l.home)
}

// sweepSessions removes every session of home unless a call is live.
func sweepSessions(home string) {
	unlock, alone, err := fsutil.TryLockFile(sessionLockPath(home))
	if err != nil || !alone {
		noteLeft(err)
		return
	}
	defer unlock()
	noteLeft(removeSessions(home))
}

// removeSessions removes the sessions ids of home, all without any. No link
// is followed, neither to the folder nor in it.
func removeSessions(home string, ids ...string) error {
	if err := realDir(os.Lstat(home)); err != nil {
		return err
	}
	root, err := os.OpenRoot(home)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	if err := realDir(root.Lstat(sessionStateDir)); errors.Is(err, fs.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	if len(ids) == 0 {
		entries, err := fs.ReadDir(root.FS(), sessionStateDir)
		if err != nil {
			return err
		}
		for _, e := range entries {
			ids = append(ids, e.Name())
		}
	}
	var errs []error
	for _, id := range ids {
		errs = append(errs, root.RemoveAll(filepath.Join(sessionStateDir, id)))
	}
	return errors.Join(errs...)
}

// realDir is why info is no folder itself; nil when it is one.
func realDir(info fs.FileInfo, err error) error {
	if err == nil && !info.IsDir() {
		err = errors.New("a link or a file is in the folder's place")
	}
	return err
}

// noteLeft logs why sessions stayed; the next sweep tries again.
func noteLeft(err error) {
	if err != nil {
		log.Printf("copilot: background session files were not removed, the next call tries again: %v", err)
	}
}
