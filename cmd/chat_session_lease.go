package cmd

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"watchtower/internal/chat"
	"watchtower/internal/db"
	"watchtower/internal/fsutil"
	"watchtower/internal/tools"
)

// A chat session's liveness lease (#2595): every gated chat run — a warm
// `ai session` and a one-shot `ai query --tools chat` — holds an exclusive
// flock on <workspace>/chat-leases/<token>.lock for as long as it runs. The
// kernel drops the lock when the process dies (a crash, a kill, the Mac
// shutting down), so a sweep that can take the lock knows the run is gone;
// one that cannot leaves the run's rows alone. Rows with no lease file (an
// older build) fall back to the age rules (tools.SessionUnknown).
//
// The file is the evidence that a token's rows may still be open, so it is
// removed only once none is: by its holder at a clean release (Close, the
// end of a one-shot run), or by a sweep for a dead token after its rows
// were settled. A row whose expiry failed keeps its file, so the next
// sweep still finds the token dead.
//
// Writers: only the holder creates and locks its own file; a sweep takes the
// lock of a dead token and removes the file while holding it, only when
// the token has no open row. Creating a lease (open, then flock) and a
// sweep's removal of one file (lock it, unlink it) both hold the folder's
// guard (chatLeaseGuard) — the sweep only while it takes the candidate's
// lock — so a sweep never locks a file between its creation and its lock;
// it then keeps the candidate locked through the row count and the unlink,
// without the guard, so a starting run waits for a few file calls at most.
// A sweep that finds the guard taken leaves that file to the next sweep; a
// creator whose own lock is still briefly held retries within its wait.
// A run cannot be live without its lock, so a sweep never wins against a
// running holder.

// chatLeaseDir is the lease folder of the database at dbPath: one folder per
// database file, so a run on one database never sweeps another's leases.
func chatLeaseDir(dbPath string) string {
	return filepath.Join(filepath.Dir(dbPath), "chat-leases", filepath.Base(dbPath))
}

// chatLeaseGuard is the folder's lock, held while a lease is created and
// while a sweep scans.
const chatLeaseGuard = "guard"

// chatLeaseGuardWait bounds a holder's wait for a sweep's guard (a var:
// tests shorten it).
var chatLeaseGuardWait = 5 * time.Second

// leaseOpenRows counts a token's open rows (a var: tests watch it).
var leaseOpenRows = func(database *db.DB, token string) (int, error) {
	return database.CountOpenSessionActions(token)
}

// leaseOpenedHook runs between a lease file's creation and its lock;
// leaseRetryHook before a retry of a lock someone else held (tests).
var leaseOpenedHook, leaseRetryHook func()

// chatLeaseRetryPause spaces a holder's retries of a briefly held lock.
const chatLeaseRetryPause = 20 * time.Millisecond

const chatLeaseExt = ".lock"

