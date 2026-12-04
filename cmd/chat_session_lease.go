package cmd

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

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
// the token has no open row. A run cannot be live without its lock, so a
// sweep never wins against a running holder.

// chatLeaseDir is the lease folder beside the database.
func chatLeaseDir(dbPath string) string {
	return filepath.Join(filepath.Dir(dbPath), "chat-leases")
}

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
	unlock, ok, err := fsutil.TryLockFile(path)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, fmt.Errorf("chat lease %s is held by another process", token)
	}
	var once sync.Once
	return func() {
		once.Do(func() {
			removeIfSettled(database, token, path)
			unlock()
		})
	}, nil
}

// removeIfSettled removes a lease file whose lock the caller holds when
// token has no open row; any doubt (a read error) keeps it.
func removeIfSettled(database *db.DB, token, path string) {
	if database == nil {
		return
	}
	if n, err := database.CountOpenSessionActions(token); err == nil && n == 0 {
		_ = os.Remove(path)
	}
}

// chatLeaseLiveness asks the leases under dir; it removes nothing.
func chatLeaseLiveness(dir string) tools.SessionLiveness {
	return func(token string) tools.SessionState {
		path, ok := chatLeasePath(dir, token)
		if !ok {
			return tools.SessionUnknown
		}
		if _, err := os.Stat(path); err != nil {
			return tools.SessionUnknown
		}
		unlock, free, err := fsutil.TryLockFile(path)
		switch {
		case err != nil:
			return tools.SessionLive // cannot tell: never expire a run that may be alive
		case !free:
			return tools.SessionLive
		}
		unlock()
		return tools.SessionDead
	}
}

// sweepChatLeases removes, after a sweep, the files of dead tokens (lock
// free) that no longer have an open row: a crashed run's file once its
// rows were expired, and the file of a run that died with no row at all.
func sweepChatLeases(dir string, database *db.DB) {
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
		unlock, free, err := fsutil.TryLockFile(path)
		if err != nil || !free {
			continue
		}
		removeIfSettled(database, token, path)
		unlock()
	}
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
