package gitdir

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	"watchtower/internal/fsutil"
)

// excludeLockName is the lock file beside info/exclude that every Watchtower
// writer of that file holds around its read-modify-write. It is left in
// place on unlock (fsutil.LockFile).
const excludeLockName = "watchtower-exclude.lock"

// LockExclude takes the exclusive lock guarding <commonDir>/info/exclude,
// creating the info dir when missing. It waits as long as ctx allows; a
// cancelled or expired ctx — even one done before the call or just as the
// lock came free — returns "waiting for the exclude lock: <ctx err>", so its caller
// writes nothing.
func LockExclude(ctx context.Context, commonDir string) (unlock func(), err error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("waiting for the exclude lock: %w", err)
	}
	info := filepath.Join(commonDir, "info")
	if err := os.MkdirAll(info, 0o755); err != nil {
		return nil, fmt.Errorf("creating %s: %w", info, err)
	}
	unlock, err = fsutil.LockFile(ctx, filepath.Join(info, excludeLockName))
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			err = ctxErr
		}
		return nil, fmt.Errorf("waiting for the exclude lock: %w", err)
	}
	// LockFile can win the lock on a retry after ctx expired between polls.
	if err := ctx.Err(); err != nil {
		unlock()
		return nil, fmt.Errorf("waiting for the exclude lock: %w", err)
	}
	return unlock, nil
}
