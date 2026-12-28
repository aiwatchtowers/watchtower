package fsutil

import (
	"context"
	"errors"
	"fmt"
	"os"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// lockPollInterval is how often LockFile retries a held lock.
const lockPollInterval = 25 * time.Millisecond

// LockFile takes an exclusive advisory flock on path (created 0600 if
// missing), waiting until it is free or ctx is done, and returns the unlock
// func. It serializes a read-modify-write of a shared file across processes —
// the daemon and a concurrent CLI refreshing the same rotating OAuth token —
// where an in-process mutex cannot. The kernel drops the lock if the holder
// dies, so a crashed process never wedges the others. The lock file is left in
// place on unlock: deleting it would let a waiter lock an unlinked inode while
// a newcomer locks a fresh one.
func LockFile(ctx context.Context, path string) (func(), error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("opening lock file: %w", err)
	}
	for {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return func() {
				_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
				_ = f.Close()
			}, nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EINTR) {
			_ = f.Close()
			return nil, fmt.Errorf("locking %s: %w", path, err)
		}
		select {
		case <-ctx.Done():
			_ = f.Close()
			return nil, fmt.Errorf("waiting for lock %s: %w", path, ctx.Err())
		case <-time.After(lockPollInterval):
		}
	}
}

// TryLockFile is LockFile without the wait: it takes the exclusive advisory
// flock on path (created 0600 if missing) when it is free right now and
// reports ok=false, with no error, when another holder has it. The lock file
// is left in place on unlock, for the reason LockFile gives.
func TryLockFile(path string) (unlock func(), ok bool, err error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, false, fmt.Errorf("opening lock file: %w", err)
	}
	err = flockNB(int(f.Fd()), syscall.LOCK_EX)
	if err == nil {
		return func() {
			_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
			_ = f.Close()
		}, true, nil
	}
	_ = f.Close()
	if errors.Is(err, syscall.EWOULDBLOCK) {
		return nil, false, nil
	}
	return nil, false, fmt.Errorf("locking %s: %w", path, err)
}

// LockFileNoFollow is LockFile for a path another program of the user can
// write: a link at path is refused (syscall.ELOOP), never followed, and the
// descriptor opened is the one locked. Its errors do not name the path.
func LockFileNoFollow(ctx context.Context, path string) (func(), error) {
	f, err := openLockNoFollow(path)
	if err != nil {
		return nil, err
	}
	return lockOpened(ctx, f, syscall.LOCK_EX)
}

// LockFileSharedNoFollow is LockFileNoFollow with a shared lock: any number of
// holders at once, but none beside an exclusive one (LockFile, TryLockFile). It
// also refuses anything but a regular file.
func LockFileSharedNoFollow(ctx context.Context, path string) (func(), error) {
	f, err := openLockNoFollow(path)
	if err != nil {
		return nil, err
	}
	fi, err := f.Stat()
	if err == nil && !fi.Mode().IsRegular() {
		err = errors.New("not a regular file")
	}
	if err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("checking the lock file: %w", err)
	}
	return lockOpened(ctx, f, syscall.LOCK_SH)
}

// lockOpened waits for the lock on f and closes f when it does not get it.
func lockOpened(ctx context.Context, f *os.File, how int) (func(), error) {
	for {
		unlock, ok, err := tryLockOpened(f, how)
		if err != nil {
			_ = f.Close()
			return nil, err
		}
		if ok {
			return unlock, nil
		}
		select {
		case <-ctx.Done():
			_ = f.Close()
			return nil, fmt.Errorf("waiting for the lock: %w", ctx.Err())
		case <-time.After(lockPollInterval):
		}
	}
}

// TryLockFileAt is LockFileNoFollow without the wait for the file name in the
// open folder dir, so no swap of a folder on dir's path redirects it:
// ok=false, with no error, when another holder has the lock.
func TryLockFileAt(dir *os.File, name string) (unlock func(), ok bool, err error) {
	fd, err := unix.Openat(int(dir.Fd()), name, unix.O_CREAT|unix.O_RDWR|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o600)
	if err != nil {
		return nil, false, fmt.Errorf("opening lock file: %w", err)
	}
	f := os.NewFile(uintptr(fd), name)
	if unlock, ok, err = tryLockOpened(f, syscall.LOCK_EX); !ok {
		_ = f.Close()
	}
	return unlock, ok, err
}

// openLockNoFollow opens with O_NONBLOCK so that a FIFO or a device at path
// cannot hold the open; a regular file does not notice.
func openLockNoFollow(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0o600)
	if err != nil {
		var pe *os.PathError
		if errors.As(err, &pe) {
			err = pe.Err
		}
		return nil, fmt.Errorf("opening lock file: %w", err)
	}
	return f, nil
}

// tryLockOpened takes the lock on f when it is free; f stays open unless the
// returned unlock closes it.
func tryLockOpened(f *os.File, how int) (unlock func(), ok bool, err error) {
	err = flockNB(int(f.Fd()), how)
	if errors.Is(err, syscall.EWOULDBLOCK) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("locking: %w", err)
	}
	return func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		_ = f.Close()
	}, true, nil
}

// flockNB takes flock(how) on fd without waiting, retrying an interrupted
// call; it returns syscall.EWOULDBLOCK while another holder conflicts.
func flockNB(fd, how int) error {
	for {
		err := syscall.Flock(fd, how|syscall.LOCK_NB)
		if !errors.Is(err, syscall.EINTR) {
			return err
		}
	}
}

// ProbeLockFile reports whether another holder has the flock on path right
// now, without creating anything: it opens the file without O_CREAT
// (O_RDONLY|O_CLOEXEC), so a missing file or directory is a free lock, then
// tries flock(LOCK_EX|LOCK_NB) and releases a lock it got at once. It is
// the liveness probe of a lock a process holds until it exits (the Tune
// chat's turn lock, chat_turns/<conversation>.lock); TryLockFile would
// create the file, and fail without its directory. The Swift twin is
// ChatTurnLockProbe, with the same open flags and rule.
func ProbeLockFile(path string) (held bool, err error) {
	return probeLockFile(path, syscall.LOCK_EX)
}

// ProbeLockFileShared is ProbeLockFile with flock(LOCK_SH|LOCK_NB): two such
// probes at once do not take each other for the holder. Who wants the lock
// itself may still meet a probe, so a single failed try proves no holder.
func ProbeLockFileShared(path string) (held bool, err error) {
	return probeLockFile(path, syscall.LOCK_SH)
}

func probeLockFile(path string, how int) (held bool, err error) {
	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_CLOEXEC, 0)
	if errors.Is(err, syscall.ENOENT) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("opening lock file: %w", err)
	}
	defer func() { _ = syscall.Close(fd) }()
	switch err := flockNB(fd, how); {
	case err == nil:
		_ = syscall.Flock(fd, syscall.LOCK_UN)
		return false, nil
	case errors.Is(err, syscall.EWOULDBLOCK):
		return true, nil
	default:
		return false, fmt.Errorf("probing %s: %w", path, err)
	}
}