func chatLeasePath(dir, token string) (string, bool) {
	if dir == "" || token == "" || strings.ContainsAny(token, `/\`) || token == "." || token == ".." {
		return "", false
	}
	return filepath.Join(dir, token+chatLeaseExt), true
}

// holdChatLease takes token's lease for the run. release frees it, first
// removing the file when database holds no open row of token (a run that
// settled everything leaves nothing behind); the process's exit frees the
// lock too, leaving the file for a sweep.
func holdChatLease(dir, token string, database *db.DB) (release func(), err error) {
	path, ok := chatLeasePath(dir, token)
	if !ok {
		return nil, errors.New("no lease folder or token")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("creating the chat lease folder: %w", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), chatLeaseGuardWait)
	defer cancel()
	var unlock func()
	for {
		unguard, err := fsutil.LockFile(ctx, filepath.Join(dir, chatLeaseGuard))
		if err != nil {
			return nil, fmt.Errorf("chat lease guard: %w", err)
		}
		unlock, err = createAndLock(path)
		unguard()
		if err == nil {
			break
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, errLeaseUnlinked) {
			return nil, err
		}
		// Someone holds the new file for a moment, or a sweep unlinked it
		// before the lock: try again within the wait rather than run
		// without a lease (or on a file no sweep can see).
		if leaseRetryHook != nil {
			leaseRetryHook()
		}
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("chat lease %s stayed locked: %w", token, err)
		case <-time.After(chatLeaseRetryPause):
		}
	}
	var once sync.Once
	return func() {
		once.Do(func() {
			removeIfSettled(database, token, path)
			unlock()
		})
	}, nil
}

// errLeaseUnlinked: the lease file was unlinked between its open and its
// lock, so the lock is on a file the path no longer names.
var errLeaseUnlinked = errors.New("the chat lease file was replaced before its lock")

// createAndLock creates path and takes its exclusive flock; the caller
// holds the folder's guard. The locked file must still be the one at path
// (device and inode): a sweep that unlinked it meanwhile (Task 7 codex r5)
// would leave the run holding a lock no liveness probe ever finds, so that
// lock is dropped and errLeaseUnlinked returned for the caller to retry.
func createAndLock(path string) (unlock func(), err error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("opening chat lease: %w", err)
	}
	if leaseOpenedHook != nil {
		leaseOpenedHook()
	}
	unlock, err = lockOpened(f)
	if err != nil {
		return nil, err
	}
	if !sameLeaseFile(f, path) {
		unlock()
		return nil, errLeaseUnlinked
	}
	return unlock, nil
}

// sameLeaseFile reports whether path still names the open file f.
func sameLeaseFile(f *os.File, path string) bool {
	open, err := f.Stat()
	if err != nil {
		return false
	}
	now, err := os.Lstat(path)
	return err == nil && os.SameFile(open, now)
}

// lockOpened takes f's exclusive flock without waiting (an interrupted call
// is retried, as fsutil's), closing f when it cannot.
func lockOpened(f *os.File) (unlock func(), err error) {
	for {
		err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if !errors.Is(err, syscall.EINTR) {
			break
		}
	}
	if err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("locking chat lease: %w", err)
	}
	return func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		_ = f.Close()
	}, nil
}

// removeIfSettled removes a lease file whose lock the caller holds when
// token has no open row; any doubt (a read error) keeps it.
func removeIfSettled(database *db.DB, token, path string) {
	if database == nil {
		return
	}
	if n, err := leaseOpenRows(database, token); err == nil && n == 0 {
		_ = os.Remove(path)
	}
}

// chatLeaseLiveness asks the leases under dir; it creates and removes
// nothing (a probe opens the file without O_CREAT).
func chatLeaseLiveness(dir string) tools.SessionLiveness {
	return func(token string) tools.SessionState {
		path, ok := chatLeasePath(dir, token)
		if !ok {
			return tools.SessionUnknown
		}
		// No file (or no folder for one): no lease to ask. Any other doubt
		// (no access, an I/O error) keeps the row, as the probe's does.
		if _, err := os.Stat(path); errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
			return tools.SessionUnknown
		} else if err != nil {
			return tools.SessionLive // cannot tell: never expire a run that may be alive
		}
		held, err := fsutil.ProbeLockFile(path)
		switch {
		case err != nil, held:
			return tools.SessionLive // held, or cannot tell: never expire a run that may be alive
		}
		return tools.SessionDead
	}
}

// sweepChatLeases removes, after a sweep, the files of dead tokens (lock
// free) that no longer have an open row: a crashed run's file once its
// rows were expired, and the file of a run that died with no row at all.
func sweepChatLeases(dir string, database *db.DB) {
	if database == nil {
		return
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		token, ok := strings.CutSuffix(e.Name(), chatLeaseExt)
		if !ok || e.IsDir() {
			continue
		}
		path, ok := chatLeasePath(dir, token)
		if !ok {
			continue
		}
		unlock, ok := lockDeadLease(dir, path)
		if !ok {
			continue
		}
		// The candidate stays locked through the count and the unlink, so
		// nothing else can take it in between; the guard is already free,
		// so a starting run waits for none of this.
		if n, err := leaseOpenRows(database, token); err == nil && n == 0 {
			_ = os.Remove(path)
		}
		unlock()
	}
}

// lockDeadLease takes path's lock when it is free, under the folder's
// guard: a lease being created holds the guard until it is locked, so the
// sweep never locks one from under its creator. A taken guard or lock, or
// a file already gone, is false.
func lockDeadLease(dir, path string) (unlock func(), ok bool) {
	unguard, free, err := fsutil.TryLockFile(filepath.Join(dir, chatLeaseGuard))
	if err != nil || !free {
		return nil, false
	}
	defer unguard()
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return nil, false
	}
	unlock, err = lockOpened(f)
	return unlock, err == nil
}

// leasedBackend is a warm session's backend holding its gate's lease: Close
// ends the session (its gate settles every card) and then releases the
// lease, so a provider switch frees it at once rather than at the
// process's exit.
type leasedBackend struct {
	chat.Backend
	release func()
}

func (b *leasedBackend) Close() error {
	err := b.Backend.Close()
	b.release()
	return err
}
